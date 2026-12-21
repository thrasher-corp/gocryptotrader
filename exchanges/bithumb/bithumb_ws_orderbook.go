package bithumb

import (
	"context"
	"errors"
	"fmt"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/log"
)

const (
	// maxWSUpdateBuffer defines max websocket updates to apply when an
	// orderbook is initially fetched
	maxWSUpdateBuffer = 150
	// maxWSOrderbookJobs defines max websocket orderbook jobs in queue to fetch
	// an orderbook snapshot via REST
	maxWSOrderbookJobs = 2000
	// maxWSOrderbookWorkers defines a max amount of workers allowed to execute
	// jobs from the job channel
	maxWSOrderbookWorkers = 10
)

func (e *Exchange) processBooks(ctx context.Context, updates *WsOrderbooks) error {
	bids := make([]orderbook.Level, 0, len(updates.List))
	asks := make([]orderbook.Level, 0, len(updates.List))
	for x := range updates.List {
		i := orderbook.Level{Price: updates.List[x].Price, Amount: updates.List[x].Quantity}
		if updates.List[x].OrderSide == "bid" {
			bids = append(bids, i)
			continue
		}
		asks = append(asks, i)
	}
	return e.Websocket.Orderbook.Update(ctx, &orderbook.Update{
		Pair:       updates.List[0].Symbol,
		Asset:      asset.Spot,
		Bids:       bids,
		Asks:       asks,
		UpdateTime: updates.DateTime.Time(),
	})
}

// UpdateLocalBuffer updates and returns the most recent iteration of the orderbook
func (e *Exchange) UpdateLocalBuffer(ctx context.Context, wsdp *WsOrderbooks) (bool, error) {
	e.obm.Lock()
	defer e.obm.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if len(wsdp.List) < 1 {
		return false, errors.New("insufficient data to process")
	}
	// Only the reader receiving depth owns the seed workers. A ticker retry can
	// dial and retire a separate socket while this feed is still live.
	feed := e.obm.feeds[ctx.Done()]
	if feed == nil {
		feed = e.setupOrderbookManager(ctx)
	}
	err := feed.stageWsUpdate(wsdp, wsdp.List[0].Symbol, asset.Spot)
	if err != nil {
		init, err2 := feed.checkIsInitialSync(wsdp.List[0].Symbol)
		if err2 != nil {
			return false, err2
		}
		return init, err
	}

	err = e.applyBufferUpdate(ctx, feed, wsdp.List[0].Symbol)
	if err != nil {
		e.invalidateAndCleanupOrderbook(feed, wsdp.List[0].Symbol)
	}
	return false, err
}

// applyBufferUpdate applies the buffer to the orderbook or initiates a new
// orderbook sync by the REST protocol which is off handed to go routine.
func (e *Exchange) applyBufferUpdate(ctx context.Context, feed *depthFeed, pair currency.Pair) error {
	fetching, needsFetching, err := feed.handleFetchingBook(pair)
	if err != nil {
		return err
	}
	if fetching {
		return nil
	}

	if needsFetching {
		if e.Verbose {
			log.Debugf(log.WebsocketMgr, "%s Orderbook: Fetching via REST\n", e.Name)
		}
		return feed.fetchBookViaREST(pair)
	}

	recent, err := e.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
	if err != nil {
		log.Errorf(log.WebsocketMgr, "%s error fetching recent orderbook when applying updates: %s\n", e.Name, err)
	}

	if recent != nil {
		err = feed.checkAndProcessOrderbookUpdate(ctx, e.processBooks, pair, recent)
		if err != nil {
			log.Errorf(log.WebsocketMgr, "%s error processing update - initiating new orderbook sync via REST: %s\n", e.Name, err)
			err = feed.setNeedsFetchingBook(pair)
			if err != nil {
				return err
			}
		}
	}

	return nil
}

