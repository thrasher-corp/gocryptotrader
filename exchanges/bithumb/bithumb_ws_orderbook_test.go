package bithumb

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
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

const testDepthSeed = `{"status":"0000","data":{"timestamp":"1628835823605","bids":[{"price":"398","quantity":"2"}],"asks":[{"price":"402","quantity":"1"}]}}`

func waitForWorkers(wg *sync.WaitGroup) bool {
	stopped := make(chan struct{})
	go func() {
		wg.Wait()
		close(stopped)
	}()
	select {
	case <-stopped:
		return true
	case <-time.After(5 * time.Second):
		return false
	}
}

func TestWaitForWorkers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var wg sync.WaitGroup
		wg.Add(1)
		start := time.Now()
		assert.False(t, waitForWorkers(&wg), "a stuck worker should fail the shutdown check")
		assert.Equal(t, 5*time.Second, time.Since(start), "the wait should be bounded even if a worker never stops")
		wg.Done()
		assert.True(t, waitForWorkers(&wg), "completed workers should pass the shutdown check")
	})
}

func TestSynchroniseWebsocketOrderbook(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	// With no endpoints set, each job fails before it sends a request
	e.API.Endpoints = e.NewEndpoints()
	feed := &depthFeed{jobs: make(chan job, maxWSOrderbookJobs)}
	e.Websocket = sharedtestvalues.NewTestWebsocket()
	ctx, cancel := context.WithCancel(t.Context())
	e.obm.feeds = map[<-chan struct{}]*depthFeed{ctx.Done(): feed}
	e.SynchroniseWebsocketOrderbook(ctx)
	for range 2 {
		feed.jobs <- job{}
		require.Eventually(t, func() bool { return len(feed.jobs) == 0 }, time.Second*5, time.Millisecond, "SynchroniseWebsocketOrderbook must keep taking jobs")
	}
	cancel()
	require.True(t, waitForWorkers(&e.Websocket.Wg), "SynchroniseWebsocketOrderbook must stop when its context ends")

	feed = &depthFeed{jobs: make(chan job, maxWSOrderbookJobs)}
	for range cap(feed.jobs) {
		feed.jobs <- job{}
	}
	e.obm.feeds = map[<-chan struct{}]*depthFeed{ctx.Done(): feed}
	e.SynchroniseWebsocketOrderbook(ctx)
	require.True(t, waitForWorkers(&e.Websocket.Wg), "SynchroniseWebsocketOrderbook must stop when its context has ended")
	require.Empty(t, feed.jobs, "SynchroniseWebsocketOrderbook must drain pending jobs when its context has ended")

	feed = &depthFeed{jobs: make(chan job, maxWSOrderbookJobs)}
	for range cap(feed.jobs) {
		feed.jobs <- job{}
	}
	close(e.Websocket.ShutdownC)
	e.obm.feeds = map[<-chan struct{}]*depthFeed{t.Context().Done(): feed}
	e.SynchroniseWebsocketOrderbook(t.Context())
	require.True(t, waitForWorkers(&e.Websocket.Wg), "SynchroniseWebsocketOrderbook must stop when the websocket shuts down")
	assert.Empty(t, feed.jobs, "SynchroniseWebsocketOrderbook should drain pending jobs when the websocket shuts down")
}

