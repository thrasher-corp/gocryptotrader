package mexc

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mexc/futurespb"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/log"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
	"google.golang.org/protobuf/proto"
)

const (
	// futuresWebsocketURL pushes market data as protobuf; requests, their replies and pongs stay JSON
	futuresWebsocketURL = "wss://contract.mexc.com/edge?Trans-Protocol=Protobuf"
	// futuresPrivateWebsocketURL pushes the private channels, which the venue sends as JSON
	futuresPrivateWebsocketURL = "wss://contract.mexc.com/edge"

	// futuresPublicConnection and futuresPrivateConnection filter the futures connections
	futuresPublicConnection  = "futuresPublic"
	futuresPrivateConnection = "futuresPrivate"

	// futuresWebsocketReplySignature matches a futures request to its reply. The venue's replies carry no request
	// ID, so a connection has one request in flight at a time and its reply is the next one on the connection
	futuresWebsocketReplySignature = "futuresReply"

	// futuresResyncMarkerPrefix starts the symbol of a marker request, which no contract has. The venue refuses a
	// subscription to a contract it doesn't list with a reply naming the symbol, the one reply which names its request
	futuresResyncMarkerPrefix = "gct-resync-"

	futuresWebsocketPing         = `{"method":"ping"}`
	futuresWebsocketPingInterval = 15 * time.Second

	// FuturesPositionsChannel is the private futures positions channel, named for the venue's filter key
	FuturesPositionsChannel = "position"

	futuresChannelTicker       = "ticker"
	futuresChannelDeal         = "deal"
	futuresChannelDepthFull    = "depth.full"
	futuresChannelKline        = "kline"
	futuresChannelOrder        = "personal.order"
	futuresChannelOrderDeal    = "personal.order.deal"
	futuresChannelAsset        = "personal.asset"
	futuresChannelPosition     = "personal.position"
	futuresChannelPong         = "pong"
	futuresChannelReplyPrefix  = "rs."
	futuresChannelError        = "rs.error"
	futuresChannelPushPrefix   = "push."
	futuresReplySuccess        = "success"
	futuresDefaultDepthLevels  = 20
	futuresMethodLogin         = "login"
	futuresSubscribePrefix     = "sub."
	futuresUnsubscribePrefix   = "unsub."
	futuresQualifiedSeparator  = "@"
	futuresPrivateChannelStart = "personal."
)

// futuresPrivateChannels maps the private futures subscription channels to the venue's push channels
var futuresPrivateChannels = map[string]string{
	subscription.MyOrdersChannel:  futuresChannelOrder,
	subscription.MyTradesChannel:  futuresChannelOrderDeal,
	subscription.MyAccountChannel: futuresChannelAsset,
	FuturesPositionsChannel:       futuresChannelPosition,
}

// WebsocketFuturesConnect dials a futures websocket connection
func (e *Exchange) WebsocketFuturesConnect(ctx context.Context, conn websocket.Connection) error {
	if !e.Websocket.IsEnabled() || !e.IsEnabled() {
		return websocket.ErrWebsocketNotEnabled
	}
	// The pushes count volumes in contracts and are restated with each contract's size, so the sizes are read
	// before the pushes start; should this fail, the pushes that need them have them read
	e.futuresContractsMu.RLock()
	known := len(e.futuresContracts) > 0
	e.futuresContractsMu.RUnlock()
	if !known {
		if _, err := e.GetFuturesContracts(ctx, currency.EMPTYPAIR); err != nil {
			log.Warnf(log.WebsocketMgr, "%s: futures contract details unavailable: %v", e.Name, err)
		}
	}
	if err := conn.Dial(ctx, &gws.Dialer{
		EnableCompression: true,
		ReadBufferSize:    8192,
		WriteBufferSize:   8192,
	}, http.Header{}, nil); err != nil {
		return err
	}
	// The venue closes a connection which has not pinged within a minute
	conn.SetupPingHandler(request.Unset, websocket.PingHandler{
		MessageType: gws.TextMessage,
		Message:     []byte(futuresWebsocketPing),
		Delay:       futuresWebsocketPingInterval,
	})
	return nil
}

// websocketFuturesConnectPrivate dials the connection carrying the private futures pushes. Its login is sent by the
// subscriber, so that a refused login fails the private subscriptions rather than every connection
func (e *Exchange) websocketFuturesConnectPrivate(ctx context.Context, conn websocket.Connection) error {
	return e.WebsocketFuturesConnect(ctx, conn)
}

// futuresConnection is a futures connection's request lock and the replies it may still owe. The venue's replies name
// only the method, and an error reply at most the contract it refuses, so a reply can only be matched to the one
// request waiting for it on its connection
type futuresConnection struct {
	mu sync.Mutex
	// repliesOwed is how many replies the connection may still owe: one for a request which went unanswered, even after
	// a wait for a late reply, or for a marker request which did, and one for each unsubscription, which the venue
	// answers only to refuse. Such a reply could still arrive and answer the next request sent, so that request first
	// sends a marker request and drains them
	repliesOwed int
}

