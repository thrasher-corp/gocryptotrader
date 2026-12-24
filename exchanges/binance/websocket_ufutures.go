package binance

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket/orderbookmanager"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/log"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

// USDⓈ-M and options share the fstream host and its routes; each product gets its own connections so their handlers
// never see the other's payloads
const (
	fstreamHost = "wss://fstream.binance.com"

	fstreamPublicRoute  = "/public/stream"
	fstreamMarketRoute  = "/market/stream"
	fstreamPrivateRoute = "/private/stream"

	usdtmPublicFilter  = "usd-m-public"
	usdtmMarketFilter  = "usd-m-market"
	usdtmPrivateFilter = "usd-m-private"

	userDataStreamChannel = "userDataStream"

	derivativesSubscriptionBatchSize  = 50
	userDataKeepaliveInterval         = 30 * time.Minute
	derivativesOrderbookSnapshotLimit = 1000

	wsListSubscriptionsMethod = "LIST_SUBSCRIPTIONS"
	wsSetPropertyMethod       = "SET_PROPERTY"
)

var (
	errUnhandledStreamEvent    = errors.New("unhandled stream event")
	errUnknownSymbolType       = errors.New("unknown symbol type")
	errListenKeyEmpty          = errors.New("listen key empty")
	errOrderbookSyncNotSetUp   = errors.New("websocket order book synchronisation not set up")
	errStreamRequestRejected   = errors.New("stream request rejected")
	errUnexpectedStreamResult  = errors.New("unexpected stream request result")
	errUnsupportedStreamOption = errors.New("unsupported stream option")
	errListenKeyExpired        = errors.New("listen key expired")
	errUpdateIDOutOfRange      = errors.New("order book update ID out of range")
)

// futuresKlineIntervals are the candle intervals the USDⓈ-M and COIN-M kline streams accept
var futuresKlineIntervals = []kline.Interval{
	kline.OneMin, kline.ThreeMin, kline.FiveMin, kline.FifteenMin, kline.ThirtyMin, kline.OneHour, kline.TwoHour,
	kline.FourHour, kline.SixHour, kline.EightHour, kline.TwelveHour, kline.OneDay, kline.ThreeDay, kline.OneWeek,
	kline.OneMonth,
}

// WebsocketDerivativesConnect dials a USDⓈ-M, COIN-M or options stream connection at its configured URL. Gorilla
// answers the pings the servers send, every 3 minutes for USDⓈ-M and COIN-M and every 5 minutes for options
func (e *Exchange) WebsocketDerivativesConnect(ctx context.Context, conn websocket.Connection) error {
	dialer := gws.Dialer{
		HandshakeTimeout: e.Config.HTTPTimeout,
		Proxy:            http.ProxyFromEnvironment,
	}
	if err := conn.Dial(ctx, &dialer, http.Header{}, nil); err != nil {
		return fmt.Errorf("error dialling derivatives stream: %w", err)
	}
	conn.SetupPingHandler(wsConnectionMessageRate, websocket.PingHandler{
		UseGorillaHandler: true,
		MessageType:       gws.PongMessage,
		Delay:             pingDelay,
	})
	return nil
}

// generateUSDTMarginedFuturesPublicSubscriptions returns the USDⓈ-M /public stream subscriptions, its order books
func (e *Exchange) generateUSDTMarginedFuturesPublicSubscriptions(_ context.Context) (subscription.List, error) {
	return e.generateDerivativesSubscriptions(asset.USDTMarginedFutures, isOrderbookSubscription)
}

// generateUSDTMarginedFuturesMarketSubscriptions returns the USDⓈ-M /market stream subscriptions, all but its order
// books
func (e *Exchange) generateUSDTMarginedFuturesMarketSubscriptions(_ context.Context) (subscription.List, error) {
	return e.generateDerivativesSubscriptions(asset.USDTMarginedFutures, func(s *subscription.Subscription) bool { return !isOrderbookSubscription(s) })
}

// isOrderbookSubscription reports whether a subscription streams an order book
func isOrderbookSubscription(s *subscription.Subscription) bool {
	return s.Channel == subscription.OrderbookChannel
}

// generateUSDTMarginedFuturesUserDataSubscriptions returns the USDⓈ-M user data stream subscription when it can be used
func (e *Exchange) generateUSDTMarginedFuturesUserDataSubscriptions(ctx context.Context) (subscription.List, error) {
	return e.generateUserDataSubscriptions(ctx, asset.USDTMarginedFutures)
}

// generateDerivativesSubscriptions expands an asset's subscriptions, and the all-assets ones, that belong on a connection
// into one subscription of the asset per pair: the subscription's pairs, or every enabled pair. A disabled asset
// generates nothing, so its connection is skipped rather than failing every other connection, and a subscription that
// cannot be expanded, or an order book subscription left out for conflicting with another, is reported as partial
// generation
func (e *Exchange) generateDerivativesSubscriptions(a asset.Item, belongs func(*subscription.Subscription) bool) (subscription.List, error) {
	if !e.GetAssetTypes(true).Contains(a) {
		return subscription.List{}, nil
	}
	enabled, err := e.GetEnabledPairs(a)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", websocket.ErrSubscriptionPartial, a, err)
	}
	var subs subscription.List
	var errs error
	for _, t := range e.Features.Subscriptions {
		if t.Channel == subscription.MyOrdersChannel {
			// Each asset's user data stream already carries its orders, so myOrders is accepted without a stream of its own
			continue
		}
		if (t.Asset != a && t.Asset != asset.All) || !belongs(t) {
			continue
		}
		stream, err := e.derivativesStreamName(a, t)
		if err != nil {
			errs = common.AppendError(errs, err)
			continue
		}
		pairs := t.Pairs
		if len(pairs) == 0 {
			pairs = enabled
		}
		for _, p := range pairs {
			symbol, err := e.FormatSymbol(p, a)
			if err != nil {
				errs = common.AppendError(errs, err)
				continue
			}
			s := t.Clone()
			s.Asset = a
			s.Pairs = currency.Pairs{p}
			// Stream names are lower case
			s.QualifiedChannel = strings.ToLower(symbol) + "@" + stream
			subs = append(subs, s)
		}
	}
	subs, conflicts := oneOrderbookSubscription(distinctSubscriptions(subs))
	if err := common.AppendError(errs, conflicts); err != nil {
		return subs, fmt.Errorf("%w: %s: %w", websocket.ErrSubscriptionPartial, a, err)
	}
	return subs, nil
}

// derivativesStreamName returns the stream name after the symbol for a subscription template
func (e *Exchange) derivativesStreamName(a asset.Item, s *subscription.Subscription) (string, error) {
	switch s.Channel {
	case subscription.TickerChannel:
		if a == asset.Options {
			return "optionTicker", nil
		}
		return "ticker", nil
	case subscription.AllTradesChannel:
		if a == asset.Options {
			return "optionTrade", nil
		}
		return "aggTrade", nil
	case subscription.CandlesChannel:
		intervals := futuresKlineIntervals
		if a == asset.Options {
			intervals = optionsKlineIntervals
		}
		if !slices.Contains(intervals, s.Interval) {
			return "", fmt.Errorf("%w: %s candles %s", kline.ErrUnsupportedInterval, a, s.Interval)
		}
		return "kline_" + e.FormatExchangeKlineInterval(s.Interval), nil
	case subscription.OrderbookChannel:
		var levels string
		switch s.Levels {
		case 0:
		case 5, 10, 20:
			levels = strconv.Itoa(s.Levels)
		default:
			return "", fmt.Errorf("%w: %s order book levels %d", errUnsupportedStreamOption, a, s.Levels)
		}
		switch s.Interval {
		case kline.HundredMilliseconds, kline.FiveHundredMilliseconds:
			return "depth" + levels + "@" + s.Interval.Short(), nil
		case 0:
			// USDⓈ-M and COIN-M push every 250ms without a speed suffix; options require one
			if a != asset.Options {
				return "depth" + levels, nil
			}
		}
		return "", fmt.Errorf("%w: %s order book update speed %s", errUnsupportedStreamOption, a, s.Interval)
	default:
		return "", fmt.Errorf("%w: %s %q", subscription.ErrNotSupported, a, s.Channel)
	}
}

// SubscribeDerivatives subscribes to USDⓈ-M, COIN-M or options streams
func (e *Exchange) SubscribeDerivatives(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
	return e.ParallelChanOp(ctx, subs, func(ctx context.Context, l subscription.List) error {
		return e.manageDerivativesSubscriptions(ctx, conn, wsSubscribeMethod, l)
	}, derivativesSubscriptionBatchSize)
}

// UnsubscribeDerivatives unsubscribes from USDⓈ-M, COIN-M or options streams
func (e *Exchange) UnsubscribeDerivatives(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
	return e.ParallelChanOp(ctx, subs, func(ctx context.Context, l subscription.List) error {
		return e.manageDerivativesSubscriptions(ctx, conn, wsUnsubscribeMethod, l)
	}, derivativesSubscriptionBatchSize)
}

// manageDerivativesSubscriptions sends one SUBSCRIBE or UNSUBSCRIBE request and records the outcome in the store
func (e *Exchange) manageDerivativesSubscriptions(ctx context.Context, conn websocket.Connection, method string, subs subscription.List) error {
	if method == wsSubscribeMethod {
		if err := e.Websocket.AddSubscriptions(conn, subs...); err != nil {
			return err
		}
	} else if err := subs.SetStates(subscription.UnsubscribingState); err != nil {
		return err
	}
	streams := subs.QualifiedChannels()
	params := make([]any, len(streams))
	for i := range streams {
		params[i] = streams[i]
	}
	if err := e.sendDerivativesStreamCommand(ctx, conn, method, params); err != nil {
		err = fmt.Errorf("%w: %w; streams: %s", websocket.ErrSubscriptionFailure, err, strings.Join(streams, ", "))
		if method == wsSubscribeMethod {
			err = common.AppendError(err, e.Websocket.RemoveSubscriptions(conn, subs...))
		}
		return err
	}
	if method == wsSubscribeMethod {
		return subs.SetStates(subscription.SubscribedState)
	}
	return e.Websocket.RemoveSubscriptions(conn, subs...)
}

// sendDerivativesStreamRequest sends a request on a derivatives stream connection and returns its result. The servers
// close the connection after rejecting a request
func (e *Exchange) sendDerivativesStreamRequest(ctx context.Context, conn websocket.Connection, method string, params []any) (json.RawMessage, error) {
	req := &DerivativesStreamRequest{Method: method, Params: params, ID: e.MessageSequence()}
	respRaw, err := conn.SendMessageReturnResponse(ctx, wsConnectionMessageRate, req.ID, req)
	if err != nil {
		return nil, err
	}
	var resp *DerivativesStreamResponse
	if err := json.Unmarshal(respRaw, &resp); err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("%w: %s code %d: %s", errStreamRequestRejected, method, resp.Error.Code, resp.Error.Message)
	}
	return resp.Result, nil
}

// sendDerivativesStreamCommand sends a request whose only successful result is null
func (e *Exchange) sendDerivativesStreamCommand(ctx context.Context, conn websocket.Connection, method string, params []any) error {
	result, err := e.sendDerivativesStreamRequest(ctx, conn, method, params)
	if err != nil {
		return err
	}
	if len(result) != 0 && string(result) != json.Null {
		return fmt.Errorf("%w for %s: %s", errUnexpectedStreamResult, method, result)
	}
	return nil
}

// ListSubscriptions returns the streams a derivatives stream connection is subscribed to
func (e *Exchange) ListSubscriptions(ctx context.Context, conn websocket.Connection) ([]string, error) {
	result, err := e.sendDerivativesStreamRequest(ctx, conn, wsListSubscriptionsMethod, nil)
	if err != nil {
		return nil, err
	}
	var streams []string
	return streams, json.Unmarshal(result, &streams)
}

// SetProperty sets a property of a derivatives stream connection. Binance only supports "combined", which this
// package's handlers require to stay true
func (e *Exchange) SetProperty(ctx context.Context, conn websocket.Connection, property string, value any) error {
	return e.sendDerivativesStreamCommand(ctx, conn, wsSetPropertyMethod, []any{property, value})
}

// configuredAccountContext returns ctx without the credentials and sub-account of a client that enabled the websocket,
// as the websocket manager connects, reconnects and reads under that client's context, while the user data streams are
// the configured account's. Without a usable configured account ctx is returned as it is
func (e *Exchange) configuredAccountContext(ctx context.Context) context.Context {
	if ctx.Value(accounts.ContextCredentialsFlag) == nil && ctx.Value(accounts.ContextSubAccountFlag) == nil {
		return ctx
	}
	configured := context.WithValue(context.WithValue(ctx, accounts.ContextCredentialsFlag, nil), accounts.ContextSubAccountFlag, nil)
	if !e.AreCredentialsValid(configured) {
		return ctx
	}
	return configured
}

