package poloniex

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
)

// connectionRequests tracks a connection's requests. Poloniex refuses a subscription without saying which one, so requests
// go out one at a time, and one whose wait ends without a reply stays listed, as its reply can still come.
type connectionRequests struct {
	sendMtx    sync.Mutex  // Held from sending a request until its wait ends
	refreshing atomic.Bool // Set while an orderbook refresh waits to go out

	unansweredMtx sync.Mutex
	unanswered    []*SubscriptionPayload // The latest subscription requests, one for each reply still to come, oldest first
}

// requestsOn returns a connection's requests, and on its first use forgets those of connections that have closed
func (e *Exchange) requestsOn(conn websocket.Connection) *connectionRequests {
	e.requestsMtx.Lock()
	defer e.requestsMtx.Unlock()
	requests, ok := e.requests[conn]
	if !ok {
		maps.DeleteFunc(e.requests, func(other websocket.Connection, _ *connectionRequests) bool { return hasClosed(other) })
		if e.requests == nil {
			e.requests = make(map[websocket.Connection]*connectionRequests)
		}
		requests = new(connectionRequests)
		e.requests[conn] = requests
	}
	return requests
}

// hasClosed returns whether a connection has closed, which the Connection interface has no method for
func hasClosed(conn websocket.Connection) bool {
	c, ok := conn.(interface{ IsConnected() bool })
	return ok && !c.IsConnected()
}

// expect lists a request as unanswered
func (r *connectionRequests) expect(request *SubscriptionPayload) {
	r.unansweredMtx.Lock()
	defer r.unansweredMtx.Unlock()
	r.unanswered = append(r.unanswered, request)
}

// answeredBy returns the request that a reply answers, or nil if none listed fits it. An acceptance answers the newest request
// that it fits, as only the newest can be waiting. A refusal is taken to answer the oldest, so a late one never fails a request
// that Poloniex accepts. At worst, a later request's own refusal is then reported as a timeout.
//
// A request is expected to get one reply, so each reply takes one request off the list, whichever it answers. That is the
// oldest, as the newest has to stay until its own reply comes.
func (r *connectionRequests) answeredBy(reply *SubscriptionResponse) *SubscriptionPayload {
	r.unansweredMtx.Lock()
	defer r.unansweredMtx.Unlock()
	listed := r.unanswered
	if len(listed) != 0 {
		r.unanswered = listed[1:]
	}
	for i, request := range slices.Backward(listed) {
		if request.acceptedBy(reply) || reply.Event == "error" && i == 0 {
			return request
		}
	}
	return nil
}

// acceptedBy returns whether an acceptance fits a request. Poloniex accepts a request if it knows any of its symbols, and
// lists only those, so one in common shows that it accepts this request, even if it was answering another. Channels without
// symbols list "ALL" or none.
func (p *SubscriptionPayload) acceptedBy(reply *SubscriptionResponse) bool {
	if p.Event != reply.Event || !slices.Contains(p.Channel, reply.Channel) {
		return false
	}
	for _, symbols := range [][]string{p.Symbols, reply.Symbols} {
		if len(symbols) == 0 || strings.EqualFold(symbols[0], "all") {
			return true
		}
	}
	return slices.ContainsFunc(reply.Symbols, func(symbol string) bool { return slices.Contains(p.Symbols, symbol) })
}

// String leaves out the symbols, as a request can have hundreds
func (p *SubscriptionPayload) String() string {
	return p.Event + " " + strings.Join(p.Channel, ",")
}

func (e *Exchange) manageSubs(ctx context.Context, operation string, conn websocket.Connection, subscs subscription.List) error {
	record := e.Websocket.AddSuccessfulSubscriptions
	if operation == "unsubscribe" {
		record = e.Websocket.RemoveSubscriptions
	} else {
		// The book channel goes last, or its pushes could stand in for level 2 snapshots that Poloniex leaves out
		var others, books subscription.List
		for _, s := range subscs {
			if strings.EqualFold(s.QualifiedChannel, channelBooks) {
				books = append(books, s)
			} else {
				others = append(others, s)
			}
		}
		subscs = slices.Concat(others, books)
	}
	requests := e.requestsOn(conn)
	var errs error
	for _, s := range subscs {
		requests.sendMtx.Lock()
		err := e.requestSubscription(ctx, conn, operation, s)
		if err == nil {
			// Recorded under the lock, so that an orderbook refresh never brings back a pair just unsubscribed
			err = record(conn, s)
			if operation != "unsubscribe" && strings.EqualFold(s.QualifiedChannel, channelBookLevel2) {
				e.refreshOrderbooks(ctx, conn, s.Asset) // A quiet pair may get no update to show that its snapshot never came
			}
		}
		requests.sendMtx.Unlock()
		errs = common.AppendError(errs, err)
	}
	return errs
}

// requestSubscription sends a subscription request and returns an error unless Poloniex accepts it. Its caller holds the
// connection's send lock.
func (e *Exchange) requestSubscription(ctx context.Context, conn websocket.Connection, operation string, s *subscription.Subscription) error {
	payload, err := e.handleSubscription(operation, s)
	if err != nil {
		return err
	}
	epl := sWebsocketPublicEPL
	switch {
	case s.Asset == asset.Futures && s.Authenticated:
		epl = fWebsocketPrivateEPL
	case s.Asset == asset.Futures:
		epl = fWebsocketPublicEPL
	case s.Authenticated:
		epl = sWebsocketPrivateEPL
	}

	err = ctx.Err()
	if hasClosed(conn) {
		err = websocket.ErrNotConnected
	}
	if err != nil { // No reply can come to a request that is not sent
		return fmt.Errorf("%w %s channel %q: %w", websocket.ErrSubscriptionFailure, operation, payload.Channel[0], err)
	}
	if operation == "subscribe" && payload.Channel[0] == channelBookLevel2 {
		// A book that no subscription keeps can have missed updates, and would pass for the snapshot asked for
		for _, p := range s.Pairs.Remove(e.level2Pairs(s.Asset)...) {
			_ = e.Websocket.Orderbook.InvalidateOrderbook(p, s.Asset) // This only errors if the pair has no book
		}
	}
	e.requestsOn(conn).expect(payload)
	result, err := conn.SendMessageReturnResponse(ctx, epl, payload, payload)
	if err != nil {
		return fmt.Errorf("%w %s channel %q: %w", websocket.ErrSubscriptionFailure, operation, payload.Channel[0], err)
	}
	var reply *SubscriptionResponse
	if err := json.Unmarshal(result, &reply); err != nil {
		return err
	}
	if reply.Event == "error" {
		return fmt.Errorf("%w %s channel %q: %s", websocket.ErrSubscriptionFailure, operation, payload.Channel[0], reply.Message)
	}
	return nil
}
