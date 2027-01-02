package kraken

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"text/template"
	"time"

	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/log"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

const (
	wsPublicURL  = "wss://ws.kraken.com/v2"
	wsPrivateURL = "wss://ws-auth.kraken.com/v2"
	wsLevel3URL  = "wss://ws-l3.kraken.com/v2"

	// wsPublicConnection, wsPrivateConnection and wsLevel3Connection are the message filters of the public connection,
	// the authenticated connection and the level 3 order book connection, which takes a token to subscribe
	wsPublicConnection  = "public"
	wsPrivateConnection = "private"
	wsLevel3Connection  = "level3"

	// wsPingDelay keeps a connection active, as Kraken closes connections after about a minute without traffic
	wsPingDelay = 27 * time.Second

	// wsTokenReplaceWait limits how long requests wait for an expired token's replacement, and how soon another is tried
	// after one fails
	wsTokenReplaceWait = 10 * time.Second

	wsMethodSubscribe   = "subscribe"
	wsMethodUnsubscribe = "unsubscribe"
	wsMethodPong        = "pong"

	wsChannelStatus     = "status"
	wsChannelHeartbeat  = "heartbeat"
	wsChannelTicker     = "ticker"
	wsChannelBook       = "book"
	wsChannelOHLC       = "ohlc"
	wsChannelTrade      = "trade"
	wsChannelInstrument = "instrument"
	wsChannelExecutions = "executions"
	wsChannelBalances   = "balances"
	wsChannelLevel3     = "level3"

	wsTypeSnapshot = "snapshot"
)

// wsBookDepths maps the order book depths the book channel takes to the depths sent
var wsBookDepths = map[int]uint64{10: 10, 25: 25, 100: 100, 500: 500, 1000: 1000}

// wsLevel3Depths maps the order book depths the level3 channel takes to the depths sent
var wsLevel3Depths = map[int]uint64{10: 10, 100: 100, 1000: 1000}

// channelNames maps standard channel names to websocket v2 channels. My orders and my trades share the executions
// channel, which reports both, and all orders are the level 3 order book's
var channelNames = map[string]string{
	subscription.TickerChannel:    wsChannelTicker,
	subscription.OrderbookChannel: wsChannelBook,
	subscription.CandlesChannel:   wsChannelOHLC,
	subscription.AllTradesChannel: wsChannelTrade,
	subscription.AllOrdersChannel: wsChannelLevel3,
	subscription.MyOrdersChannel:  wsChannelExecutions,
	subscription.MyTradesChannel:  wsChannelExecutions,
	subscription.MyWalletChannel:  wsChannelBalances,
}

// spotAccountChannels are the account's websocket v2 channels, which take no symbols
var spotAccountChannels = []string{wsChannelExecutions, wsChannelBalances}

// bookChannels are the websocket v2 channels and the futures feed that stream order books
var bookChannels = []string{wsChannelBook, wsChannelLevel3, wsFuturesFeedBook}