// generateUserDataSubscriptions returns a user data stream subscription for an asset when authenticated websocket use
// is possible. The listen key is fetched when subscribing, so none is kept where subscriptions are listed, and
// QualifiedChannel holds the channel's name instead
func (e *Exchange) generateUserDataSubscriptions(ctx context.Context, a asset.Item) (subscription.List, error) {
	ctx = e.configuredAccountContext(ctx)
	if !e.Websocket.CanUseAuthenticatedEndpoints() || !e.GetAssetTypes(true).Contains(a) || !e.AreCredentialsValid(ctx) {
		return subscription.List{}, nil
	}
	return subscription.List{{Channel: userDataStreamChannel, QualifiedChannel: userDataStreamChannel, Asset: a, Authenticated: true}}, nil
}

// SubscribeUserData subscribes a private connection to the user data stream of each subscription's asset and keeps
// its listen key alive. Binance treats a listen key as a stream name on combined connections. A subscription that fails
// stays registered while it is tried again in the background, so that the websocket manager, subscribing through it,
// records it against its connection, which a flush then keeps up, and a flush wanting the stream leaves it to the retry.
// The retry, and the keepalives of a subscription it makes, outlast ctx, as the subscription stays registered until the
// retry subscribes it or the connection or websocket goes down. The streams are those of configuredAccountContext's
// account
func (e *Exchange) SubscribeUserData(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
	ctx = e.configuredAccountContext(ctx)
	var errs error
	for _, s := range subs {
		err := e.subscribeUserDataKeptAlive(ctx, ctx, conn, s)
		if err == nil {
			continue
		}
		errs = common.AppendError(errs, err)
		if e.Websocket.GetSubscription(s) != s {
			// Not registered, or unsubscribed or replaced since, so there is nothing of its own to try again
			continue
		}
		if errors.Is(err, asset.ErrNotSupported) {
			// Nothing tries such a subscription again, so it is not left registered
			errs = common.AppendError(errs, e.Websocket.RemoveSubscriptions(conn, s))
			continue
		}
		// A resubscription that failed is over, so the subscription waits to be subscribed again, as its retry requires
		if s.State() == subscription.ResubscribingState {
			// SetState refuses only the state the subscription is in already
			_ = s.SetState(subscription.SubscribingState)
		}
		retryCtx := context.WithoutCancel(ctx)
		e.retryUserDataSubscription(retryCtx, conn, s, s.Asset, false, func(attemptCtx context.Context) (bool, error) {
			return e.resubscribeUserData(attemptCtx, retryCtx, conn, s)
		})
	}
	return errs
}

// resubscribeUserData subscribes a private connection again to the user data stream of a subscription that failed,
// which stays registered while it is tried again, reporting whether it is done trying: once the subscription is
// subscribed, or no longer both registered and being subscribed, as an unsubscription, a replacement or the websocket
// manager's resubscription leaves it. While the stream is not wanted, it waits, as a flush that no longer wants the
// stream unsubscribes it. The attempt is made under ctx, which ends with the retry, and the listen key is kept alive
// under keepAliveCtx, as when the connection first subscribed
func (e *Exchange) resubscribeUserData(ctx, keepAliveCtx context.Context, conn websocket.Connection, s *subscription.Subscription) (done bool, err error) {
	if e.Websocket.GetSubscription(s) != s || s.State() != subscription.SubscribingState {
		return true, nil
	}
	wanted, err := e.generateUserDataSubscriptions(ctx, s.Asset)
	if err != nil || len(wanted) == 0 {
		return false, err
	}
	if err := e.subscribeListenKey(ctx, keepAliveCtx, conn, s); err != nil {
		return false, err
	}
	return true, nil
}

// subscribeUserDataKeptAlive registers a subscription, subscribes it under ctx and keeps its listen key alive under
// keepAliveCtx. A subscription already unsubscribing or unsubscribed and no longer registered, such as the websocket
// manager's resubscription passes, is subscribed afresh. One that fails stays registered, for its caller to try again
// or remove
func (e *Exchange) subscribeUserDataKeptAlive(ctx, keepAliveCtx context.Context, conn websocket.Connection, s *subscription.Subscription) error {
	if isUnsubscribedState(s.State()) && e.Websocket.GetSubscription(s) != s {
		// SetState refuses only the state the subscription is in already, which is the one wanted here
		_ = s.SetState(subscription.SubscribingState)
	}
	if err := e.Websocket.AddSubscriptions(conn, s); err != nil {
		return err
	}
	return e.subscribeListenKey(ctx, keepAliveCtx, conn, s)
}

// subscribeListenKey subscribes a connection under ctx to the account's active listen key for a registered user data
// stream subscription, and keeps the key alive under keepAliveCtx. A subscription unsubscribed or replaced while its
// listen key is requested, through it or an equivalent subscription, is left as it is, as subscribing then would undo
// the unsubscription, and one unsubscribed or replaced while Binance's acknowledgement is awaited is neither marked
// subscribed nor kept alive. One marked subscribed answers the awaiting expiries its key replaces
func (e *Exchange) subscribeListenKey(ctx, keepAliveCtx context.Context, conn websocket.Connection, s *subscription.Subscription) error {
	// An unsubscription removes the registered subscription matching the one it is given, which may be another object
	ended := func() bool {
		return isUnsubscribedState(s.State()) || e.Websocket.GetSubscription(s) != s
	}
	listenKey, req, err := e.requestListenKey(ctx, s.Asset)
	if err == nil {
		if ended() {
			return nil
		}
		err = e.sendDerivativesStreamCommand(ctx, conn, wsSubscribeMethod, []any{listenKey})
	}
	if err != nil {
		return fmt.Errorf("%w: %s user data stream: %w", websocket.ErrSubscriptionFailure, s.Asset, err)
	}
	if ended() {
		return nil
	}
	if err := s.SetState(subscription.SubscribedState); err != nil {
		return err
	}
	e.relayListenKeyRenewed(ctx, conn, s.Asset, listenKey, req, func() bool { return !ended() })
	e.keepUserDataStreamAlive(keepAliveCtx, conn, s)
	return nil
}

// isUnsubscribedState reports whether a subscription state is one an unsubscription leaves
func isUnsubscribedState(state subscription.State) bool {
	return state == subscription.UnsubscribingState || state == subscription.UnsubscribedState
}

// UnsubscribeUserData unsubscribes a private connection from its user data streams. The account's active listen key
// is fetched again because a renewal may have replaced the one first subscribed; it is not closed, since every
// client of the account shares it. A failed unsubscription ends the subscription too, as one left registered would
// neither be kept alive and renewed nor be subscribed again by a flush that wants the stream. The streams are those of
// configuredAccountContext's account
func (e *Exchange) UnsubscribeUserData(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
	ctx = e.configuredAccountContext(ctx)
	var errs error
	for _, s := range subs {
		if err := s.SetState(subscription.UnsubscribingState); err != nil {
			errs = common.AppendError(errs, err)
			continue
		}
		listenKey, err := e.startUserDataStream(ctx, s.Asset)
		if err == nil {
			err = e.sendDerivativesStreamCommand(ctx, conn, wsUnsubscribeMethod, []any{listenKey})
		}
		if err != nil {
			errs = common.AppendError(errs, fmt.Errorf("%w: %s user data stream: %w", websocket.ErrSubscriptionFailure, s.Asset, err))
		}
		errs = common.AppendError(errs, e.Websocket.RemoveSubscriptions(conn, s))
	}
	return errs
}

// startUserDataStream returns the account's active listen key for an asset, creating one when none is active
func (e *Exchange) startUserDataStream(ctx context.Context, a asset.Item) (string, error) {
	var listenKey string
	switch a {
	case asset.USDTMarginedFutures:
		resp, err := e.StartUSDTMarginedFuturesUserDataStream(ctx)
		if err != nil {
			return "", err
		}
		listenKey = resp.ListenKey
	case asset.CoinMarginedFutures:
		resp, err := e.StartCoinMarginedFuturesUserDataStream(ctx)
		if err != nil {
			return "", err
		}
		listenKey = resp.ListenKey
	case asset.Options:
		resp, err := e.StartOptionsUserDataStream(ctx)
		if err != nil {
			return "", err
		}
		listenKey = resp.ListenKey
	case asset.Margin:
		resp, err := e.StartMarginUserDataStream(ctx)
		if err != nil {
			return "", err
		}
		listenKey = resp.ListenKey
	default:
		return "", fmt.Errorf("%w: %s user data stream", asset.ErrNotSupported, a)
	}
	if listenKey == "" {
		return "", fmt.Errorf("%w: %s", errListenKeyEmpty, a)
	}
	return listenKey, nil
}

// requestListenKey returns the account's active listen key for an asset, for a subscription of it, and what the request
// found before it was made, which tells the expiries the subscription recovers from
func (e *Exchange) requestListenKey(ctx context.Context, a asset.Item) (string, listenKeyRequest, error) {
	ctx, creds, err := e.pinCredentials(ctx)
	if err != nil {
		return "", listenKeyRequest{}, err
	}
	req := e.listenKeyExpiries.requesting(creds.Key)
	listenKey, err := e.startUserDataStream(ctx, a)
	if err != nil {
		return "", req, err
	}
	e.listenKeyExpiries.returned(a, listenKey, req)
	e.listenKeyAccounts.record(listenKey, creds)
	return listenKey, req, nil
}

// pinCredentials returns ctx carrying the credentials a request under it signs with, and those credentials, so that what
// the reply records is kept for the account that signed the request, should the exchange's credentials or those in ctx's
// store change meanwhile. Without usable credentials it returns ctx unchanged with the error
func (e *Exchange) pinCredentials(ctx context.Context) (context.Context, *accounts.Credentials, error) {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return ctx, nil, err
	}
	return accounts.DeployCredentialsToContext(ctx, creds), creds, nil
}

// signingContext returns ctx carrying the credentials a request under it signs with, so that a call making several
// signs them all for one account. Without usable credentials it returns ctx unchanged, as a request that needs them
// returns the error
func (e *Exchange) signingContext(ctx context.Context) context.Context {
	ctx, _, _ = e.pinCredentials(ctx)
	return ctx
}

// keepaliveUserDataStream extends the validity of the account's listen key for an asset
func (e *Exchange) keepaliveUserDataStream(ctx context.Context, a asset.Item) error {
	switch a {
	case asset.USDTMarginedFutures:
		_, err := e.KeepaliveUSDTMarginedFuturesUserDataStream(ctx)
		return err
	case asset.CoinMarginedFutures:
		_, err := e.KeepaliveCoinMarginedFuturesUserDataStream(ctx)
		return err
	case asset.Options:
		return e.KeepaliveOptionsUserDataStream(ctx)
	case asset.Margin:
		return e.KeepaliveMarginUserDataStream(ctx)
	default:
		return fmt.Errorf("%w: %s user data stream", asset.ErrNotSupported, a)
	}
}

// keepUserDataStreamAlive extends a user data stream's listen key every 30 minutes, as a key expires 60 minutes after
// its last keepalive, until the websocket shuts down or the stream is unsubscribed
func (e *Exchange) keepUserDataStreamAlive(ctx context.Context, conn websocket.Connection, s *subscription.Subscription) {
	shutdown := e.Websocket.ShutdownC
	interval := cmp.Or(e.userDataRetry.keepalive, userDataKeepaliveInterval)
	e.Websocket.Wg.Go(func() {
		// A keepalive under way when the websocket shuts down is cancelled rather than holding the shutdown up
		keepaliveCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			select {
			case <-shutdown:
				cancel()
			case <-keepaliveCtx.Done():
			}
		}()
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-shutdown:
				return
			case <-keepaliveCtx.Done():
				return
			case <-t.C:
				if !e.keepaliveUserDataSubscription(keepaliveCtx, conn, s) {
					return
				}
			}
		}
	})
}

// keepaliveUserDataSubscription extends the listen key of a subscribed user data stream and reports whether the
// stream is still subscribed through s on a connection that is up, as an unsubscription or a replacement ends it even
// where s was marked subscribed after it. A failed keepalive means the key has expired, so the stream is renewed with a
// new one, unless the keepalive was cancelled with ctx, as at shutdown, or its connection is down, which ends the
// keepalives instead
func (e *Exchange) keepaliveUserDataSubscription(ctx context.Context, conn websocket.Connection, s *subscription.Subscription) bool {
	if !isSubscribedUserDataStream(s) || e.Websocket.GetSubscription(s) != s || !isConnected(conn) {
		return false
	}
	if err := e.keepaliveUserDataStream(ctx, s.Asset); err != nil {
		if ctx.Err() != nil || !isConnected(conn) {
			return false
		}
		e.renewUserDataStream(ctx, conn, s.Asset, err)
	}
	return true
}