// futuresConnectionState returns a futures connection's request state, and forgets the connections closed since, whose
// replies can no longer arrive; a reconnect dials new ones
func (e *Exchange) futuresConnectionState(conn websocket.Connection) *futuresConnection {
	e.futuresConnectionsMu.Lock()
	defer e.futuresConnectionsMu.Unlock()
	for c := range e.futuresConnections {
		if !c.IsConnected() {
			delete(e.futuresConnections, c)
		}
	}
	state, ok := e.futuresConnections[conn]
	if !ok {
		if e.futuresConnections == nil {
			e.futuresConnections = make(map[websocket.Connection]*futuresConnection)
		}
		state = new(futuresConnection)
		e.futuresConnections[conn] = state
	}
	return state
}

// futuresWebsocketRequest sends a request over a futures connection and checks its reply. On a connection owing the
// reply to an earlier request, it is sent only once a marker request has brought the connection back in step
func (e *Exchange) futuresWebsocketRequest(ctx context.Context, conn websocket.Connection, req *WebsocketFuturesRequest) error {
	if err := common.NilGuard(conn); err != nil {
		return err
	}
	state := e.futuresConnectionState(conn)
	state.mu.Lock()
	defer state.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if state.repliesOwed > 0 {
		if err := e.resyncFuturesReplies(ctx, conn, state); err != nil {
			return err
		}
	}
	data, err := conn.SendMessageReturnResponse(ctx, request.Unset, futuresWebsocketReplySignature, req)
	if err != nil {
		if futuresRequestSent(err) && !awaitLateFuturesReply(ctx, conn) {
			state.repliesOwed++
		}
		return err
	}
	var reply *WebsocketFuturesResponse
	if err := json.Unmarshal(data, &reply); err != nil {
		return err
	}
	if reply == nil {
		return common.ErrNoResponse
	}
	var message string
	if err := json.Unmarshal(reply.Data, &message); err != nil {
		message = string(reply.Data)
	}
	switch {
	case reply.Channel == futuresChannelReplyPrefix+req.Method && message == futuresReplySuccess:
		return nil
	case reply.Channel == futuresChannelError:
		return fmt.Errorf("%w: %s: %s", errFuturesWebsocketRejected, req.Method, message)
	}
	return fmt.Errorf("%w: %s answered by %s: %s", errFuturesWebsocketRejected, req.Method, reply.Channel, message)
}

// futuresRequestSent reports whether a futures request which failed was sent. The connection returns the context's
// own error from its wait for a reply, and wraps one which ends while the request waits for the rate limiter
func futuresRequestSent(err error) bool {
	return errors.Is(err, websocket.ErrSignatureTimeout) || err == context.DeadlineExceeded || err == context.Canceled
}

// awaitLateFuturesReply waits, up to the response limit, for the reply to a sent request which was given up on, and
// reports whether it came. The venue's replies name no request, so a late one would otherwise answer the next request
// sent
func awaitLateFuturesReply(ctx context.Context, conn websocket.Connection) bool {
	late, err := conn.MatchReturnResponses(context.WithoutCancel(ctx), futuresWebsocketReplySignature, 1)
	if err != nil {
		return false
	}
	return (<-late).Err == nil
}

// resyncFuturesReplies brings a connection back in step after requests whose replies may still come. It sends a marker
// request, a subscription to a symbol no contract has, and drains the replies before the venue's refusal of it, which
// names the symbol, reporting the refusals it reads. The venue answers requests in the order they are sent, so a
// reply owed arrives before that refusal or not at all. A marker sent but left unanswered is owed in turn. The caller
// holds the connection's request lock
func (e *Exchange) resyncFuturesReplies(ctx context.Context, conn websocket.Connection, state *futuresConnection) error {
	marker := futuresResyncMarker(futuresResyncMarkerPrefix + strconv.FormatUint(e.futuresResyncMarkers.Add(1), 10))
	inspector := &futuresResyncInspector{marker: marker, report: func(err error) { e.reportFuturesWebsocketError(ctx, err) }}
	replies, err := conn.SendMessageReturnResponsesWithInspector(ctx, request.Unset, futuresWebsocketReplySignature, &WebsocketFuturesRequest{
		Method: futuresSubscribePrefix + futuresChannelTicker,
		Param:  &WebsocketFuturesChannelParams{Symbol: string(marker)},
	}, state.repliesOwed+1, inspector)
	if err != nil {
		if futuresRequestSent(err) {
			state.repliesOwed++
		}
		return fmt.Errorf("%w: marker %s: %w", errFuturesWebsocketOutOfStep, marker, err)
	}
	if n := len(replies); n == 0 || !marker.IsFinal(replies[n-1]) {
		// More replies were owed than the marker waited for, so its own is still to come
		state.repliesOwed++
		return fmt.Errorf("%w: marker %s unanswered after %d replies", errFuturesWebsocketOutOfStep, marker, n)
	}
	state.repliesOwed = 0
	return nil
}

// futuresResyncMarker is the symbol of a marker request. Markers are numbered upwards, so a reply naming an earlier
// marker never contains a later one's symbol
type futuresResyncMarker string

// IsFinal reports whether a reply names the marker
func (m futuresResyncMarker) IsFinal(reply []byte) bool {
	return bytes.Contains(reply, []byte(m))
}

// futuresResyncInspector ends a marker request's wait at the venue's refusal of the marker. A reply it reads before
// that is owed by a request given up on or by an unsubscription, so a refusal among them is reported as it is read,
// however the wait ends, as the reader reports one no request waits for; an earlier marker's refusal is not
type futuresResyncInspector struct {
	marker futuresResyncMarker
	report func(error)
}