// SynchroniseWebsocketOrderbook starts an additional seed worker for an active depth reader.
func (e *Exchange) SynchroniseWebsocketOrderbook(ctx context.Context) {
	e.obm.Lock()
	defer e.obm.Unlock()
	if feed := e.obm.feeds[ctx.Done()]; feed != nil {
		e.startOrderbookWorker(ctx, feed)
	}
}

// A retired worker must only drain jobs from its own socket.
func (e *Exchange) startOrderbookWorker(ctx context.Context, feed *depthFeed) {
	e.Websocket.Wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
			case <-e.Websocket.ShutdownC:
			case j := <-feed.jobs:
				if err := e.processJob(ctx, feed, j.Pair); err != nil {
					log.Errorf(log.WebsocketMgr, "%s processing websocket orderbook error: %v", e.Name, err)
				}
				continue
			}
			// The workers share a queue. Only one unregisters the feed and discards pending seeds.
			feed.retire.Do(func() {
				e.obm.Lock()
				if e.obm.feeds[ctx.Done()] == feed {
					delete(e.obm.feeds, ctx.Done())
				}
				e.obm.Unlock()
				for {
					select {
					case <-feed.jobs:
					default:
						return
					}
				}
			})
			return
		}
	})
}

// processJob fetches and processes orderbook updates
func (e *Exchange) processJob(ctx context.Context, feed *depthFeed, p currency.Pair) error {
	if err := e.SeedLocalCache(ctx, p); err != nil {
		return fmt.Errorf("%s %s seeding local cache for orderbook error: %w",
			p, asset.Spot, err)
	}

	e.obm.Lock()
	defer e.obm.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := feed.stopFetchingBook(p); err != nil {
		return err
	}

	// Immediately apply the buffer updates so we don't wait for a
	// new update to initiate this.
	if err := e.applyBufferUpdate(ctx, feed, p); err != nil {
		e.invalidateAndCleanupOrderbook(feed, p)
		return err
	}
	return nil
}

// invalidateAndCleanupOrderbook invalidates orderbook and cleans local cache
func (e *Exchange) invalidateAndCleanupOrderbook(feed *depthFeed, p currency.Pair) {
	if err := e.Websocket.Orderbook.InvalidateOrderbook(p, asset.Spot); err != nil {
		log.Errorf(log.WebsocketMgr, "%s invalidate orderbook websocket error: %v", e.Name, err)
	}
	if err := feed.cleanup(p); err != nil {
		log.Errorf(log.WebsocketMgr, "%s cleanup websocket error: %v", e.Name, err)
	}
}

// setupOrderbookManager runs under the buffer lock on the first depth frame.
// A cancelled seed can leave fetchingBook set on the previous socket.
func (e *Exchange) setupOrderbookManager(ctx context.Context) *depthFeed {
	if e.obm.feeds == nil {
		e.obm.feeds = make(map[<-chan struct{}]*depthFeed)
	}
	feed := &depthFeed{
		state: make(map[currency.Code]map[currency.Code]map[asset.Item]*update),
		jobs:  make(chan job, maxWSOrderbookJobs),
	}
	e.obm.feeds[ctx.Done()] = feed
	for range maxWSOrderbookWorkers {
		e.startOrderbookWorker(ctx, feed)
	}
	return feed
}

// stageWsUpdate stages websocket update to roll through updates that need to
// be applied to a fetched orderbook via REST.
func (o *depthFeed) stageWsUpdate(u *WsOrderbooks, pair currency.Pair, a asset.Item) error {
	m1, ok := o.state[pair.Base]
	if !ok {
		m1 = make(map[currency.Code]map[asset.Item]*update)
		o.state[pair.Base] = m1
	}

	m2, ok := m1[pair.Quote]
	if !ok {
		m2 = make(map[asset.Item]*update)
		m1[pair.Quote] = m2
	}

	state, ok := m2[a]
	if !ok {
		state = &update{
			buffer:            make(chan *WsOrderbooks, maxWSUpdateBuffer),
			fetchingBook:      false,
			initialSync:       true,
			needsFetchingBook: true,
		}
		m2[a] = state
	}

	if !state.lastUpdated.IsZero() && u.DateTime.Time().Before(state.lastUpdated) {
		return fmt.Errorf("websocket orderbook synchronisation failure for pair %s and asset %s", pair, a)
	}
	state.lastUpdated = u.DateTime.Time()

	select {
	// Put update in the channel buffer to be processed
	case state.buffer <- u:
		return nil
	default:
		<-state.buffer    // pop one element
		state.buffer <- u // to shift buffer on fail
		return fmt.Errorf("channel blockage for %s, asset %s and connection",
			pair, a)
	}
}