// renewUserDataStream subscribes a connection to a new listen key after the old one expired; without it no further
// user data arrives. A failed renewal is reported, then tried again with the waits of a failed subscription while the
// connection is up and the asset's user data stream is subscribed, outlasting ctx, as a keepalive loop's context ends
// with the loop, which a replacement of its subscription ends while the stream stays subscribed. Renewals are tracked
// apart from subscription retries, as a subscription retry that finds the stream subscribed ends without renewing it
func (e *Exchange) renewUserDataStream(ctx context.Context, conn websocket.Connection, a asset.Item, reason error) {
	subscribed := func() bool {
		s := e.Websocket.GetSubscription(&subscription.Subscription{Channel: userDataStreamChannel, Asset: a})
		return s != nil && isSubscribedUserDataStream(s)
	}
	err := e.renewListenKey(ctx, conn, a, reason, subscribed)
	if err == nil {
		return
	}
	if errSend := e.Websocket.DataHandler.Send(ctx, err); errSend != nil {
		log.Errorf(log.WebsocketMgr, "%s %s: %s", e.Name, errSend, err)
	}
	e.retryUserData(context.WithoutCancel(ctx), conn, a, a, false, true, func(ctx context.Context) (bool, error) {
		if !subscribed() {
			return true, nil
		}
		err := e.renewListenKey(ctx, conn, a, reason, subscribed)
		return err == nil, err
	})
}

// renewListenKey subscribes a connection to the account's active listen key for an asset, unless wanted reports once
// the key arrives that the stream is no longer wanted, as subscribing then would undo an unsubscription made meanwhile.
// A stream still wanted once subscribed answers the awaiting expiries its key replaces, whatever the renewal's reason
func (e *Exchange) renewListenKey(ctx context.Context, conn websocket.Connection, a asset.Item, reason error, wanted func() bool) error {
	listenKey, req, err := e.requestListenKey(ctx, a)
	if err == nil && wanted() {
		err = e.sendDerivativesStreamCommand(ctx, conn, wsSubscribeMethod, []any{listenKey})
		if err == nil {
			e.relayListenKeyRenewed(ctx, conn, a, listenKey, req, wanted)
		}
	}
	if err != nil {
		return fmt.Errorf("%s user data stream renewal after %w failed: %w", a, reason, err)
	}
	return nil
}

// maxReturnedListenKeys is how many of the listen keys Binance last returned for an asset are kept to answer expiries.
// An asset has one active key at a time, so only the last few can still be ending, and an expiry of an older key awaits
// a subscription requested after it was recorded instead
const maxReturnedListenKeys = 8

// listenKeyExpiries holds an account's relayed user data stream expiries awaiting a ListenKeyRenewed and the listen
// keys Binance last returned for each asset, numbered in one sequence that places each listen key request among them,
// which together tell the expiries a subscription recovers from. Binance never returns a listen key that has ended: it
// returns the active key, which USDⓈ-M, COIN-M and options reuse, or a new one. A request made for another account
// drops the previous account's expiries and keys
type listenKeyExpiries struct {
	// relayMu is held from answering expiries until their notices are relayed, so that notices are relayed in the order
	// the expiries were recorded
	relayMu  sync.Mutex
	mu       sync.Mutex
	account  string
	numbered uint64
	// keys holds each asset's last returned listen keys, each numbered as first returned, oldest first
	keys map[asset.Item][]listenKeyEvent
	// awaiting holds each asset's awaiting expiries in the order they were recorded
	awaiting map[asset.Item][]listenKeyEvent
}

// listenKeyAccounts holds the credentials each listen key was requested with, as its stream's events are that account's
// whichever one is configured when they arrive. A key the account has replaced is kept, as events of its stream may
// still await handling
type listenKeyAccounts struct {
	mu   sync.Mutex
	keys map[string]accounts.Credentials
}

// record keeps the credentials a listen key was last requested with
func (l *listenKeyAccounts) record(listenKey string, creds *accounts.Credentials) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.keys == nil {
		l.keys = make(map[string]accounts.Credentials)
	}
	l.keys[listenKey] = *creds
}

// accountContext returns ctx carrying the credentials that the listen key naming a user data frame's stream was
// requested with, or ctx as it is when none are recorded
func (l *listenKeyAccounts) accountContext(ctx context.Context, frame []byte) context.Context {
	listenKey, err := jsonparser.GetString(frame, "stream")
	if err != nil {
		return ctx
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if creds, ok := l.keys[listenKey]; ok {
		return accounts.DeployCredentialsToContext(ctx, &creds)
	}
	return ctx
}

// listenKeyEvent is a listen key Binance returned, or an expiry of one awaiting a ListenKeyRenewed, with its number
type listenKeyEvent struct {
	listenKey string
	number    uint64
}

// listenKeyRequest is what a subscription's listen key request found before it was made: the account it was made for,
// by its API key, and the number of the last listen key returned or expiry recorded
type listenKeyRequest struct {
	account string
	number  uint64
}

// requesting returns what a listen key request for an account finds before it is made, first dropping the expiries
// and keys of any other account
func (l *listenKeyExpiries) requesting(account string) listenKeyRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	if account != l.account {
		l.account, l.keys, l.awaiting = account, nil, nil
	}
	return listenKeyRequest{account: account, number: l.numbered}
}

// returned records a listen key Binance returned for an asset to a request, unless the request was made for an account
// other than the current one, keeping the number of the key's first return
func (l *listenKeyExpiries) returned(a asset.Item, listenKey string, req listenKeyRequest) {
	l.mu.Lock()
	defer l.mu.Unlock()
	keys := l.keys[a]
	if req.account != l.account || slices.ContainsFunc(keys, func(k listenKeyEvent) bool { return k.listenKey == listenKey }) {
		return
	}
	if l.keys == nil {
		l.keys = make(map[asset.Item][]listenKeyEvent)
	}
	l.numbered++
	keys = append(keys, listenKeyEvent{listenKey: listenKey, number: l.numbered})
	l.keys[a] = keys[max(len(keys)-maxReturnedListenKeys, 0):]
}

// add records that an asset's relayed expiry of a listen key awaits a ListenKeyRenewed. An expiry naming no key awaits
// none, as no notice could name it
func (l *listenKeyExpiries) add(a asset.Item, listenKey string) {
	if listenKey == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.awaiting == nil {
		l.awaiting = make(map[asset.Item][]listenKeyEvent)
	}
	l.numbered++
	l.awaiting[a] = append(l.awaiting[a], listenKeyEvent{listenKey: listenKey, number: l.numbered})
}

// answer removes the awaiting expiries of an asset that a subscription of listenKey recovers from, given what its
// request found, and returns their listen keys in the order they were recorded. A subscription recovers from no expiry
// of its own key, and from any other expiry recorded before its request was made, or of a key Binance had returned by
// then, as Binance returned another key since. Expiries are answered in the order they were recorded, so the first that
// awaits keeps those after it awaiting too. A request made before the account changed finds none of these, as the
// change dropped all that was recorded before it
func (l *listenKeyExpiries) answer(a asset.Item, listenKey string, req listenKeyRequest) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	awaiting := l.awaiting[a]
	n := 0
	for _, expiry := range awaiting {
		if expiry.listenKey == listenKey {
			break
		}
		if expiry.number > req.number && !slices.ContainsFunc(l.keys[a], func(k listenKeyEvent) bool {
			return k.listenKey == expiry.listenKey && k.number <= req.number
		}) {
			break
		}
		n++
	}
	if n == 0 {
		return nil
	}
	answered := make([]string, n)
	for i := range answered {
		answered[i] = awaiting[i].listenKey
	}
	if n == len(awaiting) {
		delete(l.awaiting, a)
	} else {
		l.awaiting[a] = slices.Clone(awaiting[n:])
	}
	return answered
}

// relayListenKeyRenewed relays a ListenKeyRenewed for each awaiting expiry of an asset that a subscription of listenKey
// recovers from, given what its request found, while its connection is up and wanted reports its stream still wanted,
// which it checks once the relays before it have been sent, as it may wait for them. A notice DataHandler refuses is
// logged, as other events are
func (e *Exchange) relayListenKeyRenewed(ctx context.Context, conn websocket.Connection, a asset.Item, listenKey string, req listenKeyRequest, wanted func() bool) {
	l := &e.listenKeyExpiries
	l.relayMu.Lock()
	defer l.relayMu.Unlock()
	if !isConnected(conn) || !wanted() {
		return
	}
	for _, expired := range l.answer(a, listenKey, req) {
		if err := e.Websocket.DataHandler.Send(ctx, ListenKeyRenewed{Asset: a, ExpiredListenKey: expired}); err != nil {
			log.Errorf(log.WebsocketMgr, "%s %s: %s listen key renewed", e.Name, err, a)
		}
	}
}

// isSubscribedUserDataStream reports whether a user data stream subscription is subscribed or being subscribed again
func isSubscribedUserDataStream(s *subscription.Subscription) bool {
	state := s.State()
	return state == subscription.SubscribedState || state == subscription.ResubscribingState
}

// A failed user data stream subscription is tried again after userDataRetryDelay, then after twice the last wait each
// time, up to userDataRetryMaxDelay
const (
	userDataRetryDelay    = 5 * time.Second
	userDataRetryMaxDelay = 5 * time.Minute
)

// userDataRetries tracks the user data stream subscriptions being tried again, so that each has one retry at a time,
// and a retry on a replaced connection cannot end its successor's
type userDataRetries struct {
	mu sync.Mutex
	// running tracks subscription retries by what they try again: a stream connection's subscription, or the spot
	// account's asset
	running map[any]*userDataRetry
	// renewing tracks, by asset, the renewals of expired listen keys being tried again, as running tracks subscriptions
	renewing map[any]*userDataRetry
	// delay is the first wait before a retry, userDataRetryDelay when zero
	delay time.Duration
	// keepalive is the interval between the keepalives of a subscribed stream's listen key, userDataKeepaliveInterval
	// when zero
	keepalive time.Duration
}

// userDataRetry is a running retry: the connection it tries on, and whether it was asked again since its last attempt
// began, which it guards with its tracker's mutex
type userDataRetry struct {
	conn  websocket.Connection
	again bool
}

// tracker returns the map tracking retries of listen key renewals, or of subscriptions, making it on first use. It must
// be called with mu held
func (r *userDataRetries) tracker(renewal bool) map[any]*userDataRetry {
	if renewal {
		if r.renewing == nil {
			r.renewing = make(map[any]*userDataRetry)
		}
		return r.renewing
	}
	if r.running == nil {
		r.running = make(map[any]*userDataRetry)
	}
	return r.running
}

// retryUserDataSubscription subscribes a user data stream of asset a on conn in the background, at once or after the
// first retry delay, and again after a longer wait each time subscribe fails, until subscribe reports it is done, the
// connection goes down, or the websocket shuts down. key names what is tried again, such as the subscription, so that
// each has one retry at a time: asking again while it runs on the same connection has it make another attempt rather
// than end, as subscribe may have just reported it done. Nothing else asks again while the connection stays up, which
// can be until Binance's daily disconnection, leaving the account's balances and orders to polls alone. It must be
// called while the websocket's wait group counts a running routine, such as a connection's reader
func (e *Exchange) retryUserDataSubscription(ctx context.Context, conn websocket.Connection, key any, a asset.Item, immediately bool, subscribe func(context.Context) (done bool, err error)) {
	e.retryUserData(ctx, conn, key, a, immediately, false, subscribe)
}

// retryUserData runs retryUserDataSubscription's retries of subscribe, tracking those of a renewal of an expired listen
// key apart. A renewal asked for while one runs has it make another attempt too, as the attempt under way may have
// requested its key before the expiry that asked was recorded
func (e *Exchange) retryUserData(ctx context.Context, conn websocket.Connection, key any, a asset.Item, immediately, renewal bool, subscribe func(context.Context) (done bool, err error)) {
	// A connection already down has nothing to try again on, and tracking a retry for it would untrack its successor's
	if !isConnected(conn) {
		return
	}
	r := &e.userDataRetry
	r.mu.Lock()
	tracked := r.tracker(renewal)
	if running := tracked[key]; running != nil && running.conn == conn {
		running.again = true
		r.mu.Unlock()
		return
	}
	retry := &userDataRetry{conn: conn}
	tracked[key] = retry
	delay := cmp.Or(r.delay, userDataRetryDelay)
	r.mu.Unlock()
	// ends reports whether the retry ends after an attempt that reported it done, which it does unless asked again since
	// that attempt began, untracking it under the same lock that asking again takes
	ends := func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		if retry.again {
			return false
		}
		if tracked[key] == retry {
			delete(tracked, key)
		}
		return true
	}
	var wait time.Duration
	if !immediately {
		wait = delay
	}
	shutdown := e.Websocket.ShutdownC
	e.Websocket.Wg.Go(func() {
		defer func() {
			r.mu.Lock()
			if tracked[key] == retry {
				delete(tracked, key)
			}
			r.mu.Unlock()
		}()
		// An attempt under way when the websocket shuts down is cancelled rather than holding the shutdown up
		retryCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			select {
			case <-shutdown:
				cancel()
			case <-retryCtx.Done():
			}
		}()
		timer := time.NewTimer(wait)
		defer timer.Stop()
		for {
			select {
			case <-retryCtx.Done():
				return
			case <-timer.C:
			}
			if !isConnected(conn) {
				return
			}
			// The attempt about to begin covers asking again before it
			r.mu.Lock()
			retry.again = false
			r.mu.Unlock()
			done, err := subscribe(retryCtx)
			if err != nil {
				e.reportUserDataStreamError(retryCtx, a, err)
			}
			if done {
				if ends() {
					return
				}
				wait = delay
			} else {
				wait = nextUserDataRetryWait(wait, delay)
			}
			timer.Reset(wait)
		}
	})
}