var defaultSubscriptions = subscription.List{
	{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
	{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel},
	{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.OneMin},
	{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 1000},
	{Enabled: true, Channel: subscription.MyOrdersChannel, Authenticated: true},
	{Enabled: true, Channel: subscription.MyTradesChannel, Authenticated: true},
	{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
	{Enabled: true, Asset: asset.Futures, Channel: subscription.AllTradesChannel},
	{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel},
	{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true},
	{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, Authenticated: true},
	{Enabled: true, Asset: asset.Futures, Channel: subscription.MyWalletChannel, Authenticated: true},
}

// connectionSetups returns the setups of the spot connections: the public connection, which streams market data, the
// private connection, which streams account data and takes trading requests, and the level 3 order book connection;
// and of the futures connection, which streams futures market and account data. The private, level 3 and futures
// connections are optional, as no other connection's feeds depend on them, so one that fails to connect, or drops, is
// dialled again on its own while the others stay up; losing the public connection reconnects them all, except any
// already waiting for a retry. A connection's account feeds are all for one account, the one configured when the first of
// them is subscribed to, or the client's that enabled the websocket when none is. Level 3 order books take a token of the
// account configured now, or the one held when it gives none
func (e *Exchange) connectionSetups(exch *config.Exchange) ([]*websocket.ConnectionSetup, error) {
	setups := make([]*websocket.ConnectionSetup, 0, 4)
	for _, c := range []struct {
		filter                 string
		url                    exchange.URL
		connect                func(context.Context, websocket.Connection) error
		generate               func(context.Context) (subscription.List, error)
		subscribe, unsubscribe func(context.Context, websocket.Connection, subscription.List) error
		handle                 func(context.Context, websocket.Connection, []byte) error
		optional               bool
	}{
		{wsPublicConnection, exchange.WebsocketSpot, e.wsConnect, e.generatePublicSubscriptions, e.subscribeForConnection, e.unsubscribeForConnection, e.wsHandleData, false},
		{wsPrivateConnection, exchange.WebsocketSpotSupplementary, e.wsConnect, e.generatePrivateSubscriptions, e.subscribeForConnection, e.unsubscribeForConnection, e.wsHandleData, true},
		{wsLevel3Connection, exchange.WebsocketPrivate, e.wsConnect, e.generateLevel3Subscriptions, e.subscribeForConnection, e.unsubscribeForConnection, e.wsHandleData, true},
		{wsFuturesConnection, exchange.WebsocketFutures, e.wsFuturesConnect, e.generateFuturesSubscriptions, e.futuresSubscribe, e.futuresUnsubscribe, e.wsFuturesHandleData, true},
	} {
		u, err := e.API.Endpoints.GetURL(c.url)
		if err != nil {
			return nil, err
		}
		var account *atomic.Pointer[accounts.Credentials]
		switch c.filter {
		case wsPrivateConnection:
			account = &e.wsPrivateAccount
		case wsFuturesConnection:
			account = &e.wsFuturesAccount
		}
		generate := func(ctx context.Context) (subscription.List, error) {
			return c.generate(e.configuredAccountContext(ctx))
		}
		forAccount := func(manage func(context.Context, websocket.Connection, subscription.List) error) func(context.Context, websocket.Connection, subscription.List) error {
			return func(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
				ctx = e.configuredAccountContext(ctx)
				if account == nil {
					return manage(ctx, conn, subs)
				}
				if slices.ContainsFunc(subs, isAccountFeed) && !slices.ContainsFunc(conn.Subscriptions().List(), isAccountFeed) {
					// Without credentials none are stored, so these feeds fail rather than stream the last ones' account
					creds, err := e.GetCredentials(ctx)
					account.Store(creds)
					if err == nil && account == &e.wsPrivateAccount {
						e.wsInvalidKey.Store(nil)
					}
				}
				return manage(accounts.DeployCredentialsToContext(ctx, account.Load()), conn, subs)
			}
		}
		setups = append(setups, &websocket.ConnectionSetup{
			URL:                   u,
			MessageFilter:         c.filter,
			Connector:             c.connect,
			GenerateSubscriptions: generate,
			Subscriber:            forAccount(c.subscribe),
			Unsubscriber:          forAccount(c.unsubscribe),
			Handler:               c.handle,
			Optional:              c.optional,
			RateLimit:             request.NewWeightedRateLimitByDuration(50 * time.Millisecond),
			ResponseCheckTimeout:  exch.WebsocketResponseCheckTimeout,
			ResponseMaxLimit:      exch.WebsocketResponseMaxLimit,
		})
	}
	return setups, nil
}

// isAccountFeed reports whether a subscription is to one of an account's feeds
func isAccountFeed(s *subscription.Subscription) bool {
	return slices.Contains(spotAccountChannels, s.QualifiedChannel) || slices.Contains(futuresAccountFeeds, s.QualifiedChannel)
}

// configuredAccountContext returns ctx without the credentials and sub-account of a client that enabled the websocket, as
// the websocket manager connects, subscribes and reconnects under that client's context, while the feeds are the
// configured account's. Without a usable configured account it returns ctx as it is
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

// wsConnect dials a connection and keeps it alive
func (e *Exchange) wsConnect(ctx context.Context, conn websocket.Connection) error {
	if err := conn.Dial(ctx, &gws.Dialer{}, http.Header{}, nil); err != nil {
		return err
	}
	conn.SetupPingHandler(request.Unset, websocket.PingHandler{
		Message:     []byte(`{"method":"ping"}`),
		Delay:       wsPingDelay,
		MessageType: gws.TextMessage,
	})
	return nil
}

// GetSubscriptionTemplate returns a subscription channel template, which makes one subscription for each pair as Kraken
// acknowledges each pair of a request on its own, except for an account channel or a futures feed without products
func (e *Exchange) GetSubscriptionTemplate(*subscription.Subscription) (*template.Template, error) {
	return template.New("master.tmpl").Funcs(template.FuncMap{"channelName": channelName, "perPair": perPair}).Parse(subTplText)
}

// generateSubscriptions expands the configured subscriptions. A subscription for all assets is spot's alone, as one saved
// before futures websocket support was, when futures refuses it, whether it names the standard channel or Kraken's, or
// when it names pairs for a feed taking products, as a symbol of one asset is no symbol of the other. An account feed
// drops any pairs it names, so these leave it for both assets. A subscription refused by itself is left out, or kept for
// futures alone if it is for all assets, and if anything is left to subscribe to, its error does not stop the websocket
// connecting
func (e *Exchange) generateSubscriptions() (subscription.List, error) {
	subs := e.Features.Subscriptions.Clone()
	for _, s := range subs {
		if s.Asset == asset.All && ((len(s.Pairs) != 0 && perPair(s, asset.Futures)) || validateFuturesSubscription(&subscription.Subscription{QualifiedChannel: channelName(s, asset.Futures), Levels: s.Levels}) != nil) {
			s.Asset = asset.Spot
		}
	}
	expanded, err := subs.ExpandTemplates(e)
	if err == nil {
		return expanded, nil
	}
	var refused error
	subs = slices.DeleteFunc(subs, func(s *subscription.Subscription) bool {
		_, err := subscription.List{s}.ExpandTemplates(e)
		// One that conflicts with a live subscription stays, as a refresh without it would unsubscribe the live one
		if err == nil || errors.Is(err, subscription.ErrExclusiveSubscription) {
			return false
		}
		refused = common.AppendError(refused, err)
		if s.Asset == asset.All {
			// Futures takes it, so spot refused it, such as an order book without a depth
			s.Asset = asset.Futures
			return false
		}
		return true
	})
	if refused != nil {
		if expanded, err = subs.ExpandTemplates(e); err == nil && len(expanded) != 0 {
			return expanded, fmt.Errorf("%w: %w", websocket.ErrSubscriptionPartial, refused)
		}
	}
	return nil, common.AppendError(err, refused)
}

// ValidateSubscriptions rejects order book depths, candle intervals and futures feeds Kraken does not stream, and a
// pair subscribed to at two order book depths or to both its level 2 and level 3 order books, whose updates would be
// applied to one book
func (e *Exchange) ValidateSubscriptions(l subscription.List) error {
	type book struct {
		channel string
		levels  int
	}
	books := make(map[key.PairAsset]book)
	for _, s := range l {
		if s.Asset == asset.Futures {
			if err := validateFuturesSubscription(s); err != nil {
				return err
			}
			continue
		}
		switch s.QualifiedChannel {
		case wsChannelBook, wsChannelLevel3:
			depths, valid := wsBookDepths, "10, 25, 100, 500 or 1000"
			if s.QualifiedChannel == wsChannelLevel3 {
				depths, valid = wsLevel3Depths, "10, 100 or 1000"
			}
			if _, ok := depths[s.Levels]; !ok {
				return fmt.Errorf("%w: %s depth %d is not %s", errInvalidDepth, s, s.Levels, valid)
			}
			for _, p := range s.Pairs {
				k := key.NewPairAsset(s.Asset, p)
				if b, ok := books[k]; ok && b != (book{s.QualifiedChannel, s.Levels}) {
					return fmt.Errorf("%w for %s order books %s %d and %s %d", subscription.ErrExclusiveSubscription, p, b.channel, b.levels, s.QualifiedChannel, s.Levels)
				}
				books[k] = book{s.QualifiedChannel, s.Levels}
			}
		case wsChannelOHLC:
			if !slices.Contains(spotIntervals, s.Interval) {
				return fmt.Errorf("%s: %w: %s", s, kline.ErrUnsupportedInterval, s.Interval)
			}
		}
	}
	return nil
}

// validateFuturesSubscription rejects a futures subscription to a feed Kraken does not stream, or to an order book at a
// depth, as the book feed streams whole books
func validateFuturesSubscription(s *subscription.Subscription) error {
	if !slices.Contains(futuresProductFeeds, s.QualifiedChannel) && !slices.Contains(futuresAccountFeeds, s.QualifiedChannel) && s.QualifiedChannel != wsFuturesFeedHeartbeat {
		return fmt.Errorf("%w: %s", errFuturesUnsupportedFeed, s)
	}
	if s.QualifiedChannel == wsFuturesFeedBook && s.Levels != 0 {
		return fmt.Errorf("%w: %s depth %d", errFuturesOrderbookLevels, s, s.Levels)
	}
	return nil
}

// generatePublicSubscriptions returns the public connection's subscriptions, and the error for any left out, which the
// other connections' generators leave to it
func (e *Exchange) generatePublicSubscriptions(_ context.Context) (subscription.List, error) {
	subs, err := e.generateSubscriptions()
	if subs == nil {
		return nil, err
	}
	return slices.DeleteFunc(subs.Public(), func(s *subscription.Subscription) bool {
		return s.Asset == asset.Futures || s.QualifiedChannel == wsChannelLevel3
	}), err
}

// generateLevel3Subscriptions returns the level 3 order book connection's subscriptions. The level3 channel takes a
// token, so without valid credentials it returns none, and the connection is skipped
func (e *Exchange) generateLevel3Subscriptions(ctx context.Context) (subscription.List, error) {
	if !e.Websocket.CanUseAuthenticatedEndpoints() || !e.AreCredentialsValid(ctx) {
		return subscription.List{}, nil
	}
	subs, err := e.generateSubscriptions()
	if subs == nil {
		return nil, err
	}
	return slices.DeleteFunc(subs, func(s *subscription.Subscription) bool { return s.QualifiedChannel != wsChannelLevel3 }), nil
}

// generatePrivateSubscriptions returns the private connection's subscriptions. Without valid credentials it returns
// none, so the private connection is skipped rather than failing every connection. My orders and my trades share the
// executions channel, so they make one subscription, taking the trades snapshot only for my trades
func (e *Exchange) generatePrivateSubscriptions(ctx context.Context) (subscription.List, error) {
	if !e.Websocket.CanUseAuthenticatedEndpoints() || !e.AreCredentialsValid(ctx) {
		return subscription.List{}, nil
	}
	subs, err := e.generateSubscriptions()
	if subs == nil {
		return nil, err
	}
	var executions *subscription.Subscription
	snapOrders, snapTrades := false, false
	private := subscription.List{}
	for _, s := range subs.Private() {
		if s.Asset == asset.Futures || s.QualifiedChannel == wsChannelLevel3 {
			continue
		}
		// An account channel drops the pairs templating gave one saved for an asset
		if slices.Contains(spotAccountChannels, s.QualifiedChannel) {
			s.Pairs = nil
		}
		if s.QualifiedChannel != wsChannelExecutions {
			private = append(private, s)
			continue
		}
		switch s.Channel {
		case subscription.MyOrdersChannel:
			snapOrders = true
		case subscription.MyTradesChannel:
			snapTrades = true
		}
		if executions == nil || s.Channel == subscription.MyOrdersChannel {
			executions = s
		}
	}
	if executions != nil {
		executions.Params = map[string]any{"snap_orders": snapOrders, "snap_trades": snapTrades}
		private = append(private, executions)
	}
	return private, nil
}

// subscribeForConnection subscribes a connection to subscriptions
func (e *Exchange) subscribeForConnection(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
	defer e.startSubscribing(subs)()
	return e.manageSubs(ctx, conn, wsMethodSubscribe, subs)
}

// startSubscribing records a subscribe call as the last to request its order books, which a retry of one of them waits
// for. The function it returns ends the call
func (e *Exchange) startSubscribing(subs subscription.List) (finish func()) {
	call := make(chan struct{})
	e.bookCallsMu.Lock()
	defer e.bookCallsMu.Unlock()
	if e.bookCalls == nil {
		e.bookCalls = make(map[key.PairAsset]chan struct{})
	}
	for _, s := range subs {
		if !slices.Contains(bookChannels, s.QualifiedChannel) {
			continue
		}
		for _, p := range s.Pairs {
			e.bookCalls[key.NewPairAsset(s.Asset, p)] = call
		}
	}
	return func() { close(call) }
}

// startResubscribing records a retry of an order book as the last call to request it, which the retry of a later failure
// waits for, unless the book has been requested since call. The function it returns ends the retry
func (e *Exchange) startResubscribing(p currency.Pair, a asset.Item, call chan struct{}) (finish func(), ok bool) {
	k := key.NewPairAsset(a, p)
	e.bookCallsMu.Lock()
	defer e.bookCallsMu.Unlock()
	if e.bookCalls[k] != call {
		return nil, false
	}
	retry := make(chan struct{})
	e.bookCalls[k] = retry
	return func() { close(retry) }, true
}

// lastBookCall returns the last call to request a pair's order book, as a channel closed once it returns, or nil if none
// has
func (e *Exchange) lastBookCall(p currency.Pair, a asset.Item) chan struct{} {
	e.bookCallsMu.Lock()
	defer e.bookCallsMu.Unlock()
	return e.bookCalls[key.NewPairAsset(a, p)]
}

// unsubscribeForConnection unsubscribes a connection from subscriptions
func (e *Exchange) unsubscribeForConnection(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
	return e.manageSubs(ctx, conn, wsMethodUnsubscribe, subs)
}

// wsSubscriptionRequestLimit bounds the subscriptions a request holds, each of one pair as the template makes them, as
// Kraken closes a connection sent a message over 8 KB or so without replying, which leaves each symbol 20 bytes
const wsSubscriptionRequestLimit = 400

// wsSubscriptionRequestPause spaces the requests of a change too large for one, as Kraken closes a connection changing
// its subscriptions too quickly with "Maximum subscription rate violated"
const wsSubscriptionRequestPause = 500 * time.Millisecond

// manageSubs subscribes or unsubscribes, sending one request for up to wsSubscriptionRequestLimit subscriptions that
// differ only by pair. Kraken answers each symbol of a request on its own, so each subscription succeeds or fails alone
func (e *Exchange) manageSubs(ctx context.Context, conn websocket.Connection, method string, subs subscription.List) error {
	var errs error
	for _, group := range groupSubscriptions(subs) {
		for requested := range slices.Chunk(group, wsSubscriptionRequestLimit) {
			errs = common.AppendError(errs, e.manageSubGroup(ctx, conn, method, requested))
			if len(subs) <= wsSubscriptionRequestLimit {
				continue
			}
			select {
			case <-time.After(wsSubscriptionRequestPause):
			case <-ctx.Done():
			}
		}
	}
	return errs
}

// groupSubscriptions groups subscriptions that can share a request, keeping their order
func groupSubscriptions(subs subscription.List) []subscription.List {
	var groups []subscription.List
	for _, s := range subs {
		found := false
		for i := range groups {
			g := groups[i][0]
			if g.QualifiedChannel == s.QualifiedChannel && g.Levels == s.Levels && g.Interval == s.Interval && len(s.Pairs) != 0 && len(g.Pairs) != 0 {
				groups[i] = append(groups[i], s)
				found = true
				break
			}
		}
		if !found {
			groups = append(groups, subscription.List{s})
		}
	}
	return groups
}

// manageSubGroup sends one subscribe or unsubscribe request for subscriptions that differ only by pair, and records
// each subscription whose every symbol the replies acknowledge
func (e *Exchange) manageSubGroup(ctx context.Context, conn websocket.Connection, method string, group subscription.List) error {
	params := &wsSubscriptionParams{Channel: group[0].QualifiedChannel}
	bySymbol := make(map[string]*subscription.Subscription, len(group))
	symbols := make(map[*subscription.Subscription][]string, len(group))
	for _, s := range group {
		for _, p := range s.Pairs {
			symbol := e.displaySymbol(p)
			params.Symbols = append(params.Symbols, symbol)
			bySymbol[symbol] = s
			symbols[s] = append(symbols[s], symbol)
		}
	}
	s := group[0]
	if len(params.Symbols) == 0 {
		// A request without symbols is for one subscription, which its reply answers naming none
		bySymbol[""], symbols[s] = s, []string{""}
	}
	switch params.Channel {
	case wsChannelBook, wsChannelLevel3:
		params.Depth = wsBookDepths[s.Levels]
		if params.Channel == wsChannelLevel3 {
			params.Depth = wsLevel3Depths[s.Levels]
		}
		if method == wsMethodSubscribe {
			// A snapshot can arrive before the subscriber reads its acknowledgement, so the depth it is truncated to
			// is recorded first. It stays recorded if the request fails, as another call can have subscribed to the book
			for _, sub := range group {
				for _, p := range sub.Pairs {
					e.setBookDepth(p, sub.Levels)
				}
			}
		}
	case wsChannelOHLC:
		params.Interval = uint64(time.Duration(s.Interval).Minutes())
	case wsChannelExecutions:
		if method == wsMethodSubscribe {
			if v, ok := s.Params["snap_orders"].(bool); ok {
				params.SnapOrders = &v
			}
			if v, ok := s.Params["snap_trades"].(bool); ok {
				params.SnapTrades = &v
			}
		}
	}
	// The level3 channel takes a token as private subscriptions do
	if s.Authenticated || params.Channel == wsChannelLevel3 {
		token, err := e.websocketToken(ctx, method == wsMethodSubscribe)
		if err != nil && (method == wsMethodUnsubscribe || params.Channel == wsChannelLevel3) && conn.Subscriptions().Get(s) != nil {
			// Without a token, a subscription its connection holds could never be removed, and a book being resubscribed would
			// stay unsubscribed. Neither streams an account's data, so the token held is used, whichever account it is for
			log.Warnf(log.WebsocketMgr, "%s %s request for %s takes the websocket token held: %s", e.Name, method, s, err)
			e.wsTokenMu.Lock()
			holder := e.wsToken.credentials
			e.wsTokenMu.Unlock()
			token, err = e.websocketToken(accounts.DeployCredentialsToContext(ctx, &holder), false)
		}
		if err != nil {
			return fmt.Errorf("%s %s: %w", method, group, err)
		}
		params.Token = token
	}

	expected := len(params.Symbols)
	if expected == 0 {
		expected = 1
	}
	req := &wsRequest{Method: method, Params: params, RequestID: e.MessageSequence()}
	resps, err := conn.SendMessageReturnResponses(ctx, request.Unset, req.RequestID, req, expected)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, group, err)
	}

	replies := subscriptionReplies{accepted: make(map[string]bool, len(bySymbol)), rejected: make(map[string][]string)}
	for _, raw := range resps {
		var resp wsResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			return fmt.Errorf("%s %s: %w", method, group, err)
		}
		var result wsSubscriptionResult
		if len(resp.Result) != 0 {
			if err := json.Unmarshal(resp.Result, &result); err != nil {
				return fmt.Errorf("%s %s: %w", method, group, err)
			}
		}
		symbol := cmp.Or(result.Symbol, resp.Symbol)
		sub, requested := bySymbol[symbol]
		if !requested {
			// Kraken names no symbol in some rejections, such as of a second candle interval for a symbol
			if symbol != "" || resp.Success {
				return fmt.Errorf("%w: %s", errUnexpectedSubscriptionReply, raw)
			}
			replies.unnamed = appendReasons(replies.unnamed, resp.Error)
			continue
		}
		if !resp.Success {
			replies.rejected[symbol] = appendReasons(replies.rejected[symbol], resp.Error)
			continue
		}
		// Kraken warns of deprecated fields it still sends, such as the ohlc channel's timestamp, on every subscription
		if e.Verbose {
			for _, warning := range result.Warnings {
				log.Debugf(log.WebsocketMgr, "%s %s %s: %s", e.Name, method, sub, warning)
			}
		}
		replies.accepted[symbol] = true
	}

	var errs error
	for _, sub := range group {
		if err := replies.err(symbols[sub]); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("%s %s: %w", method, sub, err))
			continue
		}
		if method == wsMethodSubscribe {
			errs = common.AppendError(errs, e.Websocket.AddSuccessfulSubscriptions(conn, sub))
			continue
		}
		e.clearBookDepths(sub)
		errs = common.AppendError(errs, e.Websocket.RemoveSubscriptions(conn, sub))
	}
	return errs
}