// IsFinal reports whether a reply names the marker, and reports a refusal read before it
func (i *futuresResyncInspector) IsFinal(reply []byte) bool {
	if i.marker.IsFinal(reply) {
		return true
	}
	var resp *WebsocketFuturesResponse
	if err := json.Unmarshal(reply, &resp); err == nil && resp != nil && resp.Channel == futuresChannelError && !bytes.Contains(resp.Data, []byte(futuresResyncMarkerPrefix)) {
		i.report(fmt.Errorf("%w: %s", errFuturesWebsocketRejected, resp.Data))
	}
	return false
}

// futuresChannelRequest returns the venue's method and parameters of a public futures subscription
func futuresChannelRequest(s *subscription.Subscription) (string, *WebsocketFuturesChannelParams, error) {
	if len(s.Pairs) != 1 {
		return "", nil, fmt.Errorf("%w: %s needs one pair, has %d", subscription.ErrNotSinglePair, s.Channel, len(s.Pairs))
	}
	params := &WebsocketFuturesChannelParams{Symbol: s.Pairs[0].Format(currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter}).String()}
	switch s.Channel {
	case subscription.TickerChannel:
		return futuresChannelTicker, params, nil
	case subscription.AllTradesChannel:
		// Turns off the merging of a period's trades into one, which the protobuf pushes apply by default
		params.Reduce = new(false)
		return futuresChannelDeal, params, nil
	case subscription.OrderbookChannel:
		params.Limit = uint64(max(s.Levels, 0))
		if params.Limit == 0 {
			params.Limit = futuresDefaultDepthLevels
		}
		return futuresChannelDepthFull, params, nil
	case subscription.CandlesChannel:
		interval, err := futuresIntervalString(s.Interval)
		if err != nil {
			return "", nil, err
		}
		params.Interval = interval
		return futuresChannelKline, params, nil
	}
	return "", nil, fmt.Errorf("%w: %s", subscription.ErrNotSupported, s.Channel)
}

// WebsocketFuturesSubscribe subscribes to public futures channels, one request at a time. A refused subscription is
// returned as an error and the others are still sent
func (e *Exchange) WebsocketFuturesSubscribe(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
	var errs error
	for _, s := range subs {
		method, params, err := futuresChannelRequest(s)
		if err != nil {
			errs = common.AppendError(errs, err)
			continue
		}
		if err := e.futuresWebsocketRequest(ctx, conn, &WebsocketFuturesRequest{Method: futuresSubscribePrefix + method, Param: params}); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("%w: %s: %w", websocket.ErrSubscriptionFailure, s.QualifiedChannel, err))
			continue
		}
		errs = common.AppendError(errs, e.Websocket.AddSuccessfulSubscriptions(conn, s))
	}
	return errs
}

// WebsocketFuturesUnsubscribe unsubscribes from public futures channels, with the parameters each subscription was sent
// with, which the venue needs to match them. The venue answers an unsubscription only to refuse one naming a contract
// it doesn't list, so the connection may owe a reply for each, and a marker request follows them to drain those
// replies, reporting the refusals it reads, rather than leave one to answer the next request. Should the marker fail,
// that is reported too and the replies stay owed, for the next request to drain first. A refused unsubscription leaves
// nothing subscribed at the venue, so every subscription sent is removed
func (e *Exchange) WebsocketFuturesUnsubscribe(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
	if err := common.NilGuard(conn); err != nil {
		return err
	}
	state := e.futuresConnectionState(conn)
	state.mu.Lock()
	defer state.mu.Unlock()
	var errs error
	sent := make(subscription.List, 0, len(subs))
	for _, s := range subs {
		method, params, err := futuresChannelRequest(s)
		if err != nil {
			errs = common.AppendError(errs, err)
			continue
		}
		if err := conn.SendJSONMessage(ctx, request.Unset, &WebsocketFuturesRequest{Method: futuresUnsubscribePrefix + method, Param: params}); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("unsubscribing %s: %w", s.QualifiedChannel, err))
			continue
		}
		sent = append(sent, s)
	}
	if len(sent) == 0 {
		return errs
	}
	state.repliesOwed += len(sent)
	if err := e.resyncFuturesReplies(ctx, conn, state); err != nil {
		e.reportFuturesWebsocketError(ctx, fmt.Errorf("unsubscribing: %w", err))
	}
	return common.AppendError(errs, e.Websocket.RemoveSubscriptions(conn, sent...))
}

// reportFuturesWebsocketError relays an error no caller is waiting for, as the websocket reader relays a handler's
func (e *Exchange) reportFuturesWebsocketError(ctx context.Context, err error) {
	if errSend := e.Websocket.DataHandler.Send(ctx, err); errSend != nil {
		log.Errorf(log.WebsocketMgr, "%s: %s %s", e.Name, errSend, err)
	}
}