func TestStartOrderbookWorker(t *testing.T) {
	t.Parallel()
	t.Run("late workers leave a replacement registration alone", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex := new(Exchange)
			ex.Websocket = sharedtestvalues.NewTestWebsocket()
			ctx, retire := context.WithCancel(t.Context())
			first := ex.setupOrderbookManager(ctx)
			synctest.Wait()
			next := &depthFeed{jobs: make(chan job, 1)}
			ex.obm.feeds[ctx.Done()] = next
			retire()
			require.True(t, waitForWorkers(&ex.Websocket.Wg), "the retired workers must stop before checking the registration")
			assert.Same(t, next, ex.obm.feeds[ctx.Done()], "old workers should only remove their own registration")
			assert.Empty(t, first.jobs, "the retired feed should have no pending seeds")
		})
	})
	t.Run("retired worker cannot drain a replacement queue", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex := new(Exchange)
			ex.Websocket = sharedtestvalues.NewTestWebsocket()
			ctx, retire := context.WithCancel(t.Context())
			first := &depthFeed{jobs: make(chan job, 1)}
			next := &depthFeed{jobs: make(chan job, 1)}
			ex.obm.feeds = map[<-chan struct{}]*depthFeed{ctx.Done(): first, t.Context().Done(): next}
			ex.startOrderbookWorker(ctx, first)
			synctest.Wait()
			next.jobs <- job{Pair: testPair}
			retire()
			synctest.Wait()
			assert.NotContains(t, ex.obm.feeds, ctx.Done(), "the retired feed should be released")
			assert.Same(t, next, ex.obm.feeds[t.Context().Done()], "the replacement feed should stay registered")
			assert.Len(t, next.jobs, 1, "replacement job should stay queued")
		})
	})
}

func TestUpdateLocalBuffer(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	feed := &depthFeed{state: make(map[currency.Code]map[currency.Code]map[asset.Item]*update), jobs: make(chan job, 1)}
	ex.obm.feeds = map[<-chan struct{}]*depthFeed{t.Context().Done(): feed}
	ctx, retire := context.WithCancel(t.Context())
	retire()
	frame := &WsOrderbooks{List: []WsOrderbook{{Symbol: testPair}}}
	_, err := ex.UpdateLocalBuffer(ctx, frame)
	require.ErrorIs(t, err, context.Canceled, "an old socket's final frame must be rejected")
	assert.Empty(t, feed.state, "retired reader should not buffer a frame")
	assert.Empty(t, feed.jobs, "retired reader should not request a seed")
	_, err = ex.UpdateLocalBuffer(t.Context(), frame)
	require.NoError(t, err, "a live socket must accept the frame")
	assert.Len(t, feed.jobs, 1, "the first live frame should request a seed")

	t.Run("frames arrive while the seed loads", func(t *testing.T) {
		t.Parallel()
		started := make(chan struct{})
		release := make(chan struct{})
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Second):
				assert.Fail(t, "the reader should release the seed")
				return
			}
			_, err := w.Write([]byte(testDepthSeed))
			assert.NoError(t, err, "server should send the seed")
		}))
		server.Start()
		ex := new(Exchange)
		require.NoError(t, testexch.SetupWithConfig(ex, func(cfg *config.Exchange) {
			cfg.API.Endpoints = map[string]string{exchange.RestSpot.String(): server.URL}
		}), "exchange must use the test REST endpoint")
		ex.Name = t.Name()
		t.Cleanup(func() {
			assert.True(t, waitForWorkers(&ex.Websocket.Wg), "orderbook workers should stop once their socket retires")
		})
		require.NoError(t, ex.wsHandleData(t.Context(), nil, wsOrderbookResp), "first update must start a seed")
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the seed request must reach the server")
		}
		for i := range 100 {
			if i == 10 {
				close(release)
			}
			frame := fmt.Appendf(nil, `{"type":"orderbookdepth","content":{"list":[{"symbol":"XLM_KRW","orderType":"bid","price":"399.8","quantity":"%d","total":"1"}],"datetime":"%d"}}`, i+1, 1628835823606000+int64(i)*1000)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame), "each frame must be accepted")
		}
		pair := currency.NewPairWithDelimiter("XLM", "KRW", "_")
		require.Eventually(t, func() bool {
			book, err := ex.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
			return err == nil && len(book.Bids) > 0 && book.Bids[0].Price == 399.8 && book.Bids[0].Amount == 100
		}, 5*time.Second, 10*time.Millisecond, "the last frame must apply over the seed")
	})
}

func TestProcessJob(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "exchange setup must succeed")
	ctx, retire := context.WithCancel(t.Context())
	retire()
	require.ErrorIs(t, ex.processJob(ctx, new(depthFeed), testPair), context.Canceled, "a cancelled job must preserve the seed's cancellation error")
}