// nextUserDataRetryWait returns the wait before the next attempt at a user data stream subscription after a failed one
// that followed a wait of wait: the first retry delay after an immediate attempt, and twice the last wait after that,
// up to userDataRetryMaxDelay
func nextUserDataRetryWait(wait, delay time.Duration) time.Duration {
	if wait == 0 {
		return delay
	}
	return min(wait*2, userDataRetryMaxDelay)
}

// fetchDerivativesOrderbook returns a USDⓈ-M, COIN-M or options REST order book as deep as the asset's snapshots, which
// keeps options books, shallow but costly when deep, at a weight of 2
func (e *Exchange) fetchDerivativesOrderbook(ctx context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error) {
	return e.fetchDerivativesOrderbookDepth(ctx, p, a, orderbookSnapshotLimit(a))
}

// fetchDerivativesOrderbookDepth returns a USDⓈ-M, COIN-M or options REST order book of up to limit levels a side
func (e *Exchange) fetchDerivativesOrderbookDepth(ctx context.Context, p currency.Pair, a asset.Item, limit uint64) (*orderbook.Book, error) {
	book := &orderbook.Book{
		Exchange:          e.Name,
		Pair:              p,
		Asset:             a,
		ValidateOrderbook: e.ValidateOrderbook,
	}
	var (
		bids, asks      orderbook.LevelsArrayPriceAmount
		lastUpdateID    uint64
		transactionTime types.Time
	)
	switch a {
	case asset.USDTMarginedFutures:
		resp, err := e.USDTMarginedFuturesOrderbook(ctx, p, limit)
		if err != nil {
			return nil, err
		}
		bids, asks, lastUpdateID, transactionTime = resp.Bids, resp.Asks, resp.LastUpdateID, resp.TransactionTime
	case asset.CoinMarginedFutures:
		resp, err := e.GetCoinMarginedFuturesOrderbook(ctx, p, limit)
		if err != nil {
			return nil, err
		}
		bids, asks, lastUpdateID, transactionTime = resp.Bids, resp.Asks, resp.LastUpdateID, resp.TransactionTime
	case asset.Options:
		resp, err := e.GetEOptionsOrderbook(ctx, p, limit)
		if err != nil {
			return nil, err
		}
		bids, asks, lastUpdateID, transactionTime = resp.Bids, resp.Asks, resp.LastUpdateID, resp.TransactionTime
	default:
		return nil, fmt.Errorf("%w: %s order book synchronisation", asset.ErrNotSupported, a)
	}
	if lastUpdateID > math.MaxInt64 {
		return nil, fmt.Errorf("%w: %d", errUpdateIDOutOfRange, lastUpdateID)
	}
	book.Bids = bids.Levels()
	book.Asks = asks.Levels()
	book.LastUpdateID = int64(lastUpdateID)
	book.LastUpdated = transactionTime.Time()
	return book, nil
}

// checkDerivativesPendingUpdate applies the USDⓈ-M, COIN-M and options local order book procedure to buffered diff
// events. Binance chains events by pu, the final update ID of the previous event, so firstUpdateID carries pu+1.
// Events ending before the snapshot are dropped; the first applied event must not start after it. The documented
// U <= lastUpdateId test becomes pu < lastUpdateId+1, as pu < U, which also accepts a snapshot taken between two
// events: such a snapshot equals the book at pu
func checkDerivativesPendingUpdate(lastUpdateID, firstUpdateID int64, update *orderbook.Update) (skip bool, err error) {
	if update.UpdateID < lastUpdateID {
		return true, nil
	}
	if firstUpdateID > lastUpdateID+1 {
		return false, fmt.Errorf("%w: snapshot update ID %d precedes previous final update ID %d of %s %s", orderbookmanager.ErrOrderbookSnapshotOutdated, lastUpdateID, firstUpdateID-1, update.Asset, update.Pair)
	}
	return false, nil
}

// processDerivativesDepthUpdate passes a USDⓈ-M, COIN-M or options diff depth event to the order book
// synchronisation. Binance chains these events by pu instead of U, so pu+1 stands in for the first update ID the
// synchronisation checks against the book's last one
func (e *Exchange) processDerivativesDepthUpdate(ctx context.Context, previousFinalUpdateID int64, update *orderbook.Update) error {
	return e.processOrderbookUpdate(ctx, previousFinalUpdateID+1, update)
}

// isPartialDepthStream reports whether a depth stream pushes top-of-book snapshots, <symbol>@depth<levels>, rather
// than diffs, <symbol>@depth
func isPartialDepthStream(stream string) bool {
	_, name, _ := strings.Cut(stream, "@")
	levels, ok := strings.CutPrefix(name, "depth")
	return ok && levels != "" && levels[0] >= '0' && levels[0] <= '9'
}

// matchDerivativesPair resolves a stream symbol to an available pair and reports whether it is enabled. Pairs store
// the symbol without its first delimiter: perpetual USDⓈ-M symbols have none, while delivery contracts, COIN-M
// symbols (BTCUSD_PERP is BTCUSD/PERP) and options symbols split at it
func (e *Exchange) matchDerivativesPair(symbol string, a asset.Item) (pair currency.Pair, enabled bool, err error) {
	pair, err = e.MatchSymbolWithAvailablePairs(symbol, a, true)
	if err != nil {
		return currency.EMPTYPAIR, false, err
	}
	enabled, err = e.CurrencyPairs.IsPairEnabled(pair, a)
	return pair, enabled, err
}

// futuresSymbolTypeAsset returns the product of a payload from its symbol type, or the connection's asset when the
// payload has none. The all-market streams and both hosts carry merged USDⓈ-M and COIN-M content
func futuresSymbolTypeAsset(symbolType uint64, connAsset asset.Item) (asset.Item, error) {
	switch symbolType {
	case 0:
		return connAsset, nil
	case 1:
		return asset.USDTMarginedFutures, nil
	case 2:
		return asset.CoinMarginedFutures, nil
	default:
		return asset.Empty, fmt.Errorf("%w: %d", errUnknownSymbolType, symbolType)
	}
}

// ownProductEntries keeps the entries of a merged all-market array that belong to the connection's product. Both
// hosts deliver the same merged content, so each connection keeps its own product to avoid processing entries twice
func ownProductEntries[T any](entries []T, symbolType func(*T) uint64, connAsset asset.Item) []T {
	kept := entries[:0]
	for i := range entries {
		if a, err := futuresSymbolTypeAsset(symbolType(&entries[i]), connAsset); err == nil && a == connAsset {
			kept = append(kept, entries[i])
		}
	}
	return kept
}

// decodeStreamFrame splits a combined stream frame into its stream name, payload and event type. An array payload
// takes the event type of its first element, so an empty array has none
func decodeStreamFrame(respRaw []byte) (stream string, data []byte, event string, err error) {
	stream, err = jsonparser.GetString(respRaw, "stream")
	if err != nil {
		return "", nil, "", fmt.Errorf("%w: frame without a stream: %w", errUnhandledStreamEvent, err)
	}
	data, dataType, _, err := jsonparser.Get(respRaw, "data")
	if err != nil {
		return "", nil, "", fmt.Errorf("%w: %q frame without data: %w", errUnhandledStreamEvent, stream, err)
	}
	eventData := data
	if dataType == jsonparser.Array {
		// jsonparser reports an unreadable first element as missing, so emptiness is checked first to tell an empty
		// array from a malformed one
		if len(bytes.TrimSpace(data[1:len(data)-1])) == 0 {
			return stream, data, "", nil
		}
		if eventData, _, _, err = jsonparser.Get(data, "[0]"); err != nil {
			return "", nil, "", fmt.Errorf("%w: %q frame with an invalid array: %w", errUnhandledStreamEvent, stream, err)
		}
	}
	event, err = jsonparser.GetString(eventData, "e")
	if err != nil {
		return "", nil, "", fmt.Errorf("%w: %q frame without an event type: %w", errUnhandledStreamEvent, stream, err)
	}
	return stream, data, event, nil
}

// wsHandleUSDTMarginedFuturesData routes USDⓈ-M /public and /market stream frames
func (e *Exchange) wsHandleUSDTMarginedFuturesData(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	return e.handleFuturesStream(ctx, conn, respRaw, asset.USDTMarginedFutures)
}

// handleFuturesStream routes a USDⓈ-M or COIN-M market data frame. Request replies carry an id; stream frames are
// routed on their event type
func (e *Exchange) handleFuturesStream(ctx context.Context, conn websocket.Connection, respRaw []byte, a asset.Item) error {
	if id, err := jsonparser.GetInt(respRaw, "id"); err == nil {
		return conn.RequireMatchWithData(id, respRaw)
	}
	stream, data, event, err := decodeStreamFrame(respRaw)
	if err != nil || event == "" {
		return err
	}
	if stream == "tradingSession" {
		return sendDecoded[FuturesTradingSession](ctx, e, data)
	}
	switch event {
	case "bookTicker":
		return e.processFuturesBookTicker(ctx, stream, data, a)
	case "depthUpdate":
		return e.processFuturesDepth(ctx, stream, data, a)
	case "aggTrade":
		return e.processFuturesAggregateTrade(data, a)
	case "forceOrder":
		return e.processFuturesLiquidation(ctx, stream, data, a)
	case "24hrMiniTicker":
		return e.processFuturesMiniTickers(ctx, data, a)
	case "24hrTicker":
		return e.processFuturesTickers(ctx, data, a)
	case "compositeIndex":
		return sendDecoded[FuturesCompositeIndex](ctx, e, data)
	case "continuous_kline":
		return sendDecoded[FuturesContinuousKline](ctx, e, data)
	case "contractInfo":
		return e.processFuturesContractInfo(ctx, data, a)
	case "kline":
		return e.processFuturesKline(ctx, data, a)
	case "markPriceUpdate":
		return e.processFuturesMarkPrices(ctx, data, a)
	case "assetIndexUpdate":
		return e.processFuturesAssetIndices(ctx, data)
	case "IndexUpdate", "indexPriceUpdate": // IndexUpdate is live; the docs still name indexPriceUpdate
		return sendDecoded[CoinMarginedFuturesIndexPrice](ctx, e, data)
	case "indexPrice_kline", "markPrice_kline":
		return sendDecoded[CoinMarginedFuturesPriceKline](ctx, e, data)
	default:
		return fmt.Errorf("%w %q on stream %q", errUnhandledStreamEvent, event, stream)
	}
}

// sendDecoded relays a payload decoded into its own type; it suits streams GCT has no common type for
func sendDecoded[T any](ctx context.Context, e *Exchange, data []byte) error {
	var resp *T
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, resp)
}

// sendDecodedArray relays an array payload decoded into a slice of its element type
func sendDecodedArray[T any](ctx context.Context, e *Exchange, data []byte) error {
	var resp []T
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	if len(resp) == 0 {
		return nil
	}
	return e.Websocket.DataHandler.Send(ctx, resp)
}

// processFuturesBookTicker relays best bid and ask updates. They never touch the order book, which the depth streams
// own. !bookTicker carries both products, so each connection relays its own
func (e *Exchange) processFuturesBookTicker(ctx context.Context, stream string, data []byte, a asset.Item) error {
	var resp *FuturesBookTicker
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	if stream == "!bookTicker" {
		if ta, err := futuresSymbolTypeAsset(resp.SymbolType, a); err != nil || ta != a {
			return err
		}
	}
	return e.Websocket.DataHandler.Send(ctx, resp)
}

// processFuturesDepth applies a depth event: diffs through the REST synchronised order book, partial depth as a
// snapshot of the top levels. RPI depth includes RPI orders, which the order book excludes, so it is relayed as is
func (e *Exchange) processFuturesDepth(ctx context.Context, stream string, data []byte, a asset.Item) error {
	var resp *FuturesDepthUpdate
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	if strings.Contains(stream, "@rpiDepth") {
		return e.Websocket.DataHandler.Send(ctx, resp)
	}
	da, err := futuresSymbolTypeAsset(resp.SymbolType, a)
	if err != nil {
		return err
	}
	pair, enabled, err := e.matchDerivativesPair(resp.Symbol, da)
	if err != nil || !enabled {
		return err
	}
	if isPartialDepthStream(stream) {
		return e.Websocket.Orderbook.LoadSnapshot(ctx, &orderbook.Book{
			Bids:              resp.Bids.Levels(),
			Asks:              resp.Asks.Levels(),
			Exchange:          e.Name,
			Pair:              pair,
			Asset:             da,
			LastUpdated:       resp.TransactionTime.Time(),
			LastPushed:        resp.EventTime.Time(),
			LastUpdateID:      resp.FinalUpdateID,
			ValidateOrderbook: e.ValidateOrderbook,
		})
	}
	return e.processDerivativesDepthUpdate(ctx, resp.PreviousFinalUpdateID, &orderbook.Update{
		UpdateID:   resp.FinalUpdateID,
		UpdateTime: resp.TransactionTime.Time(),
		LastPushed: resp.EventTime.Time(),
		Asset:      da,
		Bids:       resp.Bids.Levels(),
		Asks:       resp.Asks.Levels(),
		Pair:       pair,
		AllowEmpty: true,
	})
}