// websocketFuturesLogin logs a futures connection in, once per connection
func (e *Exchange) websocketFuturesLogin(ctx context.Context, conn websocket.Connection) error {
	e.futuresLoginMu.Lock()
	defer e.futuresLoginMu.Unlock()
	if e.futuresLoginConn == conn {
		return nil
	}
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return err
	}
	requestTime := strconv.FormatInt(time.Now().UnixMilli(), 10)
	mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte(creds.Key+requestTime), []byte(creds.Secret))
	if err != nil {
		return err
	}
	// Kept before the login is sent, as the venue's pushes can follow its reply at once
	e.futuresLoginCredentials.Store(creds)
	if err := e.futuresWebsocketRequest(ctx, conn, &WebsocketFuturesRequest{
		Method: futuresMethodLogin,
		Param: &WebsocketFuturesLoginParams{
			APIKey:      creds.Key,
			RequestTime: requestTime,
			Signature:   hex.EncodeToString(mac),
		},
	}); err != nil {
		return err
	}
	e.futuresLoginConn = conn
	return nil
}

// websocketFuturesSubscribePrivate subscribes to private futures channels, refusing those whose pushes are not relayed.
// After a login the venue pushes every private channel, so the subscriptions are recorded and the pushes of channels
// without one are dropped. They are recorded before the login is sent, as the venue's pushes can follow its reply at
// once, and removed should it fail. Each is recorded by its channel's own name, as those generated are: the default key
// leaves out the venue's name, so it would not tell apart two channels holding that alone
func (e *Exchange) websocketFuturesSubscribePrivate(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
	var errs error
	recorded := make(subscription.List, 0, len(subs))
	for _, s := range subs {
		channel := futuresPrivateChannelOf(s)
		if channel == "" {
			errs = common.AppendError(errs, fmt.Errorf("%w: %s: %w", websocket.ErrSubscriptionFailure, cmp.Or(s.QualifiedChannel, s.Channel), subscription.ErrNotSupported))
			continue
		}
		// One being renewed has the name already, and the handler can still be reading it
		if s.Channel != channel {
			s.Channel = channel
		}
		if err := e.Websocket.AddSubscriptions(conn, s); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("%w: %s: %w", websocket.ErrSubscriptionFailure, s.QualifiedChannel, err))
			continue
		}
		recorded = append(recorded, s)
	}
	if len(recorded) == 0 {
		return errs
	}
	if err := e.websocketFuturesLogin(ctx, conn); err != nil {
		// Removal goes by key, and while the login waited another call can have removed one and subscribed its channel again
		held := e.Websocket.GetSubscriptions()
		recorded = slices.DeleteFunc(recorded, func(s *subscription.Subscription) bool { return !slices.Contains(held, s) })
		return common.AppendError(errs, common.AppendError(fmt.Errorf("%w: %w", websocket.ErrSubscriptionFailure, err), e.Websocket.RemoveSubscriptions(conn, recorded...)))
	}
	for _, s := range recorded {
		errs = common.AppendError(errs, s.SetState(subscription.SubscribedState))
	}
	return errs
}

// websocketFuturesUnsubscribePrivate unsubscribes from private futures channels, whose pushes are then dropped
func (e *Exchange) websocketFuturesUnsubscribePrivate(_ context.Context, conn websocket.Connection, subs subscription.List) error {
	return e.Websocket.RemoveSubscriptions(conn, subs...)
}

// isFuturesPrivateChannel reports whether an expanded subscription is to a private futures channel
func isFuturesPrivateChannel(s *subscription.Subscription) bool {
	return strings.HasPrefix(s.QualifiedChannel, futuresPrivateChannelStart)
}

// futuresPrivateChannelOf returns the private futures channel a subscription asks for, going by the venue's name for it
// if the subscription holds one and by its own otherwise, or an empty string if the channel's pushes are not relayed
func futuresPrivateChannelOf(s *subscription.Subscription) string {
	if s.Asset == asset.Futures {
		for channel, venueChannel := range futuresPrivateChannels {
			if s.QualifiedChannel == venueChannel || (s.QualifiedChannel == "" && s.Channel == channel) {
				return channel
			}
		}
	}
	return ""
}

// generateFuturesPublicSubscriptions returns the configured subscriptions to the public futures channels. Of the futures
// subscriptions which can't be expanded it reports those without the Authenticated flag; the private connection reports
// the others, which are only expanded when it can be used
func (e *Exchange) generateFuturesPublicSubscriptions(_ context.Context) (subscription.List, error) {
	subs, err := e.generateSubscriptions(func(s *subscription.Subscription) bool { return s.Asset == asset.Futures && !s.Authenticated })
	return slices.DeleteFunc(subs, func(s *subscription.Subscription) bool {
		return s.Asset != asset.Futures || isFuturesPrivateChannel(s)
	}), err
}

// generateFuturesPrivateSubscriptions returns the configured subscriptions to the private futures channels, none
// unless the authenticated websocket can be used, and reports the futures subscriptions with the Authenticated flag
// which can't be expanded and those to a private channel whose pushes are not relayed. A login has the venue push every
// private channel, whatever pairs, levels or interval a subscription names, so each channel is subscribed once, as first
// configured but by its own name and without levels or an interval: the subscriptions then share one logged-in
// connection, whose pushes are relayed once
func (e *Exchange) generateFuturesPrivateSubscriptions(_ context.Context) (subscription.List, error) {
	if !e.Websocket.CanUseAuthenticatedEndpoints() {
		return nil, nil
	}
	subs, err := e.generateSubscriptions(func(s *subscription.Subscription) bool { return s.Asset == asset.Futures && s.Authenticated })
	private := make(subscription.List, 0, len(futuresPrivateChannels))
	channels := make(common.Seen[string], len(futuresPrivateChannels))
	for _, s := range subs {
		if s.Asset != asset.Futures || !isFuturesPrivateChannel(s) {
			continue
		}
		channel := futuresPrivateChannelOf(s)
		if channel == "" {
			err = common.AppendError(err, fmt.Errorf("%w: %s: %w", websocket.ErrSubscriptionPartial, s.QualifiedChannel, subscription.ErrNotSupported))
			continue
		}
		if channels.CheckAndRecord(channel) {
			continue
		}
		s = s.Clone()
		s.Channel, s.Levels, s.Interval = channel, 0, 0
		private = append(private, s)
	}
	return private, err
}