// subscriptionReplies holds a subscribe or unsubscribe request's replies by the symbol each names
type subscriptionReplies struct {
	accepted map[string]bool
	// rejected holds the reasons Kraken rejected each symbol with
	rejected map[string][]string
	// unnamed holds the reasons of the rejections naming no symbol, which fail the symbols no reply names
	unnamed []string
}

// err returns the error a subscription holding symbols fails with: the reasons Kraken rejected any of them with and,
// for a symbol no reply names, those of the rejections naming no symbol, or else errSubscriptionResponseMissing. A
// subscription whose every symbol Kraken accepted has none
func (r *subscriptionReplies) err(symbols []string) error {
	var reasons []string
	missing := false
	for _, symbol := range symbols {
		switch {
		case len(r.rejected[symbol]) != 0:
			reasons = appendReasons(reasons, r.rejected[symbol]...)
		case !r.accepted[symbol]:
			missing = true
		}
	}
	if missing && len(r.unnamed) != 0 {
		reasons, missing = appendReasons(reasons, r.unnamed...), false
	}
	switch {
	case len(reasons) != 0 && missing:
		return fmt.Errorf("%w, %w", &APIError{Errors: reasons}, errSubscriptionResponseMissing)
	case len(reasons) != 0:
		return &APIError{Errors: reasons}
	case missing:
		return errSubscriptionResponseMissing
	default:
		return nil
	}
}

// appendReasons appends the reasons that reasons does not hold already
func appendReasons(reasons []string, add ...string) []string {
	for _, reason := range add {
		if !slices.Contains(reasons, reason) {
			reasons = append(reasons, reason)
		}
	}
	return reasons
}

// setBookDepth records the depth a pair's order book is requested at
func (e *Exchange) setBookDepth(p currency.Pair, depth int) {
	e.bookDepthsMu.Lock()
	defer e.bookDepthsMu.Unlock()
	if e.bookDepths == nil {
		e.bookDepths = make(map[key.PairAsset]int)
	}
	e.bookDepths[key.NewPairAsset(asset.Spot, p)] = depth
}

// clearBookDepths forgets the order book depths of an order book subscription's pairs, unless another call has requested a
// book at another depth since, and the level 3 order books of a level 3 subscription's
func (e *Exchange) clearBookDepths(s *subscription.Subscription) {
	if s.QualifiedChannel != wsChannelBook && s.QualifiedChannel != wsChannelLevel3 {
		return
	}
	e.bookDepthsMu.Lock()
	for _, p := range s.Pairs {
		if k := key.NewPairAsset(asset.Spot, p); e.bookDepths[k] == s.Levels {
			delete(e.bookDepths, k)
		}
	}
	e.bookDepthsMu.Unlock()
	if s.QualifiedChannel != wsChannelLevel3 {
		return
	}
	e.level3BooksMu.Lock()
	defer e.level3BooksMu.Unlock()
	for _, p := range s.Pairs {
		delete(e.level3Books, key.NewPairAsset(asset.Spot, p))
	}
}

// bookDepth returns the depth a pair's order book was last requested at
func (e *Exchange) bookDepth(p currency.Pair) (int, bool) {
	e.bookDepthsMu.Lock()
	defer e.bookDepthsMu.Unlock()
	depth, ok := e.bookDepths[key.NewPairAsset(asset.Spot, p)]
	return depth, ok
}

