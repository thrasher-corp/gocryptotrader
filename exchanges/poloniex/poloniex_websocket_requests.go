package poloniex

import (
	"context"
	"fmt"
	"maps"
	"slices"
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
	unanswered    []string // Signatures of the subscription requests without a reply, oldest first
}

// requestsOn returns a connection's requests, and on its first use forgets those of connections that have closed
func (e *Exchange) requestsOn(conn websocket.Connection) *connectionRequests {
	e.requestsMtx.Lock()
	defer e.requestsMtx.Unlock()
	requests, ok := e.requests[conn]
	if !ok {
		maps.DeleteFunc(e.requests, func(other websocket.Connection, _ *connectionRequests) bool {
			c, ok := other.(interface{ IsConnected() bool })
			return ok && !c.IsConnected()
		})
		if e.requests == nil {
			e.requests = make(map[websocket.Connection]*connectionRequests)
		}
		requests = new(connectionRequests)
		e.requests[conn] = requests
	}
	return requests
}

// expect lists a request as unanswered
func (r *connectionRequests) expect(signature string) {
	r.unansweredMtx.Lock()
	defer r.unansweredMtx.Unlock()
	if !slices.Contains(r.unanswered, signature) {
		r.unanswered = append(r.unanswered, signature)
	}
}

// answeredBy returns the signature of the request that a reply answers. A refusal is taken to answer the oldest unanswered
// request, so a late one never fails the request sent after it. At worst, that request's own refusal is then reported as a
// timeout.
func (r *connectionRequests) answeredBy(reply *SubscriptionResponse) string {
	r.unansweredMtx.Lock()
	defer r.unansweredMtx.Unlock()
	signature := reply.Event + " " + reply.Channel
	if reply.Event == "error" && len(r.unanswered) > 0 {
		signature = r.unanswered[0]
	}
	r.unanswered = slices.DeleteFunc(r.unanswered, func(s string) bool { return s == signature })
	return signature
}

func (e *Exchange) manageSubs(ctx context.Context, operation string, conn websocket.Connection, subscs subscription.List) error {
	record := e.Websocket.AddSuccessfulSubscriptions
	if operation == "unsubscribe" {
		record = e.Websocket.RemoveSubscriptions
	}
	requests := e.requestsOn(conn)
	var errs error
	for _, s := range subscs {
		requests.sendMtx.Lock()
		err := e.requestSubscription(ctx, conn, operation, s)
		if err == nil {
			// Recorded under the lock, so that an orderbook refresh never brings back a pair just unsubscribed
			err = record(conn, s)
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

	signature := operation + " " + payload.Channel[0]
	e.requestsOn(conn).expect(signature)
	result, err := conn.SendMessageReturnResponse(ctx, epl, signature, payload)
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