// futuresQualifiedChannel returns a futures subscription's qualified channel for a pair, the venue's channel and
// its parameters; a channel the venue does not serve fails the subscription's expansion with the reason
func futuresQualifiedChannel(s *subscription.Subscription, pair currency.Pair) (string, error) {
	if private, ok := futuresPrivateChannels[s.Channel]; ok {
		return private, nil
	}
	sub := s.Clone()
	sub.Pairs = currency.Pairs{pair}
	method, params, err := futuresChannelRequest(sub)
	if err != nil {
		return "", err
	}
	qualified := method + futuresQualifiedSeparator + params.Symbol
	switch {
	case params.Interval != "":
		qualified += futuresQualifiedSeparator + params.Interval
	case params.Limit != 0:
		qualified += futuresQualifiedSeparator + strconv.FormatUint(params.Limit, 10)
	}
	return qualified, nil
}

// isFuturesPairChannel reports whether a futures subscription is made per pair
func isFuturesPairChannel(s *subscription.Subscription) bool {
	_, private := futuresPrivateChannels[s.Channel]
	return !private
}

// futuresSubscriptionTemplate expands futures subscriptions; the private channels carry no pair
func (e *Exchange) futuresSubscriptionTemplate() (*template.Template, error) {
	return template.New("futures.tmpl").
		Funcs(template.FuncMap{
			"qualifiedChannel": futuresQualifiedChannel,
			"isPairChannel":    isFuturesPairChannel,
			"formatPair":       e.FormatExchangeCurrency,
		}).
		Parse(futuresSubscriptionTemplateText)
}

const futuresSubscriptionTemplateText = `
{{- range $asset, $pairs := $.AssetPairs }}
	{{- if isPairChannel $.S }}
		{{- range $p := $pairs }}
			{{- qualifiedChannel $.S $p }}
			{{- $.PairSeparator }}
		{{- end }}
	{{- else }}
		{{- with $p := index $pairs 0 }}{{ qualifiedChannel $.S $p }}{{ end }}
	{{- end }}
	{{- $.AssetSeparator }}
{{- end }}
`

// futuresPrivateChannelSubscribed reports whether a private futures channel is subscribed
func (e *Exchange) futuresPrivateChannelSubscribed(channel string) bool {
	return slices.ContainsFunc(e.Websocket.GetSubscriptions(), func(s *subscription.Subscription) bool { return futuresPrivateChannelOf(s) == channel })
}

// WebsocketFuturesHandleData routes a frame from a futures connection. The venue pushes market data as protobuf, and
// sends its replies, pongs and private pushes as JSON objects
func (e *Exchange) WebsocketFuturesHandleData(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	if !bytes.HasPrefix(respRaw, []byte("{")) {
		return e.handleFuturesMarketPush(ctx, respRaw)
	}
	var resp *WebsocketFuturesResponse
	if err := json.Unmarshal(respRaw, &resp); err != nil {
		return err
	}
	switch {
	case resp.Channel == futuresChannelPong:
		return nil
	case strings.HasPrefix(resp.Channel, futuresChannelReplyPrefix):
		if conn.IncomingWithData(futuresWebsocketReplySignature, respRaw) {
			return nil
		}
		if resp.Channel == futuresChannelError && !bytes.Contains(resp.Data, []byte(futuresResyncMarkerPrefix)) {
			// No request is waiting, so the refusal is reported rather than lost
			return fmt.Errorf("%w: %s", errFuturesWebsocketRejected, resp.Data)
		}
		// A reply arriving after its request timed out is already reported by the request, and a marker is refused by
		// design
		return nil
	case !strings.HasPrefix(resp.Channel, futuresChannelPushPrefix):
		return e.wsUnhandled(ctx, respRaw)
	}
	switch strings.TrimPrefix(resp.Channel, futuresChannelPushPrefix) {
	case futuresChannelOrder:
		if !e.futuresPrivateChannelSubscribed(subscription.MyOrdersChannel) {
			return nil
		}
		return e.processFuturesOrder(ctx, resp.Data)
	case futuresChannelOrderDeal:
		if !e.futuresPrivateChannelSubscribed(subscription.MyTradesChannel) {
			return nil
		}
		return e.processFuturesFill(ctx, resp.Data)
	case futuresChannelAsset:
		if !e.futuresPrivateChannelSubscribed(subscription.MyAccountChannel) {
			return nil
		}
		return e.processFuturesAsset(ctx, resp.Data)
	case futuresChannelPosition:
		if !e.futuresPrivateChannelSubscribed(FuturesPositionsChannel) {
			return nil
		}
		return e.processFuturesPosition(ctx, resp.Data)
	}
	// The venue pushes every private channel after a login, and those without a mapping are not subscribable
	if strings.HasPrefix(resp.Channel, futuresChannelPushPrefix+futuresPrivateChannelStart) {
		return nil
	}
	return e.wsUnhandled(ctx, respRaw)
}