// processFuturesAggregateTrade relays an aggregate trade of an enabled pair
func (e *Exchange) processFuturesAggregateTrade(data []byte, a asset.Item) error {
	saveTradeData := e.IsSaveTradeDataEnabled()
	if !saveTradeData && !e.IsTradeFeedEnabled() {
		return nil
	}
	var resp FuturesAggregateTrade
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	ta, err := futuresSymbolTypeAsset(resp.SymbolType, a)
	if err != nil {
		return err
	}
	pair, enabled, err := e.matchDerivativesPair(resp.Symbol, ta)
	if err != nil || !enabled {
		return err
	}
	side := order.Buy
	if resp.IsBuyerMaker {
		side = order.Sell
	}
	return e.Websocket.Trade.Update(saveTradeData, trade.Data{
		TID:          strconv.FormatUint(resp.AggregateTradeID, 10),
		Exchange:     e.Name,
		CurrencyPair: pair,
		AssetType:    ta,
		Side:         side,
		Price:        resp.Price.Float64(),
		Amount:       resp.Quantity.Float64(), // COIN-M counts contracts, as its candle volumes and last trade sizes do
		Timestamp:    resp.TradeTime.Time(),
	})
}

// processFuturesLiquidation relays a market liquidation. These are other traders' orders, so they are not order
// details for the order manager. !forceOrder@arr carries both products, so each connection relays its own
func (e *Exchange) processFuturesLiquidation(ctx context.Context, stream string, data []byte, a asset.Item) error {
	var resp *FuturesLiquidationOrder
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	if strings.HasPrefix(stream, "!") {
		if la, err := futuresSymbolTypeAsset(resp.Order.SymbolType, a); err != nil || la != a {
			return err
		}
	}
	return e.Websocket.DataHandler.Send(ctx, resp)
}

// processFuturesContractInfo relays a contract update of the connection's product; both hosts carry both products
func (e *Exchange) processFuturesContractInfo(ctx context.Context, data []byte, a asset.Item) error {
	var resp *FuturesContractInfo
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	if ca, err := futuresSymbolTypeAsset(resp.SymbolType, a); err != nil || ca != a {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, resp)
}

// processFuturesMarkPrices relays mark price updates; arrays are filtered to the connection's product
func (e *Exchange) processFuturesMarkPrices(ctx context.Context, data []byte, a asset.Item) error {
	if data[0] != '[' {
		return sendDecoded[FuturesMarkPrice](ctx, e, data)
	}
	var resp []FuturesMarkPrice
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	resp = ownProductEntries(resp, func(m *FuturesMarkPrice) uint64 { return m.SymbolType }, a)
	if len(resp) == 0 {
		return nil
	}
	return e.Websocket.DataHandler.Send(ctx, resp)
}

// processFuturesAssetIndices relays asset index updates, an object for <assetSymbol>@assetIndex and an array for
// !assetIndex@arr
func (e *Exchange) processFuturesAssetIndices(ctx context.Context, data []byte) error {
	if data[0] == '[' {
		return sendDecodedArray[FuturesAssetIndex](ctx, e, data)
	}
	return sendDecoded[FuturesAssetIndex](ctx, e, data)
}

// processFuturesTickers processes 24 hour tickers of enabled pairs into the ticker store and relays them. The array
// form is the merged all-market stream, filtered to the connection's product
func (e *Exchange) processFuturesTickers(ctx context.Context, data []byte, a asset.Item) error {
	if data[0] != '[' {
		var resp FuturesTicker
		if err := json.Unmarshal(data, &resp); err != nil {
			return err
		}
		ta, err := futuresSymbolTypeAsset(resp.SymbolType, a)
		if err != nil {
			return err
		}
		pair, enabled, err := e.matchDerivativesPair(resp.Symbol, ta)
		if err != nil || !enabled {
			return err
		}
		p := e.futuresTickerPrice(&resp, pair, ta)
		return e.processAndSendTicker(ctx, &p)
	}
	var resp []FuturesTicker
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	resp = ownProductEntries(resp, func(t *FuturesTicker) uint64 { return t.SymbolType }, a)
	prices := make([]ticker.Price, 0, len(resp))
	for i := range resp {
		if pair, enabled, err := e.matchDerivativesPair(resp[i].Symbol, a); err == nil && enabled {
			prices = append(prices, e.futuresTickerPrice(&resp[i], pair, a))
		}
	}
	return e.processAndSendTickers(ctx, prices)
}

// futuresTickerPrice converts a 24 hour ticker. COIN-M counts v in contracts and sends the base asset volume as q, so
// it has no quote volume
func (e *Exchange) futuresTickerPrice(t *FuturesTicker, pair currency.Pair, a asset.Item) ticker.Price {
	p := ticker.Price{
		Last:                       t.LastPrice.Float64(),
		LastSize:                   t.LastQuantity.Float64(),
		VolumeWeightedAveragePrice: t.WeightedAveragePrice.Float64(),
		High:                       t.HighPrice.Float64(),
		Low:                        t.LowPrice.Float64(),
		Open:                       t.OpenPrice.Float64(),
		PercentChange24Hour:        t.PriceChangePercent.Float64(),
		Pair:                       pair,
		ExchangeName:               e.Name,
		AssetType:                  a,
		LastUpdated:                t.EventTime.Time(),
	}
	if a == asset.CoinMarginedFutures {
		p.BaseVolume = t.TotalTradedQuoteAssetVolume.Float64()
		return p
	}
	p.BaseVolume = t.TotalTradedBaseAssetVolume.Float64()
	p.QuoteVolume = t.TotalTradedQuoteAssetVolume.Float64()
	return p
}

// processFuturesMiniTickers processes mini tickers of enabled pairs into the ticker store and relays them. The array
// form is the merged all-market stream, filtered to the connection's product
func (e *Exchange) processFuturesMiniTickers(ctx context.Context, data []byte, a asset.Item) error {
	if data[0] != '[' {
		var resp FuturesMiniTicker
		if err := json.Unmarshal(data, &resp); err != nil {
			return err
		}
		ta, err := futuresSymbolTypeAsset(resp.SymbolType, a)
		if err != nil {
			return err
		}
		pair, enabled, err := e.matchDerivativesPair(resp.Symbol, ta)
		if err != nil || !enabled {
			return err
		}
		p := e.futuresMiniTickerPrice(&resp, pair, ta)
		return e.processAndSendTicker(ctx, &p)
	}
	var resp []FuturesMiniTicker
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	resp = ownProductEntries(resp, func(t *FuturesMiniTicker) uint64 { return t.SymbolType }, a)
	prices := make([]ticker.Price, 0, len(resp))
	for i := range resp {
		if pair, enabled, err := e.matchDerivativesPair(resp[i].Symbol, a); err == nil && enabled {
			prices = append(prices, e.futuresMiniTickerPrice(&resp[i], pair, a))
		}
	}
	return e.processAndSendTickers(ctx, prices)
}

// futuresMiniTickerPrice converts a mini ticker, whose close is the last price. COIN-M counts v in contracts and sends
// the base asset volume as q, so it has no quote volume
func (e *Exchange) futuresMiniTickerPrice(t *FuturesMiniTicker, pair currency.Pair, a asset.Item) ticker.Price {
	p := ticker.Price{
		Last:         t.ClosePrice.Float64(),
		High:         t.HighPrice.Float64(),
		Low:          t.LowPrice.Float64(),
		Open:         t.OpenPrice.Float64(),
		Pair:         pair,
		ExchangeName: e.Name,
		AssetType:    a,
		LastUpdated:  t.EventTime.Time(),
	}
	if a == asset.CoinMarginedFutures {
		p.BaseVolume = t.TotalTradedQuoteAssetVolume.Float64()
		return p
	}
	p.BaseVolume = t.TotalTradedBaseAssetVolume.Float64()
	p.QuoteVolume = t.TotalTradedQuoteAssetVolume.Float64()
	return p
}

// processFuturesKline relays a candle of an enabled pair
func (e *Exchange) processFuturesKline(ctx context.Context, data []byte, a asset.Item) error {
	var resp FuturesKline
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	pair, enabled, err := e.matchDerivativesPair(resp.Symbol, a)
	if err != nil || !enabled {
		return err
	}
	interval, err := formatToInterval(resp.Kline.Interval)
	if err != nil {
		return err
	}
	var validationIssues string
	if !resp.Kline.IsClosed {
		validationIssues = kline.PartialCandle
	}
	return e.Websocket.DataHandler.Send(ctx, kline.Item{
		Exchange: e.Name,
		Pair:     pair,
		Asset:    a,
		Interval: interval,
		Candles: []kline.Candle{{
			Time:             resp.Kline.StartTime.Time(),
			Open:             resp.Kline.OpenPrice.Float64(),
			High:             resp.Kline.HighPrice.Float64(),
			Low:              resp.Kline.LowPrice.Float64(),
			Close:            resp.Kline.ClosePrice.Float64(),
			Volume:           resp.Kline.Volume.Float64(),
			ValidationIssues: validationIssues,
		}},
	})
}

// wsHandleUSDTMarginedFuturesUserData routes USDⓈ-M user data stream frames
func (e *Exchange) wsHandleUSDTMarginedFuturesUserData(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	return e.handleFuturesUserData(ctx, conn, respRaw, asset.USDTMarginedFutures)
}

// handleFuturesUserData routes a USDⓈ-M or COIN-M user data frame. Its stream name is the listen key, so frames are
// routed on their event type and errors never quote the frame
func (e *Exchange) handleFuturesUserData(ctx context.Context, conn websocket.Connection, respRaw []byte, a asset.Item) error {
	ctx = e.configuredAccountContext(ctx)
	if id, err := jsonparser.GetInt(respRaw, "id"); err == nil {
		return conn.RequireMatchWithData(id, respRaw)
	}
	data, _, _, err := jsonparser.Get(respRaw, "data")
	if err != nil {
		return fmt.Errorf("%w: %s user data frame without data: %w", errUnhandledStreamEvent, a, err)
	}
	event, err := jsonparser.GetString(data, "e")
	if err != nil {
		return fmt.Errorf("%w: %s user data frame without an event type: %w", errUnhandledStreamEvent, a, err)
	}
	switch event {
	case "MARGIN_CALL":
		return sendDecoded[FuturesMarginCall](ctx, e, data)
	case "ACCOUNT_UPDATE":
		return e.processFuturesAccountUpdate(e.listenKeyAccounts.accountContext(ctx, respRaw), data, a)
	case "ORDER_TRADE_UPDATE":
		return e.processFuturesOrderTradeUpdate(e.listenKeyAccounts.accountContext(ctx, respRaw), data, a)
	case "ACCOUNT_CONFIG_UPDATE":
		return sendDecoded[FuturesAccountConfigUpdate](ctx, e, data)
	case "TRADE_LITE":
		return sendDecoded[FuturesTradeLite](ctx, e, data)
	case "CONDITIONAL_ORDER_TRIGGER_REJECT":
		return sendDecoded[FuturesConditionalOrderTriggerReject](ctx, e, data)
	case "STRATEGY_UPDATE":
		return sendDecoded[FuturesStrategyUpdate](ctx, e, data)
	case "GRID_UPDATE":
		return sendDecoded[FuturesGridUpdate](ctx, e, data)
	case "ALGO_UPDATE":
		return e.processFuturesAlgoUpdate(ctx, data, a)
	case "listenKeyExpired":
		return e.processListenKeyExpired(ctx, conn, respRaw, a)
	default:
		return fmt.Errorf("%w %q on the %s user data stream", errUnhandledStreamEvent, event, a)
	}
}

// processListenKeyExpired relays the expiry in a user data frame and renews the stream in the background, as the reply
// to the new subscription arrives through this same handler. The frame's stream name is the listen key, which
// eventStreamTerminated does not name. A relayed expiry awaits a ListenKeyRenewed from before the renewal starts, so
// that the renewal cannot finish first
func (e *Exchange) processListenKeyExpired(ctx context.Context, conn websocket.Connection, frame []byte, a asset.Item) error {
	data, _, _, err := jsonparser.Get(frame, "data")
	if err != nil {
		return fmt.Errorf("%w: %s user data frame without data: %w", errUnhandledStreamEvent, a, err)
	}
	var resp *ListenKeyExpired
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	resp.Asset = a
	if resp.ListenKey == "" {
		resp.ListenKey, _ = jsonparser.GetString(frame, "stream")
	}
	// Read before relaying, as a consumer may change the event it receives
	listenKey := resp.ListenKey
	err = e.Websocket.DataHandler.Send(ctx, resp)
	if err == nil {
		e.listenKeyExpiries.add(a, listenKey)
	}
	e.Websocket.Wg.Go(func() {
		e.renewUserDataStream(ctx, conn, a, errListenKeyExpired)
	})
	return err
}

// changesOpenOrderMargin reports whether an order update's execution type changes the margin open orders hold without a
// fill, for which Binance documents no balance event
func changesOpenOrderMargin(executionType string) bool {
	switch executionType {
	case "NEW", "CANCELED", "EXPIRED", "AMENDMENT":
		return true
	default:
		return false
	}
}