// handleFetchingBook checks if a full book is being fetched or needs to be
// fetched
func (o *depthFeed) handleFetchingBook(pair currency.Pair) (fetching, needsFetching bool, err error) {
	state, ok := o.state[pair.Base][pair.Quote][asset.Spot]
	if !ok {
		return false,
			false,
			fmt.Errorf("check is fetching book cannot match currency pair %s asset type %s",
				pair,
				asset.Spot)
	}

	if state.fetchingBook {
		return true, false, nil
	}

	if state.needsFetchingBook {
		state.needsFetchingBook = false
		state.fetchingBook = true
		return false, true, nil
	}
	return false, false, nil
}

// stopFetchingBook completes the book fetching.
func (o *depthFeed) stopFetchingBook(pair currency.Pair) error {
	state, ok := o.state[pair.Base][pair.Quote][asset.Spot]
	if !ok {
		return fmt.Errorf("could not match pair %s and asset type %s in hash table",
			pair,
			asset.Spot)
	}
	if !state.fetchingBook {
		return fmt.Errorf("fetching book already set to false for %s %s",
			pair,
			asset.Spot)
	}
	state.fetchingBook = false
	return nil
}

// completeInitialSync sets if an asset type has completed its initial sync
func (o *depthFeed) completeInitialSync(pair currency.Pair) error {
	state, ok := o.state[pair.Base][pair.Quote][asset.Spot]
	if !ok {
		return fmt.Errorf("complete initial sync cannot match currency pair %s asset type %s",
			pair,
			asset.Spot)
	}
	if !state.initialSync {
		return fmt.Errorf("initial sync already set to false for %s %s",
			pair,
			asset.Spot)
	}
	state.initialSync = false
	return nil
}

// checkIsInitialSync checks status if the book is Initial Sync being via the REST
// protocol.
func (o *depthFeed) checkIsInitialSync(pair currency.Pair) (bool, error) {
	state, ok := o.state[pair.Base][pair.Quote][asset.Spot]
	if !ok {
		return false,
			fmt.Errorf("checkIsInitialSync of orderbook cannot match currency pair %s asset type %s",
				pair,
				asset.Spot)
	}
	return state.initialSync, nil
}

// fetchBookViaREST pushes a job of fetching the orderbook via the REST protocol
// to get an initial full book that we can apply our buffered updates too.
func (o *depthFeed) fetchBookViaREST(pair currency.Pair) error {
	state, ok := o.state[pair.Base][pair.Quote][asset.Spot]
	if !ok {
		return fmt.Errorf("fetch book via rest cannot match currency pair %s asset type %s",
			pair,
			asset.Spot)
	}

	state.initialSync = true
	state.fetchingBook = true

	select {
	case o.jobs <- job{pair}:
		return nil
	default:
		return fmt.Errorf("%s %s book synchronisation channel blocked up",
			pair,
			asset.Spot)
	}
}