// handleFuturesMarketPush routes a market push, which the venue sends as protobuf
func (e *Exchange) handleFuturesMarketPush(ctx context.Context, respRaw []byte) error {
	push := new(futurespb.ContractWrapper)
	if err := proto.Unmarshal(respRaw, push); err != nil {
		return fmt.Errorf("decoding a futures market push: %w", err)
	}
	switch data := push.GetData().(type) {
	case *futurespb.ContractWrapper_TickerDetail:
		return e.processFuturesTicker(ctx, data.TickerDetail)
	case *futurespb.ContractWrapper_Deal:
		return e.processFuturesTrades(ctx, push.GetSymbol(), data.Deal)
	case *futurespb.ContractWrapper_Deals:
		return e.processFuturesTrades(ctx, push.GetSymbol(), data.Deals.GetDeals()...)
	case *futurespb.ContractWrapper_DepthInfo:
		return e.processFuturesOrderbook(ctx, push.GetSymbol(), futuresPushTime(push.GetTs()), data.DepthInfo)
	case *futurespb.ContractWrapper_WsKline:
		return e.processFuturesCandle(ctx, data.WsKline)
	}
	// The frame is binary, so it is reported by its channel and in hex
	return e.wsUnhandled(ctx, []byte(push.GetChannel()+" "+hex.EncodeToString(respRaw)))
}

// futuresPushNumber is a numeric field of a futures market push, which the venue sends as a decimal string
type futuresPushNumber struct {
	name  string
	value string
	dst   *float64
}

// parseFuturesPushNumbers parses the numeric fields of a futures market push, reading an omitted one as zero. NaN and
// infinities, which parse as floats but are no decimal the venue sends, are refused
func parseFuturesPushNumbers(fields ...futuresPushNumber) error {
	for _, f := range fields {
		v, err := parseOptionalFloat(f.value)
		if err != nil {
			return fmt.Errorf("futures push field %s: %w", f.name, err)
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("futures push field %s: %q: %w", f.name, f.value, errNumberNotFinite)
		}
		*f.dst = v
	}
	return nil
}

// futuresPushTime returns a push's time from milliseconds, an omitted one being unset rather than the epoch, so that
// the ticker store stamps its own time and the trade buffer and order book refuse an entry without one
func futuresPushTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// futuresPushContract returns the details a pushed ticker or candle needs if they are held. If not, it has them read for
// later ones, unless a read is under way already. It can't wait for them, as the connection's order books would too
func (e *Exchange) futuresPushContract(ctx context.Context, symbol string) (*FuturesContractResponse, error) {
	if c := e.heldFuturesContract(symbol); c != nil {
		return c, nil
	}
	if e.futuresContractsReading.CompareAndSwap(false, true) {
		readCtx, cancel := context.WithCancel(ctx)
		e.Websocket.Wg.Go(func() {
			defer e.futuresContractsReading.Store(false)
			defer cancel()
			if _, err := e.futuresContract(readCtx, symbol); err != nil {
				log.Warnf(log.WebsocketMgr, "%s: futures contract details unavailable: %v", e.Name, err)
			}
		})
		// A shutdown waits for the read, and a flush opens connections whose context the shutdown doesn't end
		e.Websocket.Wg.Go(func() {
			defer cancel()
			select {
			case <-readCtx.Done():
			case <-e.Websocket.ShutdownC:
			}
		})
	}
	return nil, fmt.Errorf("%w: %s", errContractUnread, symbol)
}

// processFuturesTicker stores a contract's pushed ticker and relays it
func (e *Exchange) processFuturesTicker(ctx context.Context, t *futurespb.TickerDetail) error {
	var last, high, low, bid, ask, contracts, turnover, holdVolume, fairPrice, indexPrice float64
	if err := parseFuturesPushNumbers(
		futuresPushNumber{"TickerDetail.lastPrice", t.GetLastPrice(), &last},
		futuresPushNumber{"TickerDetail.high24Price", t.GetHigh24Price(), &high},
		futuresPushNumber{"TickerDetail.lower24Price", t.GetLower24Price(), &low},
		futuresPushNumber{"TickerDetail.bid1", t.GetBid1(), &bid},
		futuresPushNumber{"TickerDetail.ask1", t.GetAsk1(), &ask},
		futuresPushNumber{"TickerDetail.volume24", t.GetVolume24(), &contracts},
		futuresPushNumber{"TickerDetail.amount24", t.GetAmount24(), &turnover},
		futuresPushNumber{"TickerDetail.holdVol", t.GetHoldVol(), &holdVolume},
		futuresPushNumber{"TickerDetail.fairPrice", t.GetFairPrice(), &fairPrice},
		futuresPushNumber{"TickerDetail.indexPrice", t.GetIndexPrice(), &indexPrice},
	); err != nil {
		return err
	}
	pair, err := e.MatchSymbolWithAvailablePairs(t.GetSymbol(), asset.Futures, true)
	if err != nil {
		return err
	}
	contract, err := e.futuresPushContract(ctx, t.GetSymbol())
	if err != nil {
		return err
	}
	baseVolume, quoteVolume := futuresVolumes(contract, contracts, turnover)
	tick := &ticker.Price{
		Pair:         pair,
		ExchangeName: e.Name,
		AssetType:    asset.Futures,
		Last:         last,
		High:         high,
		Low:          low,
		Bid:          bid,
		Ask:          ask,
		BaseVolume:   baseVolume,
		QuoteVolume:  quoteVolume,
		OpenInterest: holdVolume * contract.ContractSize,
		MarkPrice:    fairPrice,
		IndexPrice:   indexPrice,
		LastUpdated:  futuresPushTime(t.GetTimestamp()),
	}
	if err := ticker.ProcessTicker(tick); err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, tick)
}