// websocketToken returns the token private subscriptions and requests carry. refresh fetches a new one, which a
// subscription made on a new connection needs, as a token must be used within 15 minutes of its creation. Otherwise the
// token held for the request's account is returned, and one about to expire is replaced in the background: Kraken keeps a
// token valid for longer while a connection keeps a private subscription made with it, but the one held can be a refused
// or removed subscription's. So a request waits for a token only when its account has none that is still good, and goes
// with the expired one, which Kraken may still take, when the replacement is late
func (e *Exchange) websocketToken(ctx context.Context, refresh bool) (string, error) {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return "", err
	}
	// The token is these credentials' even if the configured ones change before it is fetched
	ctx = accounts.DeployCredentialsToContext(ctx, creds)
	if refresh {
		fetched, err := e.fetchWebsocketToken(ctx)
		if err != nil {
			return "", err
		}
		e.wsTokenMu.Lock()
		defer e.wsTokenMu.Unlock()
		if err := ctx.Err(); err != nil {
			return "", err
		}
		e.wsToken, e.wsSubscriptionToken = fetched, fetched.token
		return fetched.token, nil
	}
	e.wsTokenMu.Lock()
	now := time.Now()
	held, subscriptionToken := e.wsToken, e.wsSubscriptionToken
	owned, expired := held.token != "" && sameAPIKey(creds, &held.credentials), !now.Before(held.expires)
	var fetch *websocketTokenFetch
	if !owned || !now.Before(held.renewAt) {
		fetch = e.replaceWebsocketToken(creds)
	}
	e.wsTokenMu.Unlock()
	if fetch != nil && (!owned || expired) {
		var late <-chan time.Time
		if owned {
			wait := fetch.started.Add(wsTokenReplaceWait).Sub(now)
			if deadline, ok := ctx.Deadline(); ok {
				wait = min(wait, deadline.Sub(now)/2)
			}
			late = time.After(wait)
		}
		select {
		case <-fetch.done:
			switch {
			case fetch.err == nil:
				held, expired = fetch.fetched, false
			case !owned:
				return "", fetch.err
			}
		case <-late:
		case <-ctx.Done():
		}
		if expired {
			// A subscription's token can have arrived while the request waited
			e.wsTokenMu.Lock()
			if sameAPIKey(creds, &e.wsToken.credentials) {
				held, subscriptionToken, expired = e.wsToken, e.wsSubscriptionToken, !time.Now().Before(e.wsToken.expires)
			}
			e.wsTokenMu.Unlock()
		}
	}
	// The caller has given up on a request whose context ended while it waited, so it must not be sent
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// The last subscription's token can outlive a replacement, which no subscription keeps valid
	if expired && subscriptionToken != "" {
		return subscriptionToken, nil
	}
	return held.token, nil
}

// replaceWebsocketToken requests a token for an account to replace the one held, or returns the request for one already
// under way, unless another account's has followed it. The requests that need the token share it, so it takes its account
// from the one that starts it but not its deadline, nor whether its rate limits allow a delay. wsTokenMu must be held
func (e *Exchange) replaceWebsocketToken(creds *accounts.Credentials) *websocketTokenFetch {
	if e.wsTokenFetch != nil && sameAPIKey(creds, e.wsTokenFetch.credentials) {
		return e.wsTokenFetch
	}
	fetch := &websocketTokenFetch{credentials: creds, started: time.Now(), done: make(chan struct{})}
	e.wsTokenFetch = fetch
	replaced, owned := e.wsToken.token, sameAPIKey(creds, &e.wsToken.credentials)
	go func() {
		defer close(fetch.done)
		// The HTTP client may have no time limit, and nothing else would end a request Kraken never answers
		ctx, cancel := context.WithTimeout(accounts.DeployCredentialsToContext(context.Background(), creds), time.Minute)
		defer cancel()
		fetch.fetched, fetch.err = e.fetchWebsocketToken(ctx)
		e.wsTokenMu.Lock()
		defer e.wsTokenMu.Unlock()
		if e.wsTokenFetch == fetch {
			e.wsTokenFetch = nil
		}
		switch {
		case e.wsToken.token != replaced:
			// Another token has replaced it since, such as a new subscription's
		case fetch.err == nil && owned:
			e.wsToken = fetch.fetched
		case fetch.err == nil:
			e.wsToken, e.wsSubscriptionToken = fetch.fetched, ""
		case owned:
			e.wsToken.renewAt = time.Now().Add(wsTokenReplaceWait)
		}
	}()
	return fetch
}

// sameAPIKey reports whether two sets of credentials hold the same key and secret, and so act for the same account at
// Kraken, which knows nothing of the sub-account they name
func sameAPIKey(a, b *accounts.Credentials) bool {
	return a != nil && b != nil && a.Key == b.Key && a.Secret == b.Secret
}

// fetchWebsocketToken fetches a websocket token, which is due for replacement a minute before it expires, so that requests
// have one that is still good while the next is fetched
func (e *Exchange) fetchWebsocketToken(ctx context.Context) (heldWebsocketToken, error) {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return heldWebsocketToken{}, err
	}
	requested := time.Now()
	resp, err := e.GetWebsocketToken(ctx)
	if err != nil {
		return heldWebsocketToken{}, err
	}
	if resp.Token == "" {
		return heldWebsocketToken{}, errWebsocketTokenEmpty
	}
	expires := requested.Add(resp.ExpiresIn.Duration())
	return heldWebsocketToken{token: resp.Token, credentials: *creds, expires: expires, renewAt: expires.Add(-time.Minute)}, nil
}

// wsHandleData routes a message from either connection: replies to requests by their request ID, and channel messages
// by their channel
func (e *Exchange) wsHandleData(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	if method, err := jsonparser.GetUnsafeString(respRaw, "method"); err == nil {
		if reqID, err := jsonparser.GetInt(respRaw, "req_id"); err == nil && conn.IncomingWithData(reqID, respRaw) {
			return nil
		}
		if method == wsMethodPong {
			return nil
		}
		return fmt.Errorf("%w: %s", websocket.ErrSignatureNotMatched, respRaw)
	}
	var msg wsChannelMessage
	if err := json.Unmarshal(respRaw, &msg); err != nil {
		return err
	}
	switch msg.Channel {
	case wsChannelHeartbeat:
		return nil
	case wsChannelStatus:
		return e.wsProcessStatus(ctx, &msg)
	case wsChannelTicker:
		return e.wsProcessTicker(ctx, &msg)
	case wsChannelBook:
		return e.wsProcessBook(ctx, conn, &msg)
	case wsChannelLevel3:
		return e.wsProcessLevel3(ctx, conn, &msg)
	case wsChannelOHLC:
		return e.wsProcessCandles(ctx, &msg)
	case wsChannelTrade:
		return e.wsProcessTrades(ctx, &msg)
	case wsChannelInstrument:
		return e.wsProcessInstruments(ctx, &msg)
	case wsChannelExecutions:
		return e.wsProcessExecutions(accounts.DeployCredentialsToContext(ctx, e.wsPrivateAccount.Load()), &msg)
	case wsChannelBalances:
		return e.wsProcessBalances(e.configuredAccountContext(ctx), &msg)
	default:
		return e.Websocket.DataHandler.Send(ctx, websocket.UnhandledMessageWarning{
			Message: fmt.Sprintf("%s: %s", websocket.UnhandledMessage, respRaw),
		})
	}
}

// wsProcessStatus relays the trading engine status, returning an error when the engine is not online
func (e *Exchange) wsProcessStatus(ctx context.Context, msg *wsChannelMessage) error {
	var statuses []WebsocketStatus
	if err := json.Unmarshal(msg.Data, &statuses); err != nil {
		return err
	}
	for i := range statuses {
		// Read first, as the receiver may change the status it is given
		system := statuses[i].System
		if err := e.Websocket.DataHandler.Send(ctx, &statuses[i]); err != nil {
			return err
		}
		if system != "online" {
			return fmt.Errorf("%w: %s", errSystemNotOnline, system)
		}
	}
	return nil
}

// wsProcessTicker stores a message's tickers and relays those stored, reporting the others without holding them back
func (e *Exchange) wsProcessTicker(ctx context.Context, msg *wsChannelMessage) error {
	var tickers []WebsocketTicker
	if err := json.Unmarshal(msg.Data, &tickers); err != nil {
		return err
	}
	var errs error
	prices := make([]ticker.Price, 0, len(tickers))
	for i := range tickers {
		pair, err := e.pairFromDisplaySymbol(tickers[i].Symbol)
		if err != nil {
			errs = common.AppendError(errs, err)
			continue
		}
		// Kraken stamps each ticker, so the message's time stands in only for a ticker without one
		updated := cmp.Or(tickers[i].Timestamp, msg.Timestamp, time.Now())
		prices = append(prices, ticker.Price{
			ExchangeName:               e.Name,
			AssetType:                  asset.Spot,
			Pair:                       pair,
			Last:                       tickers[i].Last,
			Close:                      tickers[i].Last,
			High:                       tickers[i].High,
			Low:                        tickers[i].Low,
			Bid:                        tickers[i].Bid,
			BidSize:                    tickers[i].BidQuantity,
			Ask:                        tickers[i].Ask,
			AskSize:                    tickers[i].AskQuantity,
			BaseVolume:                 tickers[i].Volume,
			VolumeWeightedAveragePrice: tickers[i].VolumeWeightedAveragePrice,
			// Change is the price's change over 24 hours, so the price it changed from is the 24 hour open
			Open24Hour:          decimal.MustFromFloat(tickers[i].Last).Sub(decimal.MustFromFloat(tickers[i].Change)).InexactFloat64(),
			PercentChange24Hour: tickers[i].ChangePercentage,
			LastUpdated:         updated,
		})
	}
	processed, err := ticker.ProcessBatch(prices)
	errs = common.AppendError(errs, err)
	if len(processed) == 0 {
		return errs
	}
	return common.AppendError(errs, e.Websocket.DataHandler.Send(ctx, processed))
}