func (o *depthFeed) checkAndProcessOrderbookUpdate(ctx context.Context, processor func(context.Context, *WsOrderbooks) error, pair currency.Pair, recent *orderbook.Book) error {
	state, ok := o.state[pair.Base][pair.Quote][asset.Spot]
	if !ok {
		return fmt.Errorf("could not match pair [%s] asset type [%s] in hash table to process websocket orderbook update",
			pair, asset.Spot)
	}

	// This will continuously remove updates from the buffered channel and
	// apply them to the current orderbook.
buffer:
	for {
		select {
		case d := <-state.buffer:
			if !state.validate(d, recent) {
				continue
			}
			err := processor(ctx, d)
			if err != nil {
				return fmt.Errorf("%s %s processing update error: %w",
					pair, asset.Spot, err)
			}
		default:
			break buffer
		}
	}
	return nil
}

// validate checks for correct update alignment
func (u *update) validate(updt *WsOrderbooks, recent *orderbook.Book) bool {
	return updt.DateTime.Time().After(recent.LastUpdated)
}

// cleanup cleans up buffer and reset fetch and init
func (o *depthFeed) cleanup(pair currency.Pair) error {
	state, ok := o.state[pair.Base][pair.Quote][asset.Spot]
	if !ok {
		return fmt.Errorf("cleanup cannot match %s %s to hash table",
			pair,
			asset.Spot)
	}

bufferEmpty:
	for {
		select {
		case <-state.buffer:
			// bleed and discard buffer
		default:
			break bufferEmpty
		}
	}
	// disable rest orderbook synchronisation
	_ = o.stopFetchingBook(pair)
	_ = o.completeInitialSync(pair)
	_ = o.stopNeedsFetchingBook(pair)
	return nil
}

// SeedLocalCache seeds depth data
func (e *Exchange) SeedLocalCache(ctx context.Context, p currency.Pair) error {
	ob, err := e.GetOrderBook(ctx, p.String())
	if err != nil {
		return err
	}
	return e.SeedLocalCacheWithBook(ctx, p, ob)
}

// SeedLocalCacheWithBook seeds the local orderbook cache
func (e *Exchange) SeedLocalCacheWithBook(ctx context.Context, p currency.Pair, o *Orderbook) error {
	ob := &orderbook.Book{
		Pair:              p,
		Asset:             asset.Spot,
		Exchange:          e.Name,
		LastUpdated:       o.Data.Timestamp.Time(),
		ValidateOrderbook: e.ValidateOrderbook,
		Bids:              make(orderbook.Levels, len(o.Data.Bids)),
		Asks:              make(orderbook.Levels, len(o.Data.Asks)),
	}
	for i := range o.Data.Bids {
		ob.Bids[i].Price = o.Data.Bids[i].Price
		ob.Bids[i].Amount = o.Data.Bids[i].Quantity
	}
	for i := range o.Data.Asks {
		ob.Asks[i].Price = o.Data.Asks[i].Price
		ob.Asks[i].Amount = o.Data.Asks[i].Quantity
	}
	// Socket retirement cancels ctx before the replacement starts receiving depth.
	// Check under the same lock so a late REST seed cannot replace a newer book.
	e.obm.Lock()
	defer e.obm.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return e.Websocket.Orderbook.LoadSnapshot(ctx, ob)
}

// setNeedsFetchingBook completes the book fetching initiation.
func (o *depthFeed) setNeedsFetchingBook(pair currency.Pair) error {
	state, ok := o.state[pair.Base][pair.Quote][asset.Spot]
	if !ok {
		return fmt.Errorf("could not match pair %s and asset type %s in hash table",
			pair,
			asset.Spot)
	}
	state.needsFetchingBook = true
	return nil
}

// stopNeedsFetchingBook completes the book fetching initiation.
func (o *depthFeed) stopNeedsFetchingBook(pair currency.Pair) error {
	state, ok := o.state[pair.Base][pair.Quote][asset.Spot]
	if !ok {
		return fmt.Errorf("could not match pair %s and asset type %s in hash table",
			pair,
			asset.Spot)
	}
	if !state.needsFetchingBook {
		return fmt.Errorf("needs fetching book already set to false for %s %s",
			pair,
			asset.Spot)
	}
	state.needsFetchingBook = false
	return nil
}