func TestSetupOrderbookManager(t *testing.T) {
	t.Parallel()
	t.Run("interleaved depth sockets retain their own pairs", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write([]byte(testDepthSeed))
			assert.NoError(t, err, "server should send the second pair's seed")
		}))
		server.Start()
		ex := new(Exchange)
		require.NoError(t, testexch.SetupWithConfig(ex, func(cfg *config.Exchange) {
			cfg.API.Endpoints = map[string]string{exchange.RestSpot.String(): server.URL}
		}), "exchange must use the test REST endpoint")
		ex.Name = t.Name()
		t.Cleanup(func() {
			assert.True(t, waitForWorkers(&ex.Websocket.Wg), "orderbook workers should stop once their socket retires")
		})
		first, retire := context.WithCancel(t.Context())
		defer retire()
		// Queue the first pair without a worker so a second reader can run before its seed completes.
		queue := make(chan job, 2)
		feed := &depthFeed{state: make(map[currency.Code]map[currency.Code]map[asset.Item]*update), jobs: queue}
		ex.obm.feeds = map[<-chan struct{}]*depthFeed{first.Done(): feed}
		require.NoError(t, ex.wsHandleData(first, nil, wsOrderbookResp), "first pair must start a seed")
		require.Len(t, queue, 1, "the first socket must have a pending seed")

		second, stop := context.WithCancel(t.Context())
		defer stop()
		pair := currency.NewPairWithDelimiter("XRP", "KRW", "_")
		frame := bytes.ReplaceAll(wsOrderbookResp, []byte("XLM_KRW"), []byte(pair.String()))
		require.NoError(t, ex.wsHandleData(second, nil, frame), "the second socket must start its own seed")
		ex.obm.Lock()
		secondFeed := ex.obm.feeds[second.Done()]
		ex.obm.Unlock()
		require.NotNil(t, secondFeed, "the second depth socket must register its own feed")
		require.NotEqual(t, queue, secondFeed.jobs, "live depth sockets must not share seed queues")
		require.Eventually(t, func() bool {
			book, err := ex.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
			return err == nil && len(book.Bids) > 0 && book.Bids[0].Price == 398
		}, 5*time.Second, 10*time.Millisecond, "the second socket must seed its book while the first seed is pending")

		require.NoError(t, ex.wsHandleData(first, nil, wsOrderbookResp), "the first socket must keep buffering")
		ex.obm.Lock()
		defer ex.obm.Unlock()
		p := currency.NewPairWithDelimiter("XLM", "KRW", "_")
		require.Same(t, feed, ex.obm.feeds[first.Done()], "the first depth socket must retain its buffers")
		assert.Len(t, feed.state[p.Base][p.Quote][asset.Spot].buffer, 2, "the second socket should preserve both frames on the first")
	})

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
		_, err := w.Write([]byte(testDepthSeed))
		assert.NoError(t, err, "server should send the replacement seed")
	}))
	server.Start()
	ex := new(Exchange)
	require.NoError(t, testexch.SetupWithConfig(ex, func(cfg *config.Exchange) {
		cfg.API.Endpoints = map[string]string{exchange.RestSpot.String(): server.URL}
	}), "exchange must use the test REST endpoint")
	ex.Name = t.Name()
	t.Cleanup(func() {
		assert.True(t, waitForWorkers(&ex.Websocket.Wg), "orderbook workers should stop once their socket retires")
	})
	ctx, retire := context.WithCancel(t.Context())
	defer retire()
	ex.obm.Lock()
	first := ex.setupOrderbookManager(ctx)
	ex.obm.Unlock()
	require.NoError(t, ex.wsHandleData(ctx, nil, wsOrderbookResp), "first update must start a seed")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "first seed must reach the server")
	}
	retire()
	require.NoError(t, ex.wsHandleData(t.Context(), nil, wsOrderbookResp), "replacement update must start another seed")
	ex.obm.Lock()
	replacement := ex.obm.feeds[t.Context().Done()]
	ex.obm.Unlock()
	require.NotNil(t, replacement, "the replacement socket must register its own feed")
	assert.NotEqual(t, first.jobs, replacement.jobs, "the replacement depth socket should have its own queue")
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