// wsProcessBook loads order book snapshots and applies updates. A book that fails its checksum, or refuses an update as
// one loaded over REST does, is resubscribed for a new snapshot
func (e *Exchange) wsProcessBook(ctx context.Context, conn websocket.Connection, msg *wsChannelMessage) error {
	var books []WebsocketBook
	if err := json.Unmarshal(msg.Data, &books); err != nil {
		return err
	}
	for i := range books {
		pair, err := e.pairFromDisplaySymbol(books[i].Symbol)
		if err != nil {
			return err
		}
		if msg.Type == wsTypeSnapshot {
			err = e.wsLoadBookSnapshot(ctx, pair, &books[i])
		} else {
			err = e.wsUpdateBook(ctx, pair, &books[i])
		}
		if errors.Is(err, errChecksumMismatch) || errors.Is(err, orderbook.ErrOrderbookInvalid) {
			e.resubscribeSpotBook(conn, wsChannelBook, pair)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *Exchange) wsLoadBookSnapshot(ctx context.Context, pair currency.Pair, book *WebsocketBook) error {
	depth, _ := e.bookDepth(pair)
	b := &orderbook.Book{
		Exchange:               e.Name,
		Pair:                   pair,
		Asset:                  asset.Spot,
		Bids:                   wsBookLevels(book.Bids),
		Asks:                   wsBookLevels(book.Asks),
		LastUpdated:            book.Timestamp,
		ValidateOrderbook:      e.ValidateOrderbook,
		MaxDepth:               depth,
		ChecksumStringRequired: true,
	}
	// A snapshot is checked before it is loaded, so one failing its checksum is neither stored nor relayed
	if checksum := bookChecksum(b); checksum != book.Checksum {
		err := fmt.Errorf("%s %w: snapshot expected %d, got %d", pair, errChecksumMismatch, book.Checksum, checksum)
		// A book that has not loaded yet has nothing to invalidate
		if invalidErr := e.Websocket.Orderbook.InvalidateOrderbook(pair, asset.Spot); !errors.Is(invalidErr, orderbook.ErrDepthNotFound) {
			err = common.AppendError(err, invalidErr)
		}
		return err
	}
	// The stored book takes each snapshot's options, as updates are truncated to its depth, and a pair can be subscribed
	// to again at another depth or move from the level3 channel, whose book allows duplicate prices
	return e.Websocket.Orderbook.LoadSnapshotWithOptions(ctx, b)
}

func (e *Exchange) wsUpdateBook(ctx context.Context, pair currency.Pair, book *WebsocketBook) error {
	// Updates to an invalid book are dropped until a new snapshot, as resubscribing brings, makes it valid again
	if _, err := e.Websocket.Orderbook.LastUpdateID(pair, asset.Spot); errors.Is(err, orderbook.ErrOrderbookInvalid) {
		return nil
	}
	bids, asks := wsBookLevels(book.Bids), wsBookLevels(book.Asks)
	// An update of a level priced 0 alone changes nothing the book holds, and the book refuses an update without levels
	if len(bids) == 0 && len(asks) == 0 {
		return nil
	}
	return e.Websocket.Orderbook.Update(ctx, &orderbook.Update{
		Pair:             pair,
		Asset:            asset.Spot,
		Bids:             bids,
		Asks:             asks,
		UpdateTime:       book.Timestamp,
		ExpectedChecksum: book.Checksum,
		GenerateChecksum: bookChecksum,
	})
}

// resubscribeSpotBook resubscribes a pair's spot order book, of the book or level3 channel
func (e *Exchange) resubscribeSpotBook(conn websocket.Connection, channel string, pair currency.Pair) {
	e.resubscribeOrderbook(conn, &subscription.Subscription{QualifiedChannel: channel, Asset: asset.Spot, Pairs: currency.Pairs{pair}})
}

// resubscribeOrderbook resubscribes the order book subscription matching s for a new snapshot. It takes the receiving
// connection's subscription, as another connection can hold one matching s, or else the manager's, as a subscription
// reaches a connection's store only after its subscriber returns, and not on every path. It resubscribes in the
// background, since the reply is read by the connection's reader, which is running this
func (e *Exchange) resubscribeOrderbook(conn websocket.Connection, s *subscription.Subscription) {
	call := e.lastBookCall(s.Pairs[0], s.Asset)
	if call == nil {
		// Without a call to request it, the book has no subscription
		return
	}
	go func() {
		// Once a subscribe call returns, the manager checks that its subscriptions are stored, and resubscribing removes one
		// until Kraken answers, so this waits for the whole call, even if the book's subscription is stored before then
		<-call
		k := bookSubscriptionKey{s}
		var sub *subscription.Subscription
		if conn != nil {
			// The manager can have dropped the subscription a connection's store holds, as when Kraken refuses to resubscribe
			// it, or hold another equal to it, as when a caller resubscribes with one, so this takes the manager's
			if own := conn.Subscriptions().Get(k); own != nil {
				sub = e.Websocket.GetSubscription(own)
			}
		}
		if sub == nil {
			sub = e.Websocket.GetSubscription(k)
		}
		if sub == nil {
			return
		}
		// A later call to request the book, such as another failure's retry, is left to bring the new snapshot
		finish, ok := e.startResubscribing(s.Pairs[0], s.Asset, call)
		if !ok {
			return
		}
		defer finish()
		err := e.Websocket.ResubscribeToChannel(context.Background(), conn, sub)
		// Unsubscribing the book meanwhile, which Kraken refuses, takes the subscription out of its connection's store, and
		// the manager closes a connection whose store is empty. The manager records a call's subscriptions there as the call
		// returns, long before Kraken has answered a retry twice
		if err == nil && conn.Subscriptions().Get(sub) == nil {
			err = conn.Subscriptions().Add(sub)
		}
		if err != nil && !errors.Is(err, subscription.ErrInStateAlready) {
			log.Errorf(log.WebsocketMgr, "%s resubscribing to the %s %s order book: %s", e.Name, s.Pairs, s.Asset, err)
		}
	}()
}

// bookSubscriptionKey matches an order book subscription by the channel it subscribed to rather than the name it was
// made with, as a subscription named by the standard channel, such as orderbook, subscribes to the same channel as one
// named by Kraken's, such as book. It also matches the subscription's asset and pairs, but not its depth, as a pair's
// book is subscribed to at one depth at a time
type bookSubscriptionKey struct {
	*subscription.Subscription
}

var _ subscription.MatchableKey = bookSubscriptionKey{}

// Match implements subscription.MatchableKey
func (k bookSubscriptionKey) Match(eachKey subscription.MatchableKey) bool {
	s := eachKey.GetSubscription()
	return s != nil && s.QualifiedChannel == k.QualifiedChannel && s.Asset == k.Asset && s.Pairs.Equal(k.Pairs)
}

// GetSubscription implements subscription.MatchableKey
func (k bookSubscriptionKey) GetSubscription() *subscription.Subscription {
	return k.Subscription
}

// wsProcessLevel3 loads level 3 order book snapshots and applies updates, checking each against its checksum, and
// relays them with their order IDs, which the stored book cannot hold. A book that fails its checksum, or whose update
// names an order it does not hold, is resubscribed for a new snapshot
func (e *Exchange) wsProcessLevel3(ctx context.Context, conn websocket.Connection, msg *wsChannelMessage) error {
	var books []WebsocketLevel3Book
	if err := json.Unmarshal(msg.Data, &books); err != nil {
		return err
	}
	for i := range books {
		pair, err := e.pairFromDisplaySymbol(books[i].Symbol)
		if err != nil {
			return err
		}
		if err := e.wsLevel3Book(ctx, pair, msg.Type == wsTypeSnapshot, &books[i]); err != nil {
			if errors.Is(err, errChecksumMismatch) || errors.Is(err, errLevel3OutOfSync) {
				e.resubscribeSpotBook(conn, wsChannelLevel3, pair)
			}
			return err
		}
		if err := e.Websocket.DataHandler.Send(ctx, &books[i]); err != nil {
			return err
		}
	}
	return nil
}

// wsLevel3Book applies a level 3 snapshot or update to a pair's book, then loads the whole book, as a book whose levels
// are orders cannot be updated by price
func (e *Exchange) wsLevel3Book(ctx context.Context, pair currency.Pair, snapshot bool, book *WebsocketLevel3Book) error {
	depth, _ := e.bookDepth(pair)
	k := key.NewPairAsset(asset.Spot, pair)
	e.level3BooksMu.Lock()
	b, ok := e.level3Books[k]
	var err error
	switch {
	case snapshot:
		if e.level3Books == nil {
			e.level3Books = make(map[key.PairAsset]*level3Book)
		}
		b = &level3Book{bids: slices.Clone(book.Bids), asks: slices.Clone(book.Asks)}
		e.level3Books[k] = b
	case !ok:
		err = fmt.Errorf("%s %w: update before a snapshot", pair, errLevel3OutOfSync)
	default:
		err = b.apply(book, depth)
	}
	if err == nil {
		if checksum := b.checksum(); checksum != book.Checksum {
			err = fmt.Errorf("%s %w: expected %d, got %d", pair, errChecksumMismatch, book.Checksum, checksum)
		}
	}
	var bids, asks orderbook.Levels
	if err == nil {
		bids, asks = level3Levels(b.bids), level3Levels(b.asks)
	} else {
		delete(e.level3Books, k)
	}
	e.level3BooksMu.Unlock()
	if err != nil {
		// A book that has not loaded yet has nothing to invalidate
		if invalidErr := e.Websocket.Orderbook.InvalidateOrderbook(pair, asset.Spot); !errors.Is(invalidErr, orderbook.ErrDepthNotFound) {
			err = common.AppendError(err, invalidErr)
		}
		return err
	}
	lastUpdated := book.Timestamp
	if lastUpdated.IsZero() {
		// Kraken documents a timestamp on every message, but its examples carry none, and an order's timestamp is when
		// it was placed, not when it changed
		lastUpdated = time.Now()
	}
	// The stored book takes each snapshot's options, as the book channel may have loaded it at a depth and without
	// duplicate prices
	return e.Websocket.Orderbook.LoadSnapshotWithOptions(ctx, &orderbook.Book{
		Exchange:               e.Name,
		Pair:                   pair,
		Asset:                  asset.Spot,
		Bids:                   bids,
		Asks:                   asks,
		LastUpdated:            lastUpdated,
		PriceDuplication:       true,
		ValidateOrderbook:      e.ValidateOrderbook,
		ChecksumStringRequired: true,
	})
}

// level3Book is a level 3 order book: the orders of each side in the order they queue, from the best price
type level3Book struct {
	bids, asks []WebsocketLevel3Order
}

// apply applies an update's events to each side, then truncates each to depth price levels, as Kraken sends no event
// for the orders of a level leaving the subscribed depth
func (b *level3Book) apply(update *WebsocketLevel3Book, depth int) error {
	var err error
	if b.bids, err = applyLevel3Events(b.bids, update.Bids, func(price, other float64) bool { return price > other }); err != nil {
		return err
	}
	if b.asks, err = applyLevel3Events(b.asks, update.Asks, func(price, other float64) bool { return price < other }); err != nil {
		return err
	}
	b.bids, b.asks = truncateLevel3(b.bids, depth), truncateLevel3(b.asks, depth)
	return nil
}

// applyLevel3Events applies a side's events to its orders. An added order queues behind the orders at its price, and a
// modified order keeps its place unless its price changes
func applyLevel3Events(orders, events []WebsocketLevel3Order, better func(price, other float64) bool) ([]WebsocketLevel3Order, error) {
	for i := range events {
		o := events[i]
		o.Event = ""
		j := slices.IndexFunc(orders, func(held WebsocketLevel3Order) bool { return held.OrderID == o.OrderID })
		switch events[i].Event {
		case "add":
			if j != -1 {
				return nil, fmt.Errorf("%w: order %s added twice", errLevel3OutOfSync, o.OrderID)
			}
			orders = insertLevel3Order(orders, &o, better)
		case "modify":
			if j == -1 {
				return nil, fmt.Errorf("%w: order %s modified but not held", errLevel3OutOfSync, o.OrderID)
			}
			if orders[j].LimitPrice.Float64() == o.LimitPrice.Float64() {
				orders[j] = o
				continue
			}
			orders = insertLevel3Order(slices.Delete(orders, j, j+1), &o, better)
		case "delete":
			if j == -1 {
				return nil, fmt.Errorf("%w: order %s deleted but not held", errLevel3OutOfSync, o.OrderID)
			}
			orders = slices.Delete(orders, j, j+1)
		default:
			return nil, fmt.Errorf("%w: unknown event %q", errLevel3OutOfSync, events[i].Event)
		}
	}
	return orders, nil
}

// insertLevel3Order inserts an order behind the orders at its price and those at better prices
func insertLevel3Order(orders []WebsocketLevel3Order, o *WebsocketLevel3Order, better func(price, other float64) bool) []WebsocketLevel3Order {
	price := o.LimitPrice.Float64()
	i := slices.IndexFunc(orders, func(held WebsocketLevel3Order) bool { return better(price, held.LimitPrice.Float64()) })
	if i == -1 {
		return append(orders, *o)
	}
	return slices.Insert(orders, i, *o)
}

// truncateLevel3 keeps the orders of a side's first depth price levels, keeping every order when depth is zero
func truncateLevel3(orders []WebsocketLevel3Order, depth int) []WebsocketLevel3Order {
	if depth <= 0 {
		return orders
	}
	levels := 0
	for i := range orders {
		if i == 0 || orders[i].LimitPrice.Float64() != orders[i-1].LimitPrice.Float64() {
			levels++
			if levels > depth {
				return orders[:i]
			}
		}
	}
	return orders
}

// checksum returns the CRC32 of the orders of the book's top 10 ask price levels from the lowest and top 10 bid price
// levels from the highest, each order written as its price and quantity without their decimal points and leading zeros
func (b *level3Book) checksum() uint32 {
	var s strings.Builder
	for _, orders := range [][]WebsocketLevel3Order{truncateLevel3(b.asks, 10), truncateLevel3(b.bids, 10)} {
		for i := range orders {
			s.WriteString(checksumDigits(orders[i].LimitPrice.String()))
			s.WriteString(checksumDigits(orders[i].Quantity.String()))
		}
	}
	return crc32.ChecksumIEEE([]byte(s.String()))
}

// level3Levels converts a side's orders to order book levels, one for each order, keeping the digits Kraken sent. An
// order priced 0 is left out for the reason wsBookLevels leaves out such a level
func level3Levels(orders []WebsocketLevel3Order) orderbook.Levels {
	l := make(orderbook.Levels, 0, len(orders))
	for i := range orders {
		l = appendBookLevel(l, orders[i].LimitPrice, orders[i].Quantity)
	}
	return l
}

// wsBookLevels converts order book levels, keeping the digits Kraken sent for the checksum. A level priced 0, as an order
// resting below the pair's precision arrives, is left out, as an order book refuses such a level
func wsBookLevels(levels []WebsocketBookLevel) orderbook.Levels {
	l := make(orderbook.Levels, 0, len(levels))
	for i := range levels {
		l = appendBookLevel(l, levels[i].Price, levels[i].Quantity)
	}
	return l
}

// appendBookLevel appends a level with the digits Kraken sent, unless it is priced 0
func appendBookLevel(l orderbook.Levels, price, quantity types.PreciseNumber) orderbook.Levels {
	if price.Float64() == 0 {
		return l
	}
	return append(l, orderbook.Level{
		Price:     price.Float64(),
		StrPrice:  price.String(),
		Amount:    quantity.Float64(),
		StrAmount: quantity.String(),
	})
}

// bookChecksum returns the CRC32 of a book's top 10 asks from the lowest and top 10 bids from the highest, each level
// written as its price and quantity without their decimal points and leading zeros
func bookChecksum(b *orderbook.Book) uint32 {
	var s strings.Builder
	for i := 0; i < 10 && i < len(b.Asks); i++ {
		s.WriteString(checksumDigits(b.Asks[i].StrPrice))
		s.WriteString(checksumDigits(b.Asks[i].StrAmount))
	}
	for i := 0; i < 10 && i < len(b.Bids); i++ {
		s.WriteString(checksumDigits(b.Bids[i].StrPrice))
		s.WriteString(checksumDigits(b.Bids[i].StrAmount))
	}
	return crc32.ChecksumIEEE([]byte(s.String()))
}

// checksumDigits removes a number's decimal point and leading zeros
func checksumDigits(n string) string {
	return strings.TrimLeft(strings.Replace(n, ".", "", 1), "0")
}

// wsProcessCandles relays candles, marking those whose interval had not ended when the message was sent as partial
func (e *Exchange) wsProcessCandles(ctx context.Context, msg *wsChannelMessage) error {
	var candles []WebsocketCandle
	if err := json.Unmarshal(msg.Data, &candles); err != nil {
		return err
	}
	for i := range candles {
		pair, err := e.pairFromDisplaySymbol(candles[i].Symbol)
		if err != nil {
			return err
		}
		interval, err := intervalFromMinutes(candles[i].IntervalMinutes)
		if err != nil {
			return err
		}
		candle := kline.Candle{
			Time:        candles[i].IntervalBegin,
			Open:        candles[i].Open,
			High:        candles[i].High,
			Low:         candles[i].Low,
			Close:       candles[i].Close,
			Volume:      candles[i].Volume,
			QuoteVolume: decimal.MustFromFloat(candles[i].Volume).Mul(decimal.MustFromFloat(candles[i].VolumeWeightedAveragePrice)).InexactFloat64(),
		}
		if candles[i].IntervalBegin.Add(interval.Duration()).After(msg.Timestamp) {
			candle.ValidationIssues = kline.PartialCandle
		}
		if err := e.Websocket.DataHandler.Send(ctx, kline.Item{
			Exchange: e.Name,
			Pair:     pair,
			Asset:    asset.Spot,
			Interval: interval,
			Candles:  []kline.Candle{candle},
		}); err != nil {
			return err
		}
	}
	return nil
}

// wsProcessTrades relays and saves public trades, as the trade feed and trade saving settings ask
func (e *Exchange) wsProcessTrades(_ context.Context, msg *wsChannelMessage) error {
	saveTradeData := e.IsSaveTradeDataEnabled()
	if !saveTradeData && !e.IsTradeFeedEnabled() {
		return nil
	}
	var wsTrades []WebsocketTrade
	if err := json.Unmarshal(msg.Data, &wsTrades); err != nil {
		return err
	}
	trades := make([]trade.Data, len(wsTrades))
	for i := range wsTrades {
		pair, err := e.pairFromDisplaySymbol(wsTrades[i].Symbol)
		if err != nil {
			return err
		}
		side, err := order.StringToOrderSide(wsTrades[i].Side)
		if err != nil {
			return err
		}
		trades[i] = trade.Data{
			Exchange:     e.Name,
			CurrencyPair: pair,
			AssetType:    asset.Spot,
			TID:          formatTradeID(wsTrades[i].TradeID),
			Side:         side,
			Price:        wsTrades[i].Price,
			Amount:       wsTrades[i].Quantity,
			Timestamp:    wsTrades[i].Timestamp,
		}
	}
	return e.Websocket.Trade.Update(saveTradeData, trades...)
}

// wsProcessInstruments relays the instrument channel's reference data
func (e *Exchange) wsProcessInstruments(ctx context.Context, msg *wsChannelMessage) error {
	var instruments WebsocketInstruments
	if err := json.Unmarshal(msg.Data, &instruments); err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, &instruments)
}

// wsProcessExecutions relays order updates, with a trade event's fill as the order's trade, and the fills themselves
// when the fills feed is enabled. An order that finishes after fills, or is cancelled or expires without a report of
// how much of it filled, is then read over REST for its totals, as is one that a snapshot lists by its fills alone. An
// update that cannot be converted or relayed does not hold back the others, and is reported once the message is processed
func (e *Exchange) wsProcessExecutions(ctx context.Context, msg *wsChannelMessage) error {
	var executions []WebsocketExecution
	if err := json.Unmarshal(msg.Data, &executions); err != nil {
		return err
	}
	// listedOrders holds the orders a snapshot lists by themselves besides their fills, as it does those still open, and
	// whether each is reduce-only
	listedOrders := make(map[string]bool)
	if msg.Type == wsTypeSnapshot {
		e.keepSpotFees(executions)
		// An order's fee is known once all its fills are counted, so a snapshot's are counted before any report is relayed
		for i := range executions {
			if d, err := e.executionOrderDetail(&executions[i]); err == nil {
				e.addSpotFees(&executions[i], d, true)
				if executions[i].ExecutionType != "trade" {
					listedOrders[executions[i].OrderID] = d.ReduceOnly
				}
			}
		}
	}
	var errs error
	var fills []fill.Data
	var toRead []string
	for i := range executions {
		d, err := e.executionOrderDetail(&executions[i])
		if err != nil {
			errs = common.AppendError(errs, err)
			continue
		}
		e.addSpotFees(&executions[i], d, msg.Type == wsTypeSnapshot)
		isFill := executions[i].ExecutionType == "trade"
		snapshotFill := isFill && msg.Type == wsTypeSnapshot
		reduceOnly, listed := listedOrders[executions[i].OrderID]
		// A snapshot's fill can be older than the end of its order, or than the order as the snapshot lists it, so its update
		// holds only what does not change over an order's life, its trade and the order's fee. The order store takes whether an
		// order is reduce-only from its first update alone, which this can be
		if snapshotFill && (listed || e.finishedSpotOrders.Contains(executions[i].OrderID)) {
			d = &order.Detail{
				Exchange: d.Exchange, AssetType: d.AssetType, OrderID: d.OrderID, ClientOrderID: d.ClientOrderID, Pair: d.Pair,
				Side: d.Side, ReduceOnly: d.ReduceOnly || reduceOnly, Fee: d.Fee, FeeAsset: d.FeeAsset, Trades: d.Trades,
			}
		}
		// The fill is built before the order is relayed, as the receiver may change the order it is given
		if isFill && e.IsFillsFeedEnabled() {
			fills = append(fills, fill.Data{
				ID:            executions[i].ExecutionID,
				Timestamp:     executions[i].Timestamp,
				Exchange:      e.Name,
				AssetType:     asset.Spot,
				CurrencyPair:  d.Pair,
				Side:          d.Side,
				OrderID:       executions[i].OrderID,
				ClientOrderID: executions[i].ClientOrderID,
				TradeID:       formatTradeID(executions[i].TradeID),
				Price:         executions[i].LastPrice,
				Amount:        executions[i].LastQuantity,
			})
		}
		errs = common.AppendError(errs, e.Websocket.DataHandler.Send(ctx, d))
		// A finished order is read even when its update was not relayed, as the read relays it again
		if (!isFill || !listed) && e.finishSpotOrder(&executions[i], snapshotFill) {
			toRead = append(toRead, executions[i].OrderID)
		}
	}
	// The read starts once every report is relayed, or an older fill could follow what the read finds of its order
	e.refreshSpotOrders(ctx, toRead...)
	return common.AppendError(errs, e.Websocket.Fills.Update(fills...))
}

// spotOrderFees holds the quantity of the fills reported of a spot order, their fees in the quote currency, their
// execution IDs, as a snapshot can repeat a fill, and the most the order is reported to have executed from the last
// snapshot on
type spotOrderFees struct {
	quantity, fees decimal.Decimal
	executions     common.Seen[string]
	executed       float64
}

// addSpotFees adds the fees of an execution report's fill to its order's, once for each fill, and sets the order's fee
// once the fills reported are all it is reported to have executed. Kraken reports an order's own fee in its quote
// currency over REST alone, where reading a finished order takes a permission the API key may lack
func (e *Exchange) addSpotFees(x *WebsocketExecution, d *order.Detail, snapshot bool) {
	e.spotFeesMu.Lock()
	defer e.spotFeesMu.Unlock()
	total, ok := e.spotFees[x.OrderID]
	if !ok {
		total.executions = make(common.Seen[string])
	}
	if len(d.Trades) != 0 && !total.executions.CheckAndRecord(x.ExecutionID) {
		t := &d.Trades[0]
		quantity, fee := decimal.MustFromFloat(t.Amount), decimal.MustFromFloat(t.Fee)
		switch {
		case len(x.Fees) == 0, len(x.Fees) == 1 && t.FeeAsset == d.Pair.Quote.String():
		case len(x.Fees) == 1 && t.FeeAsset == d.Pair.Base.String():
			fee = fee.Mul(decimal.MustFromFloat(t.Price))
		default:
			// A fee in another asset, such as fee credits, leaves the order's to REST
			quantity, fee = decimal.Zero, decimal.Zero
		}
		total.quantity, total.fees = total.quantity.Add(quantity), total.fees.Add(fee)
	}
	// A fill in a snapshot can leave out what its order has executed, which the snapshot's report of an open order gives
	total.executed = max(total.executed, x.CumulativeQuantity)
	if total.executed == 0 && len(total.executions) == 0 {
		return
	}
	// A float64 can round the last digit of a quantity of over 15 digits
	if math.Abs(total.quantity.InexactFloat64()-total.executed) <= total.executed*1e-15 {
		d.Fee = total.fees.InexactFloat64()
	}
	// A fill in a snapshot can read as its order's last while the order is open
	if !snapshot && spotExecutionFinishedAfterFills(x) {
		delete(e.spotFees, x.OrderID)
		return
	}
	if e.spotFees == nil {
		e.spotFees = make(map[string]spotOrderFees)
	}
	e.spotFees[x.OrderID] = total
}

// keepSpotFees keeps only the fees of the orders a snapshot lists, as any other can have finished without a report. What
// each has executed is left to the snapshot's reports, as fills can have been missed before it
func (e *Exchange) keepSpotFees(snapshot []WebsocketExecution) {
	listed := make(map[string]bool, len(snapshot))
	for i := range snapshot {
		listed[snapshot[i].OrderID] = true
	}
	e.spotFeesMu.Lock()
	defer e.spotFeesMu.Unlock()
	for id, total := range e.spotFees {
		if !listed[id] {
			delete(e.spotFees, id)
			continue
		}
		total.executed = 0
		e.spotFees[id] = total
	}
}

// spotOrderReadRetention is how long a finished spot order read is remembered, so that an order the executions channel
// reports finished more than once, such as by its last fill and by its filled event, is read once. An order whose
// read is given up on is not remembered, so a later report of it finishing reads it again
const spotOrderReadRetention = time.Minute

// finishedSpotOrdersCapacity is how many finished spot orders are remembered, as a snapshot lists the latest 50 fills and
// orders cancelled over REST are remembered whether any of them filled or not
const finishedSpotOrdersCapacity = 1000

// finishSpotOrder remembers an order an execution report says finished after fills, and reports whether to read the order
// over REST for its totals. Execution reports carry each fill's fee but not the order's, which the order store takes from
// an order's fee alone, and the store stops polling an order once it has finished, so the order's fee is otherwise stored
// only when addSpotFees has seen all its fills. An order that a snapshot lists by its fills alone is read whatever status
// they give, as the snapshot lists each open order by itself, unless the websocket is subscribed to fills alone
func (e *Exchange) finishSpotOrder(x *WebsocketExecution, fillsAlone bool) bool {
	if x.OrderID == "" {
		return false
	}
	finished := spotExecutionFinishedAfterFills(x)
	if finished {
		e.finishedSpotOrders.Add(x.OrderID, nil)
	}
	return finished || fillsAlone
}

// refreshSpotOrders has finished spot orders read for the account ctx's requests are signed for
func (e *Exchange) refreshSpotOrders(ctx context.Context, orderIDs ...string) {
	if len(orderIDs) == 0 {
		return
	}
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		log.Errorf(log.WebsocketMgr, "%s reading finished spot orders %s failed: %v", e.Name, orderIDs, err)
		return
	}
	e.spotOrders.refresh(ctx, creds, e.readFinishedSpotOrders, orderIDs...)
}

