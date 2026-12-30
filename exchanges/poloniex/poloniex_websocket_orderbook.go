package poloniex

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// orderbookRefreshDelay is how long books without a usable snapshot wait before they are asked for again. It lets one
// request cover every book affected, and limits how often a book whose snapshots keep failing is asked for.
const orderbookRefreshDelay = time.Second

var errOrderbookOutOfSequence = errors.New("orderbook update out of sequence")

// loadBook loads a book channel push, unless a level 2 subscription maintains the pair's book. The channels share their
// IDs but not always their position, so a push would make the next level 2 update look out of sequence.
func (e *Exchange) loadBook(ctx context.Context, book *orderbook.Book) error {
	if e.level2Pairs(book.Asset).Contains(book.Pair, true) {
		return nil
	}
	return e.Websocket.Orderbook.LoadSnapshot(ctx, book)
}

// applyLevel2Update applies an update to the book it follows. A missed update invalidates the book, and a book without a
// usable snapshot ignores its updates until a refresh brings one.
func (e *Exchange) applyLevel2Update(ctx context.Context, conn websocket.Connection, previousID int64, update *orderbook.Update) error {
	lastID, err := e.Websocket.Orderbook.LastUpdateID(update.Pair, update.Asset)
	switch {
	case errors.Is(err, orderbook.ErrDepthNotFound), errors.Is(err, orderbook.ErrOrderbookInvalid):
		err = nil
	case err != nil:
		return err
	case previousID != lastID:
		err = fmt.Errorf("%w: %s %s update follows ID %d, orderbook is at ID %d", errOrderbookOutOfSequence, update.Pair, update.Asset, previousID, lastID)
		err = common.AppendError(err, e.Websocket.Orderbook.InvalidateOrderbook(update.Pair, update.Asset))
	default:
		if err = e.Websocket.Orderbook.Update(ctx, update); !errors.Is(err, orderbook.ErrOrderbookInvalid) {
			return err
		}
	}
	e.refreshOrderbooks(ctx, conn, update.Asset)
	return err
}

// refreshOrderbooks subscribes again to the level 2 books without a usable snapshot, which brings each a new one. That
// covers books out of sequence or refused, and those whose snapshot never came: Poloniex leaves some out of a large
// subscription. All of an asset's books are on conn, as Setup sets no limit of subscriptions per connection. If conn has
// closed, nothing is asked for or logged, as a connection that replaced it checks its own books.
func (e *Exchange) refreshOrderbooks(ctx context.Context, conn websocket.Connection, a asset.Item) {
	requests := e.requestsOn(conn)
	if !requests.refreshing.CompareAndSwap(false, true) {
		return
	}
	ctx = context.WithoutCancel(ctx) // A connection can outlive the context it was made with
	go func() {
		time.Sleep(orderbookRefreshDelay)
		requests.sendMtx.Lock()
		defer requests.sendMtx.Unlock()
		requests.refreshing.Store(false)
		pairs := slices.DeleteFunc(e.level2Pairs(a), func(p currency.Pair) bool {
			_, err := e.Websocket.Orderbook.LastUpdateID(p, a)
			return err == nil
		})
		if len(pairs) == 0 {
			return
		}
		if err := e.requestSubscription(ctx, conn, "subscribe", &subscription.Subscription{Asset: a, QualifiedChannel: channelBookLevel2, Pairs: pairs}); err != nil && !hasClosed(conn) {
			log.Errorf(log.WebsocketMgr, "%s websocket: refreshing %s orderbooks: %v", e.Name, a, err)
		}
	}()
}

// level2Pairs returns an asset's pairs subscribed to level 2 books
func (e *Exchange) level2Pairs(a asset.Item) currency.Pairs {
	var pairs currency.Pairs
	for _, s := range e.Websocket.GetSubscriptions() {
		if s.Asset == a && strings.EqualFold(s.QualifiedChannel, channelBookLevel2) {
			pairs = append(pairs, s.Pairs...)
		}
	}
	return pairs
}