// userDataPair returns the pair of an order's or a position's symbol. A symbol that is not an available pair's, as when
// it was listed since those were last updated, is split without exchange information: a COIN-M, options or USDⓈ-M
// delivery symbol at its delimiter, and any other before the longest quote currency of an available pair that ends it,
// which a quote currency new to Binance can mislead. One that no such currency ends has no pair
func (e *Exchange) userDataPair(symbol string, a asset.Item) (currency.Pair, error) {
	pair, err := e.MatchSymbolWithAvailablePairs(symbol, a, a != asset.Spot && a != asset.Margin)
	if err == nil {
		return pair, nil
	}
	format, formatErr := e.GetPairFormat(a, false)
	if formatErr != nil {
		return currency.EMPTYPAIR, formatErr
	}
	var base, quote string
	switch {
	case a == asset.Options:
		base, quote, _ = strings.Cut(symbol, currency.DashDelimiter)
	case a == asset.CoinMarginedFutures, a == asset.USDTMarginedFutures && strings.Contains(symbol, currency.UnderscoreDelimiter):
		base, quote, _ = strings.Cut(symbol, currency.UnderscoreDelimiter)
	case !strings.Contains(symbol, currency.UnderscoreDelimiter):
		available, availableErr := e.CurrencyPairs.GetPairs(a, false)
		if availableErr != nil {
			return currency.EMPTYPAIR, availableErr
		}
		for i := range available {
			q := available[i].Quote.Upper().String()
			if b, ok := strings.CutSuffix(symbol, q); ok && len(q) > len(quote) {
				base, quote = b, q
			}
		}
	}
	if base == "" || quote == "" {
		return currency.EMPTYPAIR, err
	}
	return currency.NewPair(currency.NewCode(base), currency.NewCode(quote)).Format(format), nil
}

// processFuturesAccountUpdate stores changed balances and relays them with the changed positions. The event carries
// wallet balances only, so the margin held from the last REST snapshot is kept and the free balance follows the
// wallet until a REST refresh reports the margin the change took or released. A position whose symbol has no pair is
// left out, so it cannot hold back the others
func (e *Exchange) processFuturesAccountUpdate(ctx context.Context, data []byte, a asset.Item) error {
	var resp FuturesAccountUpdate
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	if len(resp.UpdateData.Balances) > 0 {
		codes := make([]currency.Code, len(resp.UpdateData.Balances))
		for i := range resp.UpdateData.Balances {
			codes[i] = resp.UpdateData.Balances[i].Asset
		}
		subAccount := accounts.NewSubAccount(a, "")
		var relayErr error
		if err := e.storeBalanceEvent(ctx, a, resp.TransactionTime.Time(), codes, func(ctx context.Context, creds *accounts.Credentials, accepted map[*currency.Item]bool) error {
			for _, b := range resp.UpdateData.Balances {
				if !accepted[b.Asset.Item] {
					continue
				}
				// A currency without a stored balance has an empty one
				balance, _ := e.Accounts.GetBalance("", creds, a, b.Asset)
				// Unrealised profit can lift the free balance above the wallet balance, which the hold cannot show, so an
				// unchanged wallet balance keeps the free balance REST reported
				if total := b.WalletBalance.Float64(); total != balance.Total {
					balance.Total = total
					balance.Free = max(total-balance.Hold, 0)
				}
				subAccount.Balances.Set(b.Asset, balance)
			}
			if err := e.saveEventBalances(ctx, subAccount); err != nil {
				return err
			}
			if len(subAccount.Balances) > 0 {
				// Relayed under the balance store lock, which a refresh relays under too, so neither overtakes the other
				relayErr = e.Websocket.DataHandler.Send(ctx, accounts.SubAccounts{subAccount})
			}
			return nil
		}); err != nil {
			return err
		}
		if relayErr != nil {
			return relayErr
		}
	}
	positions := make([]futures.Position, 0, len(resp.UpdateData.Positions))
	for i := range resp.UpdateData.Positions {
		p := &resp.UpdateData.Positions[i]
		pair, err := e.userDataPair(p.Symbol, a)
		if err != nil {
			log.Warnf(log.WebsocketMgr, "%s %s account update: skipping a position: %v", e.Name, a, err)
			continue
		}
		position := futuresPosition(e.Name, a, pair, string(p.PositionSide), p.PositionAmount.Decimal(), resp.TransactionTime.Time())
		position.OpeningPrice = p.EntryPrice.Decimal()
		position.PositionMargin = p.IsolatedWallet.Decimal()
		position.RealisedPNL = p.AccumulatedRealised.Decimal()
		position.UnrealisedPNL = p.UnrealisedPNL.Decimal()
		positions = append(positions, position)
	}
	if len(positions) == 0 {
		return nil
	}
	return e.Websocket.DataHandler.Send(ctx, positions)
}

// saveEventBalances stores the balances of a user data stream event with one save, so that no read of the account falls
// between the two sides of a trade. A balance that names no asset is left out and its error returned, rather than holding
// back the others: the event is recorded for the currencies it names by then, so an older poll leaves their stored
// balances as they are. The caller holds the balance store lock
func (e *Exchange) saveEventBalances(ctx context.Context, subAccount *accounts.SubAccount) error {
	var errs error
	arrived := time.Now()
	for c, balance := range subAccount.Balances {
		if c.IsEmpty() {
			errs = common.AppendError(errs, currency.ErrCurrencyCodeEmpty)
			delete(subAccount.Balances, c)
			continue
		}
		balance.UpdatedAt = arrived
		subAccount.Balances[c] = balance
	}
	if len(subAccount.Balances) == 0 {
		return errs
	}
	// Save hands subscribers the balances it is given, so they are given a copy of those the event relays
	saved := &accounts.SubAccount{AssetType: subAccount.AssetType, Balances: maps.Clone(subAccount.Balances)}
	return common.AppendError(errs, e.Accounts.Save(ctx, accounts.SubAccounts{saved}, false))
}

// balanceRefreshInterval is the least time between the REST balance refreshes of an asset that its user data stream
// balance events start, so a burst of events costs one refresh at the end of each interval
const balanceRefreshInterval = time.Second

// balanceRefreshAttempts bounds the refreshes an asset makes for its latest balance event, and the requests a poll
// makes, while REST lags the user data stream, reporting a currency as last updated before that event or with another
// wallet balance, or contradicts a snapshot stored since it was asked
const balanceRefreshAttempts = 5

// balanceRefresher runs the REST balance refreshes the USDⓈ-M, COIN-M and options user data stream balance events and
// order events start, one at a time for each account's asset. Balance events carry no available balance, and fills and
// open orders change the margin held, which only a REST snapshot reports
type balanceRefresher struct {
	mu sync.Mutex
	// states holds the refreshes and update times of each account's balances of an asset, as a user data stream or a
	// poll can be of an account other than the configured one, whose balances are ordered by their own updates alone
	states map[assetAccount]*balanceState
	// recordedUpdates counts the stream balance events and REST snapshots recorded. A REST request tells one recorded
	// since it was made by the count rather than the time, as the clock advances in steps on Windows and can read the same
	// for both
	recordedUpdates uint64
	// interval is the time between refreshes of an asset, balanceRefreshInterval when zero
	interval time.Duration
	// storeMu keeps a balance event from being stored while a REST snapshot is accepted, by a refresh or a poll, so a
	// snapshot is judged against every event stored before it and no event is stored between its checks and its store
	storeMu sync.Mutex
}

// balanceState holds the refreshes of an account's balances of an asset and the times they are ordered by
type balanceState struct {
	running bool
	// pending marks balances that changed again while their refresh ran, so they are refreshed once more
	pending bool
	// confirming marks balances whose next refresh to succeed without lagging the stream follows an order event, which
	// REST snapshots carry no time to show they include, so that refresh is made once more an interval later
	confirming bool
	// eventTimes holds, by currency, the latest transaction time of the stream events that reported the currency's
	// balance, which a REST snapshot must not predate, and eventNumbers the value that recordedUpdates reached with the
	// last of them recorded
	eventTimes   map[*currency.Item]time.Time
	eventNumbers map[*currency.Item]uint64
	// snapshotTime is the account update time of the latest REST snapshot recorded whole, where Binance gives one for the
	// whole account, which an older REST reply must not replace, and which a spot stream event, carrying an account update
	// time of its own, must not predate
	snapshotTime time.Time
	// currencySnapshotTimes holds, by currency, the latest update time of the REST snapshots recorded for the currency,
	// which an older REST reply must not replace
	currencySnapshotTimes map[*currency.Item]time.Time
	// currencySnapshotNumbers holds, by currency, the value that recordedUpdates reached with the latest REST snapshot
	// recorded for the currency, and snapshotNumber the value it reached with the latest one recorded whole. A currency
	// that the store holds goes by its own number alone, and any other by the later of the two
	snapshotNumber          uint64
	currencySnapshotNumbers map[*currency.Item]uint64
}

// stateOf returns the state of an account's balances of an asset, adding it on first use. The caller holds r.mu while
// it looks the state up and uses it
func (r *balanceRefresher) stateOf(creds *accounts.Credentials, a asset.Item) *balanceState {
	account := assetAccount{creds: *creds, asset: a}
	state, ok := r.states[account]
	if !ok {
		state = &balanceState{
			eventTimes:              make(map[*currency.Item]time.Time),
			eventNumbers:            make(map[*currency.Item]uint64),
			currencySnapshotTimes:   make(map[*currency.Item]time.Time),
			currencySnapshotNumbers: make(map[*currency.Item]uint64),
		}
		if r.states == nil {
			r.states = make(map[assetAccount]*balanceState)
		}
		r.states[account] = state
	}
	return state
}

// withBalanceStore runs f holding the balance store lock, which events hold to store their balances and refreshes and
// polls hold to accept a REST snapshot; REST requests are made outside it
func (e *Exchange) withBalanceStore(f func() error) error {
	e.balanceRefresh.storeMu.Lock()
	defer e.balanceRefresh.storeMu.Unlock()
	return f()
}

// storeBalanceEvent records a user data stream balance event and stores its balances with store, under the balance
// store lock, then refreshes the available balances the event does not carry. The refresh starts once the balances are
// stored, so its request follows the stores and its snapshot is not taken as older than them. Each currency is accepted
// separately, and only against its account's earlier events: their times share the matching engine's clock, which REST
// update times are not documented to keep, and an event older than a REST snapshot is followed on its connection by the
// event of the later change the snapshot saw. Binance documents the USDⓈ-M and COIN-M user data streams as ordered by
// transaction time on each connection, and the options stream is taken to be ordered the same way. store is given the
// event's account and a context carrying its credentials, so that the balances it reads and saves are that account's
func (e *Exchange) storeBalanceEvent(ctx context.Context, a asset.Item, transactionTime time.Time, codes []currency.Code, store func(ctx context.Context, creds *accounts.Credentials, accepted map[*currency.Item]bool) error) error {
	ctx, creds, err := e.pinCredentials(ctx)
	if err != nil {
		return err
	}
	accepted := make(map[*currency.Item]bool, len(codes))
	acceptedCodes := make([]currency.Code, 0, len(codes))
	if err := e.withBalanceStore(func() error {
		eventTimes := e.balanceEventTimes(creds, a)
		for _, c := range codes {
			if !transactionTime.Before(eventTimes[c.Item]) {
				accepted[c.Item] = true
				acceptedCodes = append(acceptedCodes, c)
			}
		}
		if len(accepted) == 0 {
			return nil
		}
		e.recordBalanceEvent(creds, a, transactionTime, acceptedCodes...)
		return store(ctx, creds, accepted)
	}); err != nil {
		return err
	}
	if len(accepted) > 0 {
		e.refreshBalances(ctx, a, false)
	}
	return nil
}

// recordBalanceEvent records when a user data stream balance event changed an account's balances of an asset, which a
// REST snapshot of them must not predate, and numbers it as the latest event of each of its currencies
func (e *Exchange) recordBalanceEvent(creds *accounts.Credentials, a asset.Item, transactionTime time.Time, codes ...currency.Code) {
	r := &e.balanceRefresh
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.stateOf(creds, a)
	r.recordedUpdates++
	for _, c := range codes {
		if transactionTime.After(state.eventTimes[c.Item]) {
			state.eventTimes[c.Item] = transactionTime
		}
		state.eventNumbers[c.Item] = r.recordedUpdates
	}
}

// balanceUpdatesRecorded returns the count of user data stream balance events and REST balance snapshots recorded,
// which each later one exceeds
func (e *Exchange) balanceUpdatesRecorded() uint64 {
	r := &e.balanceRefresh
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.recordedUpdates
}