// spotExecutionFinishedAfterFills reports whether an execution report says its order finished with some or all of it
// filled. A cancellation or expiry report that leaves out the executed quantity is taken as one, as it does not say
// that nothing filled
func spotExecutionFinishedAfterFills(x *WebsocketExecution) bool {
	switch {
	case x.ExecutionType == "filled", x.OrderStatus == "filled":
		return true
	case x.ExecutionType == "canceled", x.ExecutionType == "expired", x.OrderStatus == "canceled", x.OrderStatus == "expired":
		return x.CumulativeQuantity > 0 || !x.CumulativeQuantityReported
	default:
		return false
	}
}

// readFinishedSpotOrders reads finished spot orders over REST and relays each with the totals Kraken reports for it,
// asking for an order again while REST still reports it open or leaves it out, as REST can lag the websocket, or when
// its read or relay fails, unless the API key may not read it
func (e *Exchange) readFinishedSpotOrders(ctx context.Context, orderIDs []string) []string {
	var unsettled []string
	pairOf := e.spotOrderPairs(ctx, nil)
	for chunk := range slices.Chunk(orderIDs, 50) {
		orders, err := e.queryFinishedSpotOrders(ctx, chunk)
		if err != nil {
			log.Errorf(log.WebsocketMgr, "%s reading finished spot orders %s failed: %v", e.Name, chunk, err)
			// An API key without the permission is refused every time
			if !errors.Is(err, errPermissionDenied) {
				unsettled = append(unsettled, chunk...)
			}
			continue
		}
		for _, id := range chunk {
			info, ok := orders[id]
			if !ok || info.Status != "closed" && info.Status != "canceled" && info.Status != "expired" {
				unsettled = append(unsettled, id)
				continue
			}
			e.finishedSpotOrders.Add(id, nil)
			d, err := e.spotOrderDetail(id, &info, pairOf)
			if err != nil {
				log.Errorf(log.WebsocketMgr, "%s finished spot order %s: %v", e.Name, id, err)
				if errors.Is(err, errReadingAssetPairs) {
					unsettled = append(unsettled, id)
				}
				continue
			}
			if err := e.Websocket.DataHandler.Send(ctx, d); err != nil {
				log.Errorf(log.WebsocketMgr, "%s relaying finished spot order %s: %v", e.Name, id, err)
				unsettled = append(unsettled, id)
			}
		}
	}
	return unsettled
}