// processFuturesTrades relays a contract's pushed trades; volumes are in contracts. The venue merges the trades of a
// period into one unless a subscription turns merging off, as GoCryptoTrader's does
func (e *Exchange) processFuturesTrades(ctx context.Context, symbol string, deals ...*futurespb.Deal) error {
	saveTradeData := e.IsSaveTradeDataEnabled()
	tradeFeed := e.IsTradeFeedEnabled()
	if !saveTradeData && !tradeFeed {
		return nil
	}
	pair, err := e.MatchSymbolWithAvailablePairs(symbol, asset.Futures, true)
	if err != nil {
		return err
	}
	trades := make([]trade.Data, len(deals))
	for i, d := range deals {
		if err := parseFuturesPushNumbers(
			futuresPushNumber{"Deal.p", d.GetP(), &trades[i].Price},
			futuresPushNumber{"Deal.v", d.GetV(), &trades[i].Amount},
		); err != nil {
			return err
		}
		trades[i].Exchange = e.Name
		trades[i].CurrencyPair = pair
		trades[i].AssetType = asset.Futures
		trades[i].Side = futuresTradeSide(d.GetT())
		trades[i].Timestamp = futuresPushTime(d.GetTs())
		// A merged trade carries no trade ID, and the venue sends an ID of 0 where there is none
		if id := d.GetI(); id != 0 {
			trades[i].TID = strconv.FormatInt(id, 10)
		}
	}
	if len(trades) == 0 {
		return nil
	}
	if tradeFeed {
		if err := e.Websocket.DataHandler.Send(ctx, trades); err != nil {
			return err
		}
	}
	if saveTradeData {
		// AddTradesToBuffer writes to the trades it is given, so it gets its own copy
		return trade.AddTradesToBuffer(slices.Clone(trades)...)
	}
	return nil
}

// futuresPushLevels returns a side of a pushed order book, named for its errors, as order book levels; amounts are in
// contracts
func futuresPushLevels(side string, items []*futurespb.DepthItem) (orderbook.Levels, error) {
	levels := make(orderbook.Levels, len(items))
	for i, item := range items {
		if err := parseFuturesPushNumbers(
			futuresPushNumber{side + ".price", item.GetPrice(), &levels[i].Price},
			futuresPushNumber{side + ".vol", item.GetVol(), &levels[i].Amount},
		); err != nil {
			return nil, err
		}
		levels[i].OrderCount = int64(item.GetCount())
	}
	return levels, nil
}

// processFuturesOrderbook loads a contract's pushed order book, a full snapshot of its levels in contracts
func (e *Exchange) processFuturesOrderbook(ctx context.Context, symbol string, pushed time.Time, depth *futurespb.DepthInfo) error {
	pair, err := e.MatchSymbolWithAvailablePairs(symbol, asset.Futures, true)
	if err != nil {
		return err
	}
	bids, err := futuresPushLevels("DepthInfo.bids", depth.GetBids())
	if err != nil {
		return err
	}
	asks, err := futuresPushLevels("DepthInfo.asks", depth.GetAsks())
	if err != nil {
		return err
	}
	lastUpdated := pushed
	if cts := depth.GetCts(); cts != 0 {
		lastUpdated = time.UnixMilli(cts)
	}
	return e.Websocket.Orderbook.LoadSnapshot(ctx, &orderbook.Book{
		Exchange:          e.Name,
		Asset:             asset.Futures,
		Pair:              pair,
		Bids:              bids,
		Asks:              asks,
		LastUpdated:       lastUpdated,
		LastPushed:        pushed,
		LastUpdateID:      depth.GetVersion(),
		ValidateOrderbook: e.ValidateOrderbook,
	})
}

// processFuturesCandle relays a contract's forming candle; its volume is restated from contracts in the base currency
func (e *Exchange) processFuturesCandle(ctx context.Context, c *futurespb.WsKLine) error {
	var open, closePrice, high, low, turnover, contracts float64
	if err := parseFuturesPushNumbers(
		futuresPushNumber{"WsKLine.o", c.GetO(), &open},
		futuresPushNumber{"WsKLine.c", c.GetC(), &closePrice},
		futuresPushNumber{"WsKLine.h", c.GetH(), &high},
		futuresPushNumber{"WsKLine.l", c.GetL(), &low},
		futuresPushNumber{"WsKLine.a", c.GetA(), &turnover},
		futuresPushNumber{"WsKLine.q", c.GetQ(), &contracts},
	); err != nil {
		return err
	}
	pair, err := e.MatchSymbolWithAvailablePairs(c.GetSymbol(), asset.Futures, true)
	if err != nil {
		return err
	}
	// The protobuf interval's names are the venue's JSON names
	interval, err := futuresIntervalFromString(c.GetInterval().String())
	if err != nil {
		return err
	}
	contract, err := e.futuresPushContract(ctx, c.GetSymbol())
	if err != nil {
		return err
	}
	baseVolume, _ := futuresVolumes(contract, contracts, turnover)
	return e.Websocket.DataHandler.Send(ctx, kline.Item{
		Pair:     pair,
		Exchange: e.Name,
		Asset:    asset.Futures,
		Interval: interval,
		Candles: []kline.Candle{{
			Time:   futuresPushTime(c.GetT() * 1000),
			Open:   open,
			High:   high,
			Low:    low,
			Close:  closePrice,
			Volume: baseVolume,
			// The venue pushes a window repeatedly while it is open and sends no closing frame
			ValidationIssues: kline.PartialCandle,
		}},
	})
}