// recordBalanceSnapshot numbers a REST snapshot of an account's balances as they are stored. It becomes the latest one of
// each currency in updated, whose update time it records, except where an earlier snapshot recorded a later update.
// Unless partial, the snapshot is recorded whole: it also becomes the latest one of every currency that the store doesn't
// hold, and dates the account by asOf, the account's update time where Binance gives one. A snapshot older than the one
// that dates the account isn't recorded at all
func (e *Exchange) recordBalanceSnapshot(ctx context.Context, a asset.Item, asOf time.Time, updated map[*currency.Item]time.Time, partial bool) {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return
	}
	r := &e.balanceRefresh
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.stateOf(creds, a)
	if asOf.Before(state.snapshotTime) {
		return
	}
	r.recordedUpdates++
	for c, updateTime := range updated {
		if !updateTime.Before(state.currencySnapshotTimes[c]) {
			state.currencySnapshotNumbers[c], state.currencySnapshotTimes[c] = r.recordedUpdates, updateTime
		}
	}
	if !partial {
		state.snapshotNumber, state.snapshotTime = r.recordedUpdates, asOf
	}
}

// balanceSnapshotTime returns the account update time of the latest REST snapshot of an account's balances of an asset
func (e *Exchange) balanceSnapshotTime(creds *accounts.Credentials, a asset.Item) time.Time {
	r := &e.balanceRefresh
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stateOf(creds, a).snapshotTime
}

// balanceEventTimes returns the transaction time of the latest user data stream event to report each currency of an
// account's balances of an asset
func (e *Exchange) balanceEventTimes(creds *accounts.Credentials, a asset.Item) map[*currency.Item]time.Time {
	r := &e.balanceRefresh
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.stateOf(creds, a).eventTimes)
}

// refreshBalances refreshes an account's available balances of an asset over REST once a user data stream balance event
// has stored its balances, or an order event has changed the margin open orders hold, or has the refresh running for
// them go once more. An order event passes confirm, so that its refresh is made once more an interval later. Refreshes
// run while the websocket is connected, or connecting, as a private connection streams while the manager dials the
// connections after it
func (e *Exchange) refreshBalances(ctx context.Context, a asset.Item, confirm bool) {
	r := &e.balanceRefresh
	r.mu.Lock()
	defer r.mu.Unlock()
	if !e.Websocket.IsConnected() && !e.Websocket.IsConnecting() {
		return
	}
	// The refresh outlives the event: it stops when the websocket disconnects, and a later event's refresh must not end
	// with this event's context
	ctx, creds, err := e.pinCredentials(context.WithoutCancel(ctx))
	if err != nil {
		log.Errorf(log.WebsocketMgr, "%s %s balance refresh after a user data stream event failed: %v", e.Name, a, err)
		return
	}
	state := r.stateOf(creds, a)
	if confirm {
		state.confirming = true
	}
	if state.running {
		state.pending = true
		return
	}
	state.running = true
	go e.runBalanceRefresh(ctx, state, a, cmp.Or(r.interval, balanceRefreshInterval))
}

// runBalanceRefresh refreshes the available balances of an asset that state belongs to, those of the account ctx
// carries credentials of, then once more after each interval in which they changed again, or in which REST still lagged,
// the refresh failed or an order event's refresh awaited confirmation, at most balanceRefreshAttempts times for one
// event, and once more to confirm an order event's refresh that succeeds without lagging on the last, while the
// websocket is connected or connecting; a confirmation the attempts leave unmade is left to the balances' next refresh,
// and a refresh already under way when it disconnects finishes its request
func (e *Exchange) runBalanceRefresh(ctx context.Context, state *balanceState, a asset.Item, interval time.Duration) {
	r := &e.balanceRefresh
	// unconfirmed reports that the latest refresh to succeed without lagging was an order event's, which another must follow
	var unconfirmed bool
	for attempts := 1; ; attempts++ {
		// Checked under the lock events take to ask for another refresh, so one made after a reconnection starts its own
		// rather than being cleared here
		r.mu.Lock()
		if !e.Websocket.IsConnected() && !e.Websocket.IsConnecting() {
			state.running, state.pending, state.confirming = false, false, false
			r.mu.Unlock()
			return
		}
		confirm := state.confirming
		state.confirming = false
		r.mu.Unlock()
		lagging, err := e.refreshAvailableBalances(ctx, a)
		if err != nil {
			log.Errorf(log.WebsocketMgr, "%s %s balance refresh after a user data stream event failed: %v", e.Name, a, err)
		}
		time.Sleep(interval)
		// A refresh that failed, or found REST still lagging, cannot confirm an order event
		current := err == nil && !lagging
		r.mu.Lock()
		if confirm && !current {
			state.confirming = true
		}
		if current {
			unconfirmed = confirm
		}
		again := state.pending
		if again {
			// Another event changed the balances, so its refresh has attempts of its own
			attempts = 0
		} else {
			again = !current && attempts < balanceRefreshAttempts || confirm && current
		}
		if !again && unconfirmed {
			state.confirming = true
		}
		state.pending, state.running = false, again
		r.mu.Unlock()
		if !again {
			return
		}
	}
}

// refreshAvailableBalances stores and relays the available balances and margin held that REST reports for an asset, and
// returns whether REST lags and should be asked again. The user data stream reports each wallet balance as it changes,
// so a balance is stored only for a currency without one, or beside the same wallet balance. A reply with another wallet
// balance can predate an event, or show a change whose event is still to come or was missed. It counts as lagging when
// the stream has reported the currency before, as asking again can't bring the two together otherwise.
//
// A currency is skipped, and counts as lagging, when:
//   - Its update time is earlier than its latest event's, or than a recorded snapshot's for it or its account. Having
//     none counts as earlier than any.
//   - It contradicts a snapshot stored since the request, as contradictedBalances finds, and no event has reported it
//     since the request.
//
// Any other that an event has reported since the request is skipped too, and left to that event's own refresh. Then
// recordBalanceSnapshot is given each balance that the store holds as the reply shows it, and the snapshot whole when
// the reply lists no other. Only a poll removes a stored currency that REST leaves out.
//
// The balances are stored and relayed under the balance store lock, so that relays keep the order of the stores, and for
// the credentials the refresh starts with, which sign its request
func (e *Exchange) refreshAvailableBalances(ctx context.Context, a asset.Item) (lagging bool, err error) {
	ctx = e.signingContext(ctx)
	updatesBefore := e.balanceUpdatesRecorded()
	subAccount, updated, asOf, err := e.accountBalances(ctx, a)
	if err != nil {
		return false, err
	}
	err = e.withBalanceStore(func() error {
		creds, err := e.GetCredentials(ctx)
		if err != nil {
			return err
		}
		r := &e.balanceRefresh
		r.mu.Lock()
		state := r.stateOf(creds, a)
		eventTimes, eventNumbers := maps.Clone(state.eventTimes), maps.Clone(state.eventNumbers)
		snapshotTime, snapshotTimes := state.snapshotTime, maps.Clone(state.currencySnapshotTimes)
		r.mu.Unlock()
		contradicted := e.contradictedBalances(ctx, a, subAccount, updated, asOf, updatesBefore)
		refreshed := accounts.NewSubAccount(a, "")
		var errs error
		for c, fetched := range subAccount.Balances {
			eventTime, streamed := eventTimes[c.Item]
			_, contradicts := contradicted[c]
			eventSince := eventNumbers[c.Item] > updatesBefore
			switch shown := updated[c.Item]; {
			case streamed && shown.Before(eventTime), shown.Before(snapshotTimes[c.Item]), shown.Before(snapshotTime), contradicts && !eventSince:
				lagging = true
				continue
			case eventSince:
				continue
			}
			// A balance kept is left as it was, as storing it would stamp it as current
			var saved bool
			balance, err := e.Accounts.UpdateBalanceIf(ctx, "", a, c, func(stored *accounts.Balance) bool {
				if stored.UpdatedAt.IsZero() || stored.Total == fetched.Total {
					stored.Total, stored.Hold, stored.Free = fetched.Total, fetched.Hold, fetched.Free
					saved = true
					return true
				}
				// Asking again cannot reconcile a currency the stream does not report
				lagging = lagging || streamed
				return false
			})
			if saved && err == nil {
				refreshed.Balances.Set(c, balance)
			}
			errs = common.AppendError(errs, err)
		}
		// Compared with the store, as UpdateBalanceIf can fail to publish a balance that it has stored
		stored := e.storedBalances(creds, a, subAccount.ID)
		var partial bool
		for c, fetched := range subAccount.Balances {
			if balance, ok := stored[c.Item.Currency()]; !ok || !sameBalance(&balance, &fetched) {
				delete(updated, c.Item)
				partial = true
			}
		}
		e.recordBalanceSnapshot(ctx, a, asOf, updated, partial)
		if len(refreshed.Balances) > 0 {
			if err := e.Websocket.DataHandler.Send(ctx, accounts.SubAccounts{refreshed}); err != nil {
				log.Errorf(log.WebsocketMgr, "%s %s balance refresh: %v", e.Name, a, err)
			}
		}
		return errs
	})
	return lagging, err
}

// storedBalances returns the balances stored for a sub-account of an account's asset, or nil when it isn't stored
func (e *Exchange) storedBalances(creds *accounts.Credentials, a asset.Item, subAccountID string) accounts.CurrencyBalances {
	subAccounts, err := e.Accounts.SubAccounts(creds, a)
	if err != nil {
		return nil
	}
	for _, s := range subAccounts {
		if s.ID == subAccountID {
			return s.Balances
		}
	}
	return nil
}

// sameBalance returns whether two balances hold the same amounts, whenever each was stored
func sameBalance(x, y *accounts.Balance) bool {
	b := *x
	b.Currency, b.UpdatedAt = y.Currency, y.UpdatedAt
	return b == *y
}

// contradictedBalances returns the stored balances that a REST reply contradicts, for the caller to keep while it asks
// REST again. Two replies can show different balances with the same update time, or with none, and the request made
// first can be answered last, as it can wait on the rate limiter, be sent again or be slow on its way. Nothing then
// tells which reply is the later one, but a request made once a reply is stored is answered after it.
//
// Only the currencies that another reply was recorded for since updatesBefore, the count noted before the request, are
// compared. One that the store holds goes by the latest snapshot recorded for it, and any other by the latest one
// recorded whole too, which counts as leaving it out.
//
// The reply contradicts the store when it shows another balance with the same update time, the later of the currency's
// and the account's, or when neither has a time. A currency that the reply or the store leaves out has a balance of zero
// there. Nothing but the account's update time dates a currency that the store leaves out, so without one any balance of
// it but zero contradicts the store, whatever its own time. The balance returned for such a currency is empty.
//
// A zero balance that only the reply lists contradicts nothing. It is taken out of the reply and of updated. Stored, it
// would be compared by its own time, and an older reply that shows a later one could bring back a balance that a newer
// reply left out. The caller holds the balance store lock
func (e *Exchange) contradictedBalances(ctx context.Context, a asset.Item, subAccount *accounts.SubAccount, updated map[*currency.Item]time.Time, asOf time.Time, updatesBefore uint64) accounts.CurrencyBalances {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return nil
	}
	r := &e.balanceRefresh
	r.mu.Lock()
	state := r.stateOf(creds, a)
	snapshotNumber, snapshotNumbers := state.snapshotNumber, maps.Clone(state.currencySnapshotNumbers)
	snapshotTime, snapshotTimes := state.snapshotTime, maps.Clone(state.currencySnapshotTimes)
	r.mu.Unlock()
	codes, stored := make(map[*currency.Item]currency.Code), make(map[*currency.Item]accounts.Balance)
	for c, balance := range e.storedBalances(creds, a, subAccount.ID) {
		codes[c.Item], stored[c.Item] = c, balance
	}
	for c := range subAccount.Balances {
		codes[c.Item] = c
	}
	later := func(x, y time.Time) time.Time {
		if x.After(y) {
			return x
		}
		return y
	}
	contradicted := make(accounts.CurrencyBalances)
	for item, c := range codes {
		kept, held := stored[item]
		number := snapshotNumbers[item]
		if !held {
			number = max(number, snapshotNumber)
		}
		if number <= updatesBefore {
			continue
		}
		shown, undated := subAccount.Balances[c], !held && snapshotTime.IsZero()
		switch {
		case sameBalance(&shown, &kept):
			if !held {
				delete(subAccount.Balances, c)
				delete(updated, item)
			}
		case undated || later(updated[item], asOf).Equal(later(snapshotTimes[item], snapshotTime)):
			contradicted[c] = kept
		}
	}
	return contradicted
}