// queryFinishedSpotOrders reads finished spot orders with their account's key. When Kraken refuses it, or the request
// itself fails, they are read with the key configured now, if it is another, as it can have replaced theirs. A key
// Kraken calls invalid is not sent again unless it is the configured one, as repeating one can block the IP address.
// When the second read fails too, or finds none, the error wraps neither failure, as either key may yet read them
func (e *Exchange) queryFinishedSpotOrders(ctx context.Context, orderIDs []string) (map[string]OrderInfoResponse, error) {
	req := &QueryOrdersRequest{OrderIDs: orderIDs}
	used, err := e.GetCredentials(ctx)
	if err != nil || sameAPIKey(used, e.GetDefaultCredentials()) {
		return e.QueryOrdersInfo(ctx, req)
	}
	failed := e.wsInvalidKey.Load()
	if failed == nil || !sameAPIKey(used, failed.credentials) {
		orders, err := e.QueryOrdersInfo(ctx, req)
		if !errors.Is(err, request.ErrAuthRequestFailed) {
			return orders, err
		}
		failed = &invalidAPIKey{credentials: used, err: err}
		var refusal *APIError
		if errors.As(err, &refusal) && slices.Contains(refusal.Errors, "EAPI:Invalid key") {
			e.wsInvalidKey.Store(failed)
		}
	}
	configured := e.configuredAccountContext(ctx)
	if current, err := e.GetCredentials(configured); err != nil || sameAPIKey(used, current) {
		return nil, failed.err
	}
	orders, err := e.QueryOrdersInfo(configured, req)
	if err == nil && len(orders) == 0 {
		err = order.ErrOrderNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("their account's key: %s, the configured key: %s", failed.err.Error(), err.Error())
	}
	return orders, nil
}