// processFuturesOrder relays a pushed futures order, whose fees are the order's so far
func (e *Exchange) processFuturesOrder(ctx context.Context, data []byte) error {
	var o FuturesOrderResponse
	if err := json.Unmarshal(data, &o); err != nil {
		return err
	}
	detail, err := e.futuresOrderDetail(ctx, &o)
	if err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, &detail)
}

// processFuturesFill relays a pushed fill of one of the account's futures orders; its amount is in contracts
func (e *Exchange) processFuturesFill(ctx context.Context, data []byte) error {
	var d FuturesOrderDealResponse
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	pair, err := e.futuresSymbolPair(d.Symbol)
	if err != nil {
		return err
	}
	side, _ := orderSideFromFuturesSide(d.Side)
	return e.Websocket.DataHandler.Send(ctx, []fill.Data{{
		ID:            d.ID.String(),
		TradeID:       d.ID.String(),
		Timestamp:     d.Timestamp.Time(),
		Exchange:      e.Name,
		AssetType:     asset.Futures,
		CurrencyPair:  pair,
		Side:          side,
		OrderID:       d.OrderID.String(),
		ClientOrderID: d.ExternalOrderID,
		Price:         d.Price,
		Amount:        d.Volume,
	}})
}

// processFuturesAsset stores a pushed futures account balance for the account logged in, whichever is configured since,
// and relays it
func (e *Exchange) processFuturesAsset(ctx context.Context, data []byte) error {
	var a WebsocketFuturesAsset
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	if a.Currency.IsEmpty() {
		return fmt.Errorf("%w: futures balance push", currency.ErrCurrencyCodeEmpty)
	}
	if creds := e.futuresLoginCredentials.Load(); creds != nil {
		ctx = accounts.DeployCredentialsToContext(ctx, creds)
	}
	pushed := futuresBalance(a.AvailableBalance, a.FrozenBalance, a.PositionMargin)
	balance, err := e.Accounts.UpdateBalance(ctx, "", asset.Futures, a.Currency, func(b *accounts.Balance) {
		b.Total, b.Hold, b.Free = pushed.Total, pushed.Hold, pushed.Free
	})
	if err != nil {
		return err
	}
	subAccount := accounts.NewSubAccount(asset.Futures, "")
	subAccount.Balances.Set(a.Currency, balance)
	return e.Websocket.DataHandler.Send(ctx, accounts.SubAccounts{subAccount})
}

// processFuturesPosition relays a pushed futures position; sizes are in contracts
func (e *Exchange) processFuturesPosition(ctx context.Context, data []byte) error {
	var p FuturesPositionResponse
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	pair, err := e.futuresSymbolPair(p.Symbol)
	if err != nil {
		return err
	}
	status := order.Open
	var closeDate time.Time
	if p.State == FuturesPositionStateClosed {
		status, closeDate = order.Closed, p.UpdateTime.Time()
	}
	direction := futuresPositionSide(p.PositionType)
	position := futures.Position{
		Exchange:                  e.Name,
		Asset:                     asset.Futures,
		Pair:                      pair,
		Underlying:                pair.Base,
		Leverage:                  decimal.NewFromInt(int64(min(p.Leverage, math.MaxInt64))),
		PositionMargin:            decimal.MustFromFloat(p.InitialMargin),
		InitialMarginRequirement:  decimal.MustFromFloat(p.InitialMargin),
		MaintenanceMarginFraction: decimal.MustFromFloat(p.MarginRatio),
		EstimatedLiquidationPrice: decimal.MustFromFloat(p.LiquidatePrice),
		UpdateID:                  int64(min(p.Version, math.MaxInt64)),
		RealisedPNL:               decimal.MustFromFloat(p.RealisedPNL),
		UnrealisedPNL:             decimal.MustFromFloat(p.unrealisedPNL()),
		Status:                    status,
		OpeningDate:               p.CreateTime.Time(),
		OpeningPrice:              decimal.MustFromFloat(p.OpenAveragePrice),
		OpeningDirection:          direction,
		LatestSize:                decimal.MustFromFloat(p.HoldVolume),
		LatestDirection:           direction,
		LastUpdated:               p.UpdateTime.Time(),
		CloseDate:                 closeDate,
	}
	if contract, err := e.futuresContract(ctx, p.Symbol); err == nil {
		position.CollateralCurrency = contract.SettleCoin
	}
	return e.Websocket.DataHandler.Send(ctx, []futures.Position{position})
}