// keepStreamedBalances replaces a REST poll's snapshot balances with the stored balances of the poll's account where a
// stream event or a later REST snapshot is newer. One whose latest event has the time that the snapshot shows stands
// too, when that event was recorded since the request or the snapshot shows another wallet balance.
//
// A currency the snapshot leaves out goes by the newest time that the snapshot shows. It keeps its stored balance while
// its own latest event or snapshot is newer than that, or while its latest event has that time and was recorded since
// the request. The time of the account's latest snapshot doesn't count for it, as a refresh can move that on and keep a
// balance that its reply leaves out. A zero balance counts as left out where a later snapshot dates the account.
//
// It takes out of updated a currency whose balance it keeps at the event's time, as the snapshot isn't recorded for it,
// and adds each recorded one that the snapshot removes, with the newest time it shows, or none if it never had one.
// It returns whether the snapshot is behind the stream: whether it shows a currency as updated before its latest event,
// or at that event's time with another wallet balance or with the event recorded since the request.
// The caller holds the balance store lock until the snapshot is stored
func (e *Exchange) keepStreamedBalances(ctx context.Context, a asset.Item, subAccount *accounts.SubAccount, updated map[*currency.Item]time.Time, asOf time.Time, updatesBefore uint64) bool {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return false
	}
	r := &e.balanceRefresh
	r.mu.Lock()
	state := r.stateOf(creds, a)
	eventTimes, eventNumbers, snapshotTime := maps.Clone(state.eventTimes), maps.Clone(state.eventNumbers), state.snapshotTime
	latestTimes := maps.Clone(state.currencySnapshotTimes)
	r.mu.Unlock()
	for c, eventTime := range eventTimes {
		if eventTime.After(latestTimes[c]) {
			latestTimes[c] = eventTime
		}
	}
	newest := asOf
	reported := make(map[*currency.Item]currency.Code, len(subAccount.Balances))
	var behind bool
	for c, balance := range subAccount.Balances {
		if updated[c.Item].After(newest) {
			newest = updated[c.Item]
		}
		if eventTime, streamed := eventTimes[c.Item]; streamed && (updated[c.Item].Before(eventTime) || (updated[c.Item].Equal(eventTime) && eventNumbers[c.Item] > updatesBefore)) {
			behind = true
		}
		if asOf.Before(snapshotTime) && sameBalance(&balance, &accounts.Balance{}) {
			// The later snapshot can be a refresh that left the currency out too and kept an older balance of it
			delete(subAccount.Balances, c)
			continue
		}
		reported[c.Item] = c
		if snapshotTime.After(latestTimes[c.Item]) {
			latestTimes[c.Item] = snapshotTime
		}
	}
	for item, latestTime := range latestTimes {
		c, ok := reported[item]
		shown := newest
		if ok {
			shown = updated[item]
		} else {
			c = item.Currency()
		}
		if eventTime, streamed := eventTimes[item]; streamed && eventTime.Equal(shown) {
			stored, err := e.Accounts.GetBalance("", creds, a, c)
			if err == nil && (eventNumbers[item] > updatesBefore || ok && stored.Total != subAccount.Balances[c].Total) {
				subAccount.Balances.Set(c, stored)
				// The snapshot isn't recorded for the event's balance, or a later one of the same time would contradict it
				delete(updated, item)
				behind = behind || ok
				continue
			}
		}
		switch {
		case ok && !updated[item].Before(latestTime):
			continue
		case !ok && !latestTime.After(newest):
			// The snapshot removes the currency, so its newest update time is recorded for the currency too, and an
			// older reply that still lists it cannot bring it back
			if updated[item] = newest; latestTime.IsZero() {
				updated[item] = latestTime
			}
			continue
		}
		if stored, err := e.Accounts.GetBalance("", creds, a, c); err == nil {
			subAccount.Balances.Set(c, stored)
		} else if errors.Is(err, accounts.ErrNoBalances) {
			delete(subAccount.Balances, c)
		}
	}
	return behind
}

// futuresPosition builds a position from its signed size. Hedge mode reports the side; one-way mode, BOTH, signs the
// amount
func futuresPosition(exchangeName string, a asset.Item, pair currency.Pair, positionSide string, amount decimal.Decimal, updated time.Time) futures.Position {
	p := futures.Position{
		Exchange:    exchangeName,
		Asset:       a,
		Pair:        pair,
		LatestSize:  amount.Abs(),
		Status:      order.Open,
		LastUpdated: updated,
	}
	switch {
	case positionSide == "LONG", positionSide != "SHORT" && amount.IsPositive():
		p.OpeningDirection = order.Long
	case positionSide == "SHORT", amount.IsNegative():
		p.OpeningDirection = order.Short
	}
	p.LatestDirection = p.OpeningDirection
	if amount.IsZero() {
		p.Status = order.Closed
		p.CloseDate = updated
	}
	return p
}

// processFuturesOrderTradeUpdate relays an order update as an order detail. The event carries no creation time, so
// the order is dated by the update, which order stores keep from the first update they see. A fill's commission is
// reported as the update's fee too: see docs/WS_ORDER_EVENTS.md. An update changing the margin open orders hold
// refreshes the asset's balances, as no balance event reports that change
func (e *Exchange) processFuturesOrderTradeUpdate(ctx context.Context, data []byte, a asset.Item) error {
	var resp FuturesOrderTradeUpdate
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	o := &resp.Order
	if changesOpenOrderMargin(o.ExecutionType) {
		e.refreshBalances(ctx, a, true)
	}
	pair, err := e.userDataPair(o.Symbol, a)
	if err != nil {
		log.Warnf(log.WebsocketMgr, "%s %s order update: skipping order %d: %v", e.Name, a, o.OrderID, err)
		return nil
	}
	side, err := order.StringToOrderSide(string(o.Side))
	if err != nil {
		return err
	}
	orderType, err := derivativesOrderType(o.OrderType)
	if err != nil {
		return err
	}
	orderType = liquidationOrderType(o.ClientOrderID, orderType)
	status, err := derivativesOrderStatus(o.OrderStatus)
	if err != nil {
		return err
	}
	tif, err := derivativesTimeInForce(o.TimeInForce)
	if err != nil {
		return err
	}
	d := &order.Detail{
		TimeInForce:          tif,
		ReduceOnly:           o.IsReduceOnly,
		Price:                o.OriginalPrice.Float64(),
		Amount:               o.OriginalQuantity.Float64(),
		TriggerPrice:         o.StopPrice.Float64(),
		AverageExecutedPrice: o.AveragePrice.Float64(),
		ExecutedAmount:       o.OrderFilledAccumulatedQuantity.Float64(),
		RemainingAmount:      remainingAmount(o.OriginalQuantity, o.OrderFilledAccumulatedQuantity),
		FeeAsset:             o.CommissionAsset,
		Exchange:             e.Name,
		OrderID:              strconv.FormatUint(o.OrderID, 10),
		ClientOrderID:        o.ClientOrderID,
		Type:                 orderType,
		Side:                 side,
		Status:               status,
		AssetType:            a,
		Date:                 o.OrderTradeTime.Time(),
		LastUpdated:          o.OrderTradeTime.Time(),
		CloseTime:            timeIfClosed(status, o.OrderTradeTime.Time()),
		Pair:                 pair,
	}
	if a == asset.USDTMarginedFutures {
		// Matches the quote total the order queries report as the cost; a COIN-M order's cost is in the base asset,
		// which needs the contract size the event lacks
		d.Cost = o.AveragePrice.Decimal().Mul(o.OrderFilledAccumulatedQuantity.Decimal()).InexactFloat64()
		d.CostAsset = futuresCostAsset(a, pair)
	}
	if orderType == order.TrailingStop || o.OriginalOrderType == "TRAILING_STOP_MARKET" {
		// Binance documents the stop price as meaningless for trailing stops, which trigger at their activation price;
		// the original type still names a trailing stop once it has triggered as another type
		d.TriggerPrice = o.ActivationPrice.Float64()
	}
	// CALCULATED is a liquidation's execution, which fills the order as a trade does
	if o.ExecutionType == "TRADE" || o.ExecutionType == "CALCULATED" {
		d.Fee = o.Commission.Float64()
		d.Trades = []order.TradeHistory{{
			Price:     o.LastFilledPrice.Float64(),
			Amount:    o.OrderLastFilledQuantity.Float64(),
			Fee:       d.Fee,
			Exchange:  e.Name,
			TID:       strconv.FormatUint(o.TradeID, 10),
			Type:      orderType,
			Side:      side,
			Timestamp: o.OrderTradeTime.Time(),
			IsMaker:   o.IsMaker,
			FeeAsset:  o.CommissionAsset.String(),
		}}
	}
	return e.Websocket.DataHandler.Send(ctx, d)
}

// processFuturesAlgoUpdate relays an ALGO_UPDATE event, then its algo order as an order detail identified by the algo
// order ID, the ID SubmitOrder returns for conditional orders, with the status and type conversions of the REST algo
// order queries and the remainder of the executed quantity the update reports. The detail carries no trades: the
// updates of the order a triggered algo order places report its fills
func (e *Exchange) processFuturesAlgoUpdate(ctx context.Context, data []byte, a asset.Item) error {
	var resp FuturesAlgoUpdate
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	if err := e.Websocket.DataHandler.Send(ctx, &resp); err != nil {
		return err
	}
	o := &resp.Order
	pair, err := e.userDataPair(o.Symbol, a)
	if err != nil {
		log.Warnf(log.WebsocketMgr, "%s %s algo update: skipping the order detail of algo order %d: %v", e.Name, a, o.AlgoID, err)
		return nil
	}
	vars, err := compatibleOrderVars(a, o.Side, "", o.OrderType, o.TimeInForce)
	if err != nil {
		return err
	}
	status, err := algoOrderStatus(o.AlgoStatus)
	if err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, &order.Detail{
		TimeInForce:          vars.TimeInForce,
		ReduceOnly:           o.IsReduceOnly,
		Price:                o.OrderPrice.Float64(),
		Amount:               o.Quantity.Float64(),
		TriggerPrice:         o.TriggerPrice.Float64(),
		AverageExecutedPrice: o.AverageFillPrice.Float64(),
		ExecutedAmount:       o.ExecutedQuantity.Float64(),
		RemainingAmount:      max(remainingAmount(o.Quantity, o.ExecutedQuantity), 0),
		Exchange:             e.Name,
		OrderID:              formatAlgoOrderID(o.AlgoID),
		ClientOrderID:        o.ClientAlgoID,
		TriggeredOrderID:     o.OrderID,
		Type:                 vars.OrderType,
		Side:                 vars.Side,
		Status:               status,
		AssetType:            a,
		Date:                 resp.TransactionTime.Time(),
		LastUpdated:          resp.TransactionTime.Time(),
		CloseTime:            timeIfClosed(status, resp.TransactionTime.Time()),
		Pair:                 pair,
	})
}

// derivativesOrderType converts a USDⓈ-M, COIN-M or options order type, matching the REST order conversions. STOP
// and TAKE_PROFIT are Binance's stop and take profit limit orders
func derivativesOrderType(orderType OrderType) (order.Type, error) {
	switch orderType {
	case "LIMIT":
		return order.Limit, nil
	case marketOrderType:
		return order.Market, nil
	case "STOP":
		return order.StopLimit, nil
	case "STOP_MARKET":
		return order.StopMarket, nil
	case "TAKE_PROFIT":
		return order.TakeProfitLimit, nil
	case "TAKE_PROFIT_MARKET":
		return order.TakeProfitMarket, nil
	case "TRAILING_STOP_MARKET":
		return order.TrailingStop, nil
	case "LIQUIDATION":
		return order.Liquidation, nil
	default:
		return order.UnknownType, fmt.Errorf("%w: %q", order.ErrUnrecognisedOrderType, orderType)
	}
}

// derivativesOrderStatus converts a USDⓈ-M, COIN-M or options order status. EXPIRED_IN_MATCH means self-trade
// prevention expired the order, which closes it like any expiry (order.STP is neither an active nor an inactive status);
// NEW_INSURANCE and NEW_ADL mark liquidation orders
func derivativesOrderStatus(status string) (order.Status, error) {
	switch status {
	case "EXPIRED_IN_MATCH":
		return order.Expired, nil
	case "NEW_INSURANCE":
		return order.Liquidated, nil
	case "NEW_ADL":
		return order.AutoDeleverage, nil
	default:
		// The order package's own error cannot be matched outside it
		s, err := order.StringToOrderStatus(status)
		if err != nil {
			return order.UnknownStatus, fmt.Errorf("%w: %q", errUnknownOrderStatus, status)
		}
		return s, nil
	}
}

// derivativesTimeInForce converts a time in force. GTX, Binance's post only time in force, and RPI orders are post
// only, as SubmitOrder reports a post only order, and GTE_GTC, the time in force of close position orders, keeps an
// order until it is cancelled or the position it closes is gone. OTC, which USDⓈ-M documents without a meaning, has
// no equivalent, so its orders convert with no time in force rather than failing
func derivativesTimeInForce(timeInForce TimeInForce) (order.TimeInForce, error) {
	switch timeInForce {
	case "GTX", "RPI":
		return order.PostOnly, nil
	case "GTE_GTC":
		return order.GoodTillCancel, nil
	case "OTC":
		return order.UnknownTIF, nil
	default:
		return order.StringToTimeInForce(string(timeInForce))
	}
}

// processAndSendTicker stores a ticker before relaying it, so a ticker that fails processing is never relayed
func (e *Exchange) processAndSendTicker(ctx context.Context, p *ticker.Price) error {
	if err := ticker.ProcessTicker(p); err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, p)
}

// processAndSendTickers stores a batch of tickers and relays only those that were processed
func (e *Exchange) processAndSendTickers(ctx context.Context, prices []ticker.Price) error {
	processed, err := ticker.ProcessBatch(prices)
	if len(processed) == 0 {
		return err
	}
	return common.AppendError(err, e.Websocket.DataHandler.Send(ctx, processed))
}