// executionOrderDetail converts an execution report to an order update. Kraken sends only the changed fields on most
// events, so unset fields are left zero for the order store to keep what it holds
func (e *Exchange) executionOrderDetail(x *WebsocketExecution) (*order.Detail, error) {
	d := &order.Detail{
		Exchange:             e.Name,
		AssetType:            asset.Spot,
		OrderID:              x.OrderID,
		ClientOrderID:        x.ClientOrderID,
		Amount:               x.OrderQuantity,
		ExecutedAmount:       x.CumulativeQuantity,
		AverageExecutedPrice: x.AveragePrice,
		Cost:                 x.CumulativeCost,
		LastUpdated:          x.Timestamp,
		ReduceOnly:           x.ReduceOnly,
		TriggerPrice:         x.Triggers.Price,
	}
	// An entry giving the order's quantity, such as a snapshot entry or a new order's, says what remains of it when it
	// gives an executed quantity above zero, or when nothing can have executed yet
	if x.OrderQuantity > 0 && (x.CumulativeQuantity > 0 || x.OrderStatus == "pending_new" || x.OrderStatus == "new") {
		d.RemainingAmount = decimal.MustFromFloat(x.OrderQuantity).Sub(decimal.MustFromFloat(x.CumulativeQuantity)).InexactFloat64()
	}
	// A relative trigger's price is its offset from the reference price, so the trigger price is the one it works out to
	if x.Triggers.PriceType == "pct" || x.Triggers.PriceType == "quote" {
		d.TriggerPrice = x.Triggers.ActualPrice
	}
	if x.Symbol != "" {
		pair, err := e.pairFromDisplaySymbol(x.Symbol)
		if err != nil {
			return nil, err
		}
		// An order's fee is kept in the quote currency, as REST reports it
		d.Pair, d.FeeAsset = pair, pair.Quote
	}
	if x.Side != "" {
		side, err := order.StringToOrderSide(x.Side)
		if err != nil {
			return nil, err
		}
		d.Side = side
	}
	if x.OrderType != "" {
		orderType, err := orderTypeFromString(x.OrderType)
		if err != nil {
			return nil, err
		}
		d.Type = orderType
	}
	if x.OrderStatus != "" {
		status, err := orderStatusFromString(x.OrderStatus)
		if err != nil {
			return nil, err
		}
		// A cancellation after fills is partly filled, as REST reports it
		if status == order.Cancelled && x.CumulativeQuantity > 0 {
			status = order.PartiallyFilledCancelled
		}
		d.Status = status
	}
	if x.TimeInForce != "" {
		tif, err := timeInForceFromString(x.TimeInForce)
		if err != nil {
			return nil, err
		}
		d.TimeInForce = tif
	}
	if x.PostOnly {
		d.TimeInForce |= order.PostOnly
	}
	// A relative limit price is an offset rather than the price the order holds
	if x.LimitPrice != 0 && x.LimitPriceType != "pct" && x.LimitPriceType != "quote" {
		d.Price = x.LimitPrice
	}
	if x.ExecutionType == "pending_new" {
		d.Date = x.Timestamp
	}
	if x.ExecutionType == "trade" {
		// A trade event's fees are its own rather than the order's total, which addSpotFees adds up, and which is read
		// over REST once the order finishes
		t := order.TradeHistory{
			TID:       x.ExecutionID,
			Price:     x.LastPrice,
			Amount:    x.LastQuantity,
			Exchange:  e.Name,
			Type:      d.Type,
			Side:      d.Side,
			IsMaker:   x.LiquidityIndicator == "m",
			Timestamp: x.Timestamp,
			Total:     x.Cost,
		}
		for i := range x.Fees {
			t.Fee += x.Fees[i].Quantity
			t.FeeAsset = x.Fees[i].Asset
			if alt, ok := e.assetNames.alternativeName(t.FeeAsset); ok {
				t.FeeAsset = alt
			}
		}
		d.Trades = []order.TradeHistory{t}
	}
	return d, nil
}

// spotBalancesRefreshKey is the key of the spot balances refresh, which reads every spot balance at once
const spotBalancesRefreshKey = "spot balances"

// wsProcessBalances relays a balances snapshot's balances or an update's ledger entries, and refreshes the stored spot
// balances over REST. Kraken's balances carry neither the amount on hold nor the credit it counts as available, and an
// update's balance can span wallets other than spot, so the balances stored are Get Extended Balance's, stored whole so
// that a currency it no longer lists is removed
func (e *Exchange) wsProcessBalances(ctx context.Context, msg *wsChannelMessage) error {
	var payload any
	if msg.Type == wsTypeSnapshot {
		var balances []WebsocketBalance
		if err := json.Unmarshal(msg.Data, &balances); err != nil {
			return err
		}
		payload = balances
	} else {
		var entries []WebsocketLedgerEntry
		if err := json.Unmarshal(msg.Data, &entries); err != nil {
			return err
		}
		payload = entries
		// REST can lag the ledger entry, so the refresh it starts reads the balances once more
		e.spotBalancesLedgerUpdates.Add(1)
	}
	e.spotBalances.refresh(ctx, e.refreshSpotBalances, spotBalancesRefreshKey)
	return e.Websocket.DataHandler.Send(ctx, payload)
}

/*
One subscription for each pair, because:
  - Kraken acknowledges each pair of a request on its own
  - resubscribing a book needs subscriptions that match its acknowledgements
  - FlushChannels and GetChannelDiff would otherwise resubscribe existing subscriptions

A futures feed without products is subscribed to once.
*/
const subTplText = `
{{- if $.S.Asset -}}
	{{ range $asset, $pairs := $.AssetPairs }}
		{{- if perPair $.S $asset -}}
			{{- range $p := $pairs  -}}
				{{- channelName $.S $asset }}
				{{- $.PairSeparator }}
			{{- end -}}
		{{- else -}}
			{{- channelName $.S $asset }}
		{{- end -}}
		{{ $.AssetSeparator }}
	{{- end -}}
{{- else -}}
	{{- channelName $.S $.S.Asset }}
{{- end }}
`

// intervalFromMinutes returns the candle interval Kraken names by its minutes
func intervalFromMinutes(minutes uint64) (kline.Interval, error) {
	for _, i := range spotIntervals {
		if i.Duration().Minutes() == float64(minutes) {
			return i, nil
		}
	}
	return 0, fmt.Errorf("%w: %d minutes", kline.ErrUnsupportedInterval, minutes)
}

// channelName converts a standard channel name to an asset's channel: a websocket v2 channel, or a futures feed
func channelName(s *subscription.Subscription, a asset.Item) string {
	names := channelNames
	if a == asset.Futures {
		names = futuresChannelNames
	}
	if n, ok := names[s.Channel]; ok {
		return n
	}
	return s.Channel
}

// perPair reports whether a subscription is made for each pair: any but an account channel or a futures feed without
// products
func perPair(s *subscription.Subscription, a asset.Item) bool {
	if a == asset.Futures {
		return slices.Contains(futuresProductFeeds, channelName(s, a))
	}
	return !slices.Contains(spotAccountChannels, channelName(s, a))
}

// formatTradeID formats a numeric trade ID
func formatTradeID(id uint64) string {
	return strconv.FormatUint(id, 10)
}
