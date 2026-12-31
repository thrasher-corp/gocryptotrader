package bitfinex

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"text/template"
	"time"

	"github.com/Masterminds/sprig/v3"
	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/nonce"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/log"
)

const (
	// wsMaxChannelsPerConnection is how many channels a public connection subscribes to, five fewer than the 30 Bitfinex
	// allows, leaving room for channels a connection still carries while Bitfinex unsubscribes them
	wsMaxChannelsPerConnection = 25
	// wsConfFlags asks Bitfinex to append its time to every event and to send order book checksums
	wsConfFlags = wsFlagTimestamp | wsFlagChecksum
	// wsFlagTimestamp appends the time Bitfinex sent an event to it
	wsFlagTimestamp = 1 << 15
	// wsFlagChecksum sends checksums of each order book's top 25 levels
	wsFlagChecksum = 1 << 17

	// wsPublicConnection and wsAccountConnection filter the public connections, which carry the market data
	// subscriptions, from the account connection, which authenticates and receives the account's events
	wsPublicConnection  = "public"
	wsAccountConnection = "account"

	// wsAccountChannelID is the channel the account's events arrive on once the connection authenticates
	wsAccountChannelID = 0

	// wsAuthNonceAttempts is how many times authentication is tried while Bitfinex refuses its nonce
	wsAuthNonceAttempts = 3

	// wsAccountRetryDelay is how long a failed account connection waits to be tried again, twice the 15 seconds Bitfinex
	// limits a client for that opens account connections too quickly
	wsAccountRetryDelay = 30 * time.Second

	// wsRenewRetryDelay is how long a channel's renewal waits before its first retry, doubling to wsRenewMaxRetryDelay
	wsRenewRetryDelay    = time.Second
	wsRenewMaxRetryDelay = time.Minute

	wsInfoServerRestart    = 20051
	wsInfoMaintenanceStart = 20060
	wsInfoMaintenanceEnd   = 20061

	wsBookChannel    = "book"
	wsTickerChannel  = "ticker"
	wsTradesChannel  = "trades"
	wsCandlesChannel = "candles"
	// wsStatusChannel streams a derivative pair's status, with its funding, mark price and open interest
	wsStatusChannel = "status"

	// CandlesPeriodKey configures the Candles aggregated period for MarginFunding in subscription.Subscription.Params
	CandlesPeriodKey = "_period"
)

var (
	errWebsocketMalformedFrame   = errors.New("malformed websocket frame")
	errWebsocketEventFailed      = errors.New("websocket event failed")
	errWebsocketChannelUnknown   = errors.New("websocket channel unknown")
	errWebsocketAuthentication   = errors.New("websocket authentication failed")
	errWebsocketUnsubscribe      = errors.New("websocket unsubscribe failed")
	errWebsocketChannelDropped   = errors.New("websocket channel unsubscribed during its renewal")
	errWebsocketChannelAwaited   = errors.New("websocket channel awaits its subscription's confirmation")
	errWebsocketChannelRenewed   = errors.New("websocket channel already renewed")
	errWebsocketBookNotUpdated   = errors.New("the websocket no longer keeps the order book current")
	errSubscriptionParamReserved = errors.New("subscription parameter is reserved")
	errSubscriptionNotSinglePair = errors.New("subscription must have exactly one pair")
	errSubscriptionRequestEmpty  = errors.New("subscription request is empty")
	errStatusChannelAsset        = errors.New("status channel streams derivative pairs only")
)

var defaultSubscriptions = subscription.List{
	{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.All},
	{Enabled: true, Channel: subscription.AllTradesChannel, Asset: asset.All},
	{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Interval: kline.OneMin},
	{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Margin, Interval: kline.OneMin},
	{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.MarginFunding, Interval: kline.OneMin, Params: map[string]any{CandlesPeriodKey: "p30"}},
	{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.USDTMarginedFutures, Interval: kline.OneMin},
	{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.CoinMarginedFutures, Interval: kline.OneMin},
	{Enabled: true, Channel: subscription.OrderbookChannel, Asset: asset.All, Levels: 100, Params: map[string]any{"prec": "R0"}},
	{Enabled: true, Channel: wsStatusChannel, Asset: asset.USDTMarginedFutures},
	{Enabled: true, Channel: wsStatusChannel, Asset: asset.CoinMarginedFutures},
}

var subscriptionNames = map[string]string{
	subscription.TickerChannel:    wsTickerChannel,
	subscription.OrderbookChannel: wsBookChannel,
	subscription.CandlesChannel:   wsCandlesChannel,
	subscription.AllTradesChannel: wsTradesChannel,
}

// setupWebsocket sets the websocket up with public connections, which carry the market data subscriptions, up to
// Bitfinex's channel limit each, and an account connection, which authenticates and receives the account's events
func (e *Exchange) setupWebsocket(exch *config.Exchange) error {
	if err := e.Websocket.Setup(&websocket.ManagerSetup{
		ExchangeConfig:                         exch,
		Features:                               &e.Features.Supports.WebsocketCapabilities,
		UseMultiConnectionManagement:           true,
		MaxWebsocketSubscriptionsPerConnection: wsMaxChannelsPerConnection,
		TradeFeed:                              e.Features.Enabled.TradeFeed,
		FillsFeed:                              e.Features.Enabled.FillsFeed,
		InvalidateOrderbooksOnShutdown:         true,
	}); err != nil {
		return err
	}
	publicURL, err := e.API.Endpoints.GetURL(exchange.WebsocketSpot)
	if err != nil {
		return err
	}
	accountURL, err := e.API.Endpoints.GetURL(exchange.WebsocketPrivate)
	if err != nil {
		return err
	}
	public := &websocket.ConnectionSetup{
		URL:                   publicURL,
		ResponseCheckTimeout:  exch.WebsocketResponseCheckTimeout,
		ResponseMaxLimit:      exch.WebsocketResponseMaxLimit,
		Connector:             e.wsConnect,
		GenerateSubscriptions: e.generateSubscriptions,
		Subscriber:            e.wsSubscribe,
		Unsubscriber:          e.wsUnsubscribe,
		Handler:               e.wsHandleData,
		MessageFilter:         wsPublicConnection,
	}
	// The websocket manager goes through all of a setup's subscriptions before it dials the next setup's connections, and
	// the account's trades are missed until its connection logs in, so that one is set up first
	if err := e.Websocket.SetupNewConnection(&websocket.ConnectionSetup{
		URL:                  accountURL,
		ResponseCheckTimeout: exch.WebsocketResponseCheckTimeout,
		ResponseMaxLimit:     exch.WebsocketResponseMaxLimit,
		Connector: func(ctx context.Context, conn websocket.Connection) error {
			return e.wsOpenAccount(ctx, conn, public)
		},
		Authenticate:          e.wsAuthenticate,
		GenerateSubscriptions: e.generateAccountSubscriptions,
		Subscriber:            e.wsSubscribeAccount,
		Unsubscriber:          e.wsUnsubscribeAccount,
		Handler:               e.wsHandleData,
		MessageFilter:         wsAccountConnection,
	}); err != nil {
		return err
	}
	return e.Websocket.SetupNewConnection(public)
}

// wsOpenAccount dials the account connection. A flush, which leaves market data running, dials it once. A connect comes
// to it before the public connections, and when it cannot dial it, dials the public host, to tell a network outage from
// one of the account's host alone. If that fails too, so does the connect, and the next one tries the account again. If
// it answers, the account is dialled once more after the rate limit's wait, and when that fails as well, or ctx allows
// no such wait, the connects that follow go without it, as wsConnectAccount has them do
func (e *Exchange) wsOpenAccount(ctx context.Context, conn websocket.Connection, public *websocket.ConnectionSetup) error {
	if e.Websocket.IsConnected() {
		return e.wsConnectAccount(ctx, conn)
	}
	// A public subscription list that is refused as a whole would end the connect once the account has logged in
	if subs, err := e.Features.Subscriptions.ExpandTemplates(e); err != nil && subs == nil {
		return fmt.Errorf("%w: %w", websocket.ErrSubscriptionFailure, err)
	}
	// Market data waits for these dials, so each gets no longer than a reply does by default
	dial := func(connect func(context.Context, websocket.Connection) error) error {
		limited, cancel := context.WithTimeout(ctx, exchange.DefaultWebsocketResponseMaxLimit)
		defer cancel()
		return connect(limited, conn)
	}
	if err := e.InitiateRateLimit(ctx, websocketAccountEPL); err != nil {
		return err
	}
	if dial(e.wsConnect) == nil {
		return nil
	}
	// A dial that cannot send its configuration leaves its socket open
	_ = conn.Shutdown()
	accountURL := conn.GetURL()
	conn.SetURL(public.URL)
	err := conn.Dial(ctx, &gws.Dialer{}, http.Header{}, nil)
	if err == nil {
		err = conn.Shutdown()
	}
	conn.SetURL(accountURL)
	if err != nil {
		return err
	}
	if err := e.InitiateRateLimit(ctx, websocketAccountEPL); err != nil {
		// Otherwise a caller that allows no such wait would get no market data while the account's host is down
		e.wsRetryAccount(err)
		return err
	}
	return dial(e.wsConnectAccount)
}

// wsConnectAccount dials the account connection. The websocket manager gives a connect up when one of its connections
// cannot be dialled, so the connects that follow a failed dial go without this one until it is tried again
func (e *Exchange) wsConnectAccount(ctx context.Context, conn websocket.Connection) error {
	err := e.wsConnect(ctx, conn)
	if err != nil {
		e.wsRetryAccount(err)
	}
	return err
}

// wsRetryAccount logs why the account connection failed and has the websocket go without it until wsReopenAccount, which
// runs after wsAccountRetryDelay, tries it again. Another failure before then, such as the flush's own once its login has
// failed, is neither logged nor waited for
func (e *Exchange) wsRetryAccount(err error) {
	if e.wsAccountFailed.Swap(true) {
		return
	}
	log.Errorf(log.ExchangeSys, "%s websocket account connection failed, trying again in %s: %v", e.Name, wsAccountRetryDelay, err)
	time.AfterFunc(wsAccountRetryDelay, e.wsReopenAccount)
}

// wsReopenAccount tries the account connection again. The first flush closes a connection left without a login, if it is
// still open, and the second dials another. While the websocket is down, it is tried again later. One that is off opens it
// as it connects
func (e *Exchange) wsReopenAccount() {
	// The context of the connect or flush that failed may have ended, and what it holds is its caller's
	ctx := context.Background()
	// The second flush reports a fault that lasts
	_ = e.Websocket.FlushChannels(ctx)
	if e.Websocket.IsEnabled() && !e.Websocket.IsConnected() {
		// Until then the connects go without this one, as one that cannot dial it fails
		time.AfterFunc(wsAccountRetryDelay, e.wsReopenAccount)
		return
	}
	e.wsAccountFailed.Store(false)
	// The account connection's own failure is logged already, and a websocket that has gone down opens it as it reconnects
	if err := e.Websocket.FlushChannels(ctx); err != nil && e.Websocket.IsEnabled() && e.wsLogin.open() {
		log.Errorf(log.ExchangeSys, "%s websocket error flushing channels to open the account connection: %v", e.Name, err)
	}
}

// wsConnect dials a connection and configures it to send event times and order book checksums. The connection's
// reader starts once it returns, so the configuration's reply is checked as it arrives; Bitfinex applies it before the
// requests that follow it
func (e *Exchange) wsConnect(ctx context.Context, conn websocket.Connection) error {
	if err := conn.Dial(ctx, &gws.Dialer{}, http.Header{}, nil); err != nil {
		return err
	}
	e.wsChannels.pruneClosed()
	return conn.SendJSONMessage(ctx, request.Unset, &wsConfRequest{Event: "conf", Flags: wsConfFlags})
}

// wsAuthenticate authenticates the account connection as the configured account, whose events it then receives on channel
// 0. A failure doesn't stop market data, and has the account connection tried again, unless no account is configured,
// which turns authenticated websocket use off
func (e *Exchange) wsAuthenticate(ctx context.Context, conn websocket.Connection) error {
	e.wsWalletCalcs.reset()
	// An RPC client can enable the websocket with credentials or a sub account of its own, which stay in the context the
	// websocket manager reconnects with
	ctx = context.WithValue(context.WithValue(ctx, accounts.ContextCredentialsFlag, nil), accounts.ContextSubAccountFlag, nil)
	if err := e.wsSendAuth(ctx, conn); err != nil {
		if e.AreCredentialsValid(ctx) {
			e.wsRetryAccount(err)
			return nil
		}
		log.Errorf(log.ExchangeSys, "%s websocket authentication failed, authenticated websocket use is off: %v", e.Name, err)
		e.Websocket.SetCanUseAuthenticatedEndpoints(false)
	}
	return nil
}

// wsSendAuth sends the authentication request and checks its reply, unless the connection is already logged in as the
// account. Bitfinex keeps one nonce per key across its REST and websocket connections, so authenticating takes its nonce
// from the counter REST requests are signed with; a REST request signed after it can still reach Bitfinex first, so a
// nonce Bitfinex refuses is retried with a fresh one
func (e *Exchange) wsSendAuth(ctx context.Context, conn websocket.Connection) error {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return err
	}
	// Sending would wait for this too, and a context that ended then would be taken for one that ended awaiting the reply
	if err := request.WaitForRateLimitBarrier(ctx); err != nil {
		return err
	}
	// A connection stays logged in until it closes, and Bitfinex has answered a second login with an error event that
	// names no request
	if loggedIn, err := e.wsLogin.connection(creds); err == nil && loggedIn == conn {
		return nil
	}
	for attempt := 1; ; attempt++ {
		n := e.Requester.GetNonce(nonce.UnixNano).String()
		payload := "AUTH" + n
		signature, err := crypto.GetHMAC(crypto.HashSHA512_384, []byte(payload), []byte(creds.Secret))
		if err != nil {
			return err
		}
		if err := e.wsLogin.start(conn, creds); err != nil {
			return err
		}
		resp, err := conn.SendMessageReturnResponse(ctx, request.Unset, wsAuthSignature, &wsAuthRequest{
			Event:       "auth",
			APIKey:      creds.Key,
			AuthPayload: payload,
			AuthNonce:   n,
			AuthSig:     hex.EncodeToString(signature),
		})
		// Any other error comes before the login is sent
		e.wsLogin.end(conn, err == nil || errors.Is(err, websocket.ErrSignatureTimeout) || errors.Is(err, ctx.Err()))
		if err != nil {
			return err
		}
		var auth wsEvent
		if err := json.Unmarshal(resp, &auth); err != nil {
			return err
		}
		switch {
		case auth.Status == "OK":
			return nil
		case auth.Code != wsErrorAuthNonce || attempt == wsAuthNonceAttempts:
			return fmt.Errorf("%w: %s (code %d)", errWebsocketAuthentication, auth.Message, auth.Code)
		}
	}
}

// generateSubscriptions returns the public connections' subscriptions from the configured ones. Spot and margin trade
// the same markets, so a margin subscription asking for a spot one's channel is carried by it, as Bitfinex refuses a
// connection's second subscription to a channel. One that cannot be made is left out, with an error that leaves the
// websocket connecting for the others and the account's events
func (e *Exchange) generateSubscriptions(_ context.Context) (subscription.List, error) {
	subs, err := e.Features.Subscriptions.ExpandTemplates(e)
	if err != nil {
		// No list means that the whole of it is refused, as one with two different order books for a pair and asset is
		if subs == nil {
			return nil, err
		}
		err = fmt.Errorf("%w: %w", websocket.ErrSubscriptionPartial, err)
	}
	// Account events need no subscription, so a configured authenticated subscription has nothing to subscribe to
	subs = subs.Public()
	// A subscription without exactly one pair is refused unsent, so it neither has a channel to share nor shares one
	spot := make(map[string]*subscription.Subscription, len(subs))
	for _, s := range subs {
		if s.Asset == asset.Spot && len(s.Pairs) == 1 {
			spot[s.QualifiedChannel] = s
		}
	}
	shared := make(map[string]*subscription.Subscription, len(spot))
	subs = slices.DeleteFunc(subs, func(s *subscription.Subscription) bool {
		if s.Asset != asset.Margin || len(s.Pairs) != 1 {
			return false
		}
		spotSub, ok := spot[s.QualifiedChannel]
		if ok {
			shared[s.QualifiedChannel] = spotSub
		}
		return ok
	})
	for _, s := range e.wsSharedChannels.set(shared) {
		// Margin no longer shares this channel, which may have loaded margin's book even with margin's own channel still
		// subscribed. The book is stale until the channel that carries it next, margin's own or one it shares, sends a
		// snapshot. One that has already sent its snapshot is renewed by its next update, or by a checksum that finds the
		// book invalid
		if s.Channel == subscription.OrderbookChannel {
			e.invalidateWebsocketBook(s.Pairs[0], asset.Margin)
		}
	}
	return subs, err
}

// ValidateSubscriptions implements subscription.ListValidator. An asset stores one order book for each pair, which two
// different order book subscriptions would both load, such as one of orders and one of aggregated levels. Equal ones are
// let pass, as a flush generates the subscriptions already made
func (e *Exchange) ValidateSubscriptions(l subscription.List) error {
	books := make(map[key.PairAsset]string)
	for _, s := range l {
		// A configured authenticated subscription is never subscribed to
		if s.Channel != subscription.OrderbookChannel || s.Authenticated {
			continue
		}
		for _, p := range s.Pairs {
			k := key.PairAsset{Base: p.Base.Item, Quote: p.Quote.Item, Asset: s.Asset}
			if existing, ok := books[k]; ok && existing != s.QualifiedChannel {
				return fmt.Errorf("%w for %s %s between %s and %s", subscription.ErrExclusiveSubscription, p, s.Asset, existing, s.QualifiedChannel)
			}
			books[k] = s.QualifiedChannel
		}
	}
	return nil
}

// generateAccountSubscriptions returns the account channel, which authenticating subscribes the account connection
// to, when authenticated websocket use is available, and nothing otherwise, so that no account connection is opened.
// Nor is one opened while a failed one is yet to be tried again. One logged in since, by a late reply or a caller, keeps
// its channel, as a flush closes a connection without one. The channel needs no subscribe request, so it is qualified by
// its name
func (e *Exchange) generateAccountSubscriptions(_ context.Context) (subscription.List, error) {
	if !e.Websocket.CanUseAuthenticatedEndpoints() || (e.wsAccountFailed.Load() && !e.wsLogin.open()) {
		return nil, nil
	}
	return subscription.List{{Channel: subscription.MyAccountChannel, Authenticated: true, Asset: asset.All, QualifiedChannel: subscription.MyAccountChannel}}, nil
}

// wsSubscribeAccount records the account channel, which Bitfinex subscribes a connection to once it is logged in. A
// connection stays up when its login fails, so one without a login tries again here, unless it has only just failed
func (e *Exchange) wsSubscribeAccount(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
	use := e.Websocket.CanUseAuthenticatedEndpoints()
	if use && e.wsLogin.credentials(conn) == nil && !e.wsAccountFailed.Load() {
		use = e.wsAuthenticate(ctx, conn) == nil
	}
	if !use || e.wsLogin.credentials(conn) == nil {
		return fmt.Errorf("%w: the account connection is not authenticated", websocket.ErrSubscriptionFailure)
	}
	return e.Websocket.AddSuccessfulSubscriptions(conn, subs...)
}

// wsUnsubscribeAccount forgets the account channel, which lasts as long as the connection
func (e *Exchange) wsUnsubscribeAccount(_ context.Context, conn websocket.Connection, subs subscription.List) error {
	return e.Websocket.RemoveSubscriptions(conn, subs...)
}

// GetSubscriptionTemplate returns a subscription channel template
func (e *Exchange) GetSubscriptionTemplate(_ *subscription.Subscription) (*template.Template, error) {
	return template.New("master.tmpl").Funcs(sprig.FuncMap()).Funcs(template.FuncMap{"subToMap": subToMap, "keepOwnPairs": e.keepOwnPairs}).Parse(subTplText)
}

// keepOwnPairs leaves each asset only its own pairs when a subscription to all assets names its pairs, which each is given
// in place of its enabled ones: margin funding takes currencies, margin the pairs enabled for it, as it trades spot's
// markets, and any other asset the pairs of its kind, enabled or not, as a subscription to it alone would
func (e *Exchange) keepOwnPairs(s *subscription.Subscription, assetPairs map[asset.Item]currency.Pairs) string {
	if s.Asset != asset.All || len(s.Pairs) == 0 {
		return ""
	}
	for a, pairs := range assetPairs {
		assetPairs[a] = slices.DeleteFunc(slices.Clone(pairs), func(p currency.Pair) bool {
			if a == asset.Margin {
				enabled, err := e.IsPairEnabled(p, a)
				return err != nil || !enabled
			}
			_, err := symbolFor(a, p)
			return err != nil || p.Quote.IsEmpty() != (a == asset.MarginFunding)
		})
	}
	return ""
}

// subToMap returns the subscribe request fields of a subscription to one pair
func subToMap(s *subscription.Subscription, a asset.Item, p currency.Pair) (map[string]any, error) {
	c := s.Channel
	if name, ok := subscriptionNames[s.Channel]; ok {
		c = name
	}
	req := map[string]any{"channel": c}
	var fundingPeriod string
	for k, v := range s.Params {
		switch k {
		case CandlesPeriodKey:
			period, ok := v.(string)
			if !ok {
				return nil, common.GetTypeAssertError("string", v, "subscription.CandlesPeriodKey")
			}
			fundingPeriod = ":" + period
		case "channel", "key", "symbol", "pair", "currency", "len", "event", "subId":
			// A request sets most of these itself, and Bitfinex takes a pair or currency over its symbol, so one given as a
			// parameter could be lost, or change what is asked for, without notice
			return nil, fmt.Errorf("%w: %s", errSubscriptionParamReserved, k)
		default:
			req[k] = v
		}
	}
	if s.Levels != 0 {
		req["len"] = strconv.Itoa(s.Levels)
	}
	symbol, err := symbolFor(a, p)
	if err != nil {
		return nil, err
	}
	switch c {
	case wsCandlesChannel:
		timeFrame, ok := candleTimeFrames[s.Interval]
		if !ok {
			return nil, fmt.Errorf("%w: %s", kline.ErrUnsupportedInterval, s.Interval)
		}
		req["key"] = "trade:" + timeFrame + ":" + symbol + fundingPeriod
	case wsStatusChannel:
		if !isDerivativeAsset(a) {
			return nil, fmt.Errorf("%w: %s %s", errStatusChannelAsset, a, p)
		}
		req["key"] = "deriv:" + symbol
	default:
		req["symbol"] = symbol
	}
	return req, nil
}

const subTplText = `
{{- keepOwnPairs $.S $.AssetPairs -}}
{{ range $asset, $pairs := $.AssetPairs }}
	{{- range $p := $pairs  -}}
		{{- subToMap $.S $asset $p | mustToJson }}
		{{- $.PairSeparator }}
	{{- end -}}
	{{ $.AssetSeparator }}
{{- end -}}
`

// wsSubscribe subscribes to the channels at once, as each request awaits its own confirmation, recording each
// Bitfinex confirms
func (e *Exchange) wsSubscribe(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
	subs, err := subs.ExpandTemplatesIfNeeded(e)
	if err != nil {
		return err
	}
	return e.ParallelChanOp(ctx, subs, func(ctx context.Context, l subscription.List) error {
		if err := e.wsSubscribeChannel(ctx, conn, l[0]); err != nil {
			return fmt.Errorf("%w: %s", err, l[0])
		}
		return nil
	}, 1)
}

// wsSubscribeChannel subscribes to one channel, recording its subscription once Bitfinex confirms it. The manager
// records no subscription whose wait for its confirmation fails, so a channel the request's confirmation brings, as the
// wait fails or after, is unsubscribed rather than left streaming without a subscription to unsubscribe it by
func (e *Exchange) wsSubscribeChannel(ctx context.Context, conn websocket.Connection, s *subscription.Subscription) error {
	subID := e.MessageID()
	e.wsChannels.await(subID)
	if err := e.wsSendSubscribe(ctx, conn, s, subID); err != nil {
		channelID, ok := e.wsChannels.abandon(subID)
		if !ok {
			return err
		}
		e.invalidateUnfedBooks(s)
		// The wait may have failed for its context ending, which must not leave the channel subscribed
		return common.AppendError(err, conn.SendJSONMessage(context.WithoutCancel(ctx), request.Unset, &wsUnsubscribeRequest{Event: "unsubscribe", ChannelID: channelID}))
	}
	e.wsChannels.settle(subID)
	return e.Websocket.AddSuccessfulSubscriptions(conn, s)
}

// invalidateUnfedBooks invalidates the books a drained or unsubscribed order book channel loaded, spot's and margin's
// when they share it, unless another channel on an open connection carries them. Spot's channel does not stand in for
// margin's own, which may have left margin's book levels deeper than spot's updates reach: spot's next update then finds
// margin's book invalid and renews the channel for a fresh snapshot. No channel is mapped between the check and the
// invalidation, so the book of one mapped since stays valid, and a book an event loads meanwhile is invalidated once the
// event is handled
func (e *Exchange) invalidateUnfedBooks(s *subscription.Subscription) {
	// A subscription without exactly one pair is refused unsent, so it loaded no book
	if s.Channel != subscription.OrderbookChannel || len(s.Pairs) != 1 {
		return
	}
	p, assets := s.Pairs[0], []asset.Item{s.Asset}
	if e.wsSharedChannels.carriesMargin(s) {
		assets = append(assets, asset.Margin)
	}
	e.wsChannels.withBooks(func(carried []*subscription.Subscription) {
		for _, a := range assets {
			if !slices.ContainsFunc(carried, func(c *subscription.Subscription) bool {
				return c.Pairs[0].Equal(p) && (c.Asset == a || c.Asset == s.Asset && e.wsSharedChannels.carriesMargin(c))
			}) {
				e.invalidateWebsocketBook(p, a)
			}
		}
	})
}

// invalidateWebsocketBook invalidates a book the websocket loaded and no longer keeps current, so that REST snapshots
// replace it rather than defer to it. A book that is not stored, that is already invalid or that REST has loaded since is
// left as it is
func (e *Exchange) invalidateWebsocketBook(p currency.Pair, a asset.Item) {
	if depth, err := orderbook.GetDepth(e.Name, p, a); err == nil {
		depth.InvalidateWebsocketSnapshot(errWebsocketBookNotUpdated)
	}
}

// wsSendSubscribe sends a subscription's request, which is keyed by its ID until Bitfinex confirms it, when the reader
// maps the channel ID it is given before reading the channel's first event
func (e *Exchange) wsSendSubscribe(ctx context.Context, conn websocket.Connection, s *subscription.Subscription, subID string) error {
	if len(s.Pairs) != 1 {
		return errSubscriptionNotSinglePair
	}
	req := map[string]any{}
	if err := json.Unmarshal([]byte(s.QualifiedChannel), &req); err != nil {
		return err
	}
	if len(req) == 0 {
		return errSubscriptionRequestEmpty
	}
	req["event"] = "subscribe"
	req["subId"] = subID
	// The request stays pending until Bitfinex replies, which the reader handles, so that a renewal's confirmation arriving
	// after the wait for it ended, by timing out or by its context ending, still maps its channel; a request never sent is
	// forgotten with its connection
	e.wsChannels.addPending(subID, conn, s)
	resp, err := conn.SendMessageReturnResponse(ctx, request.Unset, wsSubscribeSignature(subID), req)
	if err != nil {
		return err
	}
	var event wsEvent
	if err := json.Unmarshal(resp, &event); err != nil {
		return err
	}
	if event.Event == "subscribed" {
		return nil
	}
	// Bitfinex refuses a second subscription to a channel, naming it; one already carrying an equal subscription,
	// confirmed after its request stopped waiting, is this subscription
	if event.Code == wsErrorDuplicate && e.wsChannels.adopt(conn, event.ChannelID, s, subID) {
		return nil
	}
	return fmt.Errorf("%w: %s (code %d)", websocket.ErrSubscriptionFailure, event.Message, event.Code)
}

// wsUnsubscribe unsubscribes from the channels at once
func (e *Exchange) wsUnsubscribe(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
	subs, err := subs.ExpandTemplatesIfNeeded(e)
	if err != nil {
		return err
	}
	return e.ParallelChanOp(ctx, subs, func(ctx context.Context, l subscription.List) error {
		if err := e.wsUnsubscribeChannel(ctx, conn, l[0]); err != nil {
			return fmt.Errorf("%w: %s", err, l[0])
		}
		return nil
	}, 1)
}

// wsUnsubscribeChannel unsubscribes from one channel, forgetting it once Bitfinex confirms
func (e *Exchange) wsUnsubscribeChannel(ctx context.Context, conn websocket.Connection, s *subscription.Subscription) error {
	stored := e.wsStoredSubscription(s)
	if stored == nil {
		return subscription.ErrNotFound
	}
	e.wsRenewMu.RLock()
	defer e.wsRenewMu.RUnlock()
	// The reader maps a channel as Bitfinex confirms it, so a request still unconfirmed is dropped before the channel is
	// looked up: a confirmation is then either mapped already, or has its channel unsubscribed when it arrives
	e.wsChannels.dropPending(conn, stored)
	if channelID, ok := e.wsChannels.idOf(conn, stored); ok {
		if err := e.wsSendUnsubscribe(ctx, conn, channelID); err != nil {
			return err
		}
		e.wsChannels.remove(conn, channelID)
	}
	e.wsChannels.unpark(conn, stored)
	e.invalidateUnfedBooks(stored)
	if stored != s {
		// The manager marks only the subscription it stores. The caller's own is marked too, as one left marked as
		// resubscribing skips the manager's check for a duplicate. SetState fails only if it is unsubscribed already
		_ = s.SetState(subscription.UnsubscribedState)
	}
	return e.Websocket.RemoveSubscriptions(conn, stored)
}

// wsStoredSubscription returns the subscription the manager stores that an ExactKey of s matches, or nil. The manager
// finds one by its key, which may ignore the pairs and find another, or miss one stored under another kind of key, so the
// stored ones are searched when the key does not find it
func (e *Exchange) wsStoredSubscription(s *subscription.Subscription) *subscription.Subscription {
	exact := subscription.ExactKey{Subscription: s}
	equal := func(c *subscription.Subscription) bool { return exact.Match(subscription.ExactKey{Subscription: c}) }
	if stored := e.Websocket.GetSubscription(s); equal(stored) {
		return stored
	}
	stored := e.Websocket.GetSubscriptions()
	if i := slices.IndexFunc(stored, equal); i != -1 {
		return stored[i]
	}
	return nil
}

// wsSendUnsubscribe sends a channel's unsubscribe request
func (e *Exchange) wsSendUnsubscribe(ctx context.Context, conn websocket.Connection, channelID uint64) error {
	resp, err := conn.SendMessageReturnResponse(ctx, request.Unset, wsUnsubscribeSignature(channelID), &wsUnsubscribeRequest{Event: "unsubscribe", ChannelID: channelID})
	if err != nil {
		return err
	}
	var event wsEvent
	if err := json.Unmarshal(resp, &event); err != nil {
		return err
	}
	// A channel Bitfinex no longer has is as unsubscribed as one it removes
	if event.Event != "unsubscribed" && event.Code != wsErrorNotSubscribed && event.Code != wsErrorUnsubscribeInvalid {
		return fmt.Errorf("%w: %s (code %d)", errWebsocketUnsubscribe, event.Message, event.Code)
	}
	return nil
}

// resubscribeBook renews the channel of a book that no longer matches Bitfinex's, which sends a fresh snapshot. The
// connection's reader marks the channel as it calls this, and the renewal runs apart from the reader, which must read
// the replies. It retries until the channel is renewed, a later resync's renewal takes over, the manager unsubscribes
// the channel, or the context, the connection or the websocket ends
func (e *Exchange) resubscribeBook(ctx context.Context, conn websocket.Connection, s *subscription.Subscription, k key.PairAsset, resync uint64) {
	e.wsChannels.markFailed(conn, s, resync)
	e.Websocket.Wg.Go(func() {
		for delay := wsRenewRetryDelay; ; delay = min(2*delay, wsRenewMaxRetryDelay) {
			err := e.wsRenewChannel(ctx, conn, s, resync)
			if err == nil || errors.Is(err, errWebsocketChannelRenewed) {
				// The fresh snapshot ends the book's resync
				return
			}
			if errors.Is(err, errWebsocketChannelDropped) {
				break
			}
			// A channel whose subscription awaits its confirmation is renewed once it no longer does
			if !errors.Is(err, errWebsocketChannelAwaited) {
				log.Errorf(log.WebsocketMgr, "%s error resubscribing %s: %v", e.Name, s, err)
			}
			if !e.wsRenewWait(ctx, conn, delay) {
				break
			}
		}
		e.wsBookResync.abandon(k, resync)
	})
}

// wsRenewChannel unsubscribes the channel whose book started a resync and subscribes a replacement, leaving the
// manager's subscription as it is. A channel an earlier attempt left unsubscribed is only subscribed again, and one that
// has replaced it, or that the manager has unsubscribed meanwhile, is left alone. A channel is not renewed while the
// request that mapped it is awaited, as its subscriber abandons it should the wait fail. Bitfinex counts a connection's
// channels, so the channel is unsubscribed first
func (e *Exchange) wsRenewChannel(ctx context.Context, conn websocket.Connection, s *subscription.Subscription, resync uint64) error {
	e.wsRenewMu.Lock()
	defer e.wsRenewMu.Unlock()
	channelID, mapped, err := e.wsChannels.renewable(conn, s, resync)
	if err != nil {
		return fmt.Errorf("%w: %s", err, s)
	}
	if mapped {
		if err := e.wsSendUnsubscribe(ctx, conn, channelID); err != nil {
			return err
		}
		e.wsChannels.park(conn, channelID)
		e.invalidateUnfedBooks(s)
	}
	return e.wsSendSubscribe(ctx, conn, s, e.MessageID())
}

// wsRenewWait waits to retry a channel's renewal, reporting false once the context, the connection or the websocket has
// ended
func (e *Exchange) wsRenewWait(ctx context.Context, conn websocket.Connection, delay time.Duration) bool {
	if isConnectionClosed(conn) {
		return false
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-e.Websocket.ShutdownC:
		return false
	case <-timer.C:
		return !isConnectionClosed(conn)
	}
}

// wsHandleData routes a frame by its form: an object is an event, and an array is a channel's update, channel 0
// carrying the account's events
func (e *Exchange) wsHandleData(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	respRaw = bytes.TrimSpace(respRaw)
	if len(respRaw) == 0 {
		return fmt.Errorf("%w: empty frame", errWebsocketMalformedFrame)
	}
	switch respRaw[0] {
	case '{':
		return e.wsHandleEvent(ctx, conn, respRaw)
	case '[':
		// The channel ID leads the frame, and is read directly, as an index lookup walks every element of the frame
		value, dataType, err := json.FirstArrayElement(respRaw)
		if err != nil {
			return fmt.Errorf("%w: %w: %.256s", errWebsocketMalformedFrame, err, respRaw)
		}
		if dataType != jsonparser.Number {
			return fmt.Errorf("%w: channel ID is a %s: %.256s", errWebsocketMalformedFrame, dataType, respRaw)
		}
		channelID, err := strconv.ParseUint(string(value), 10, 64)
		if err != nil {
			return fmt.Errorf("%w: %w: %.256s", errWebsocketMalformedFrame, err, respRaw)
		}
		if channelID == wsAccountChannelID {
			return e.wsHandleAccountEvent(ctx, conn, respRaw)
		}
		return e.wsHandleChannelEvent(ctx, conn, channelID, respRaw)
	}
	return fmt.Errorf("%w: %.256s", errWebsocketMalformedFrame, respRaw)
}

// wsHandleEvent handles the object events Bitfinex sends: replies to requests and information about the connection
func (e *Exchange) wsHandleEvent(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	var event wsEvent
	if err := json.Unmarshal(respRaw, &event); err != nil {
		return err
	}
	switch event.Event {
	case "subscribed":
		// The channel is mapped before the subscriber hears, so its first event, which follows, is not dropped. A
		// renewal's confirmation arriving after its request stopped waiting maps its channel all the same
		mapped, err := e.wsChannels.confirm(event.SubscriptionID, conn, event.ChannelID)
		if err != nil {
			return err
		}
		if !mapped {
			// The subscription was unsubscribed before Bitfinex confirmed it, or its request abandoned, so its channel is
			// unsubscribed in turn, without waiting, as the reader reads the reply
			return conn.SendJSONMessage(ctx, request.Unset, &wsUnsubscribeRequest{Event: "unsubscribe", ChannelID: event.ChannelID})
		}
		conn.IncomingWithData(wsSubscribeSignature(event.SubscriptionID), respRaw)
		return nil
	case "unsubscribed":
		if e.wsChannels.drained(conn, event.ChannelID) {
			return nil
		}
		err := conn.RequireMatchWithData(wsUnsubscribeSignature(event.ChannelID), respRaw)
		if s := e.wsChannels.get(conn, event.ChannelID); err != nil && s != nil {
			// Its request stopped waiting and left the channel mapped, so the channel is parked here, for its renewal to
			// subscribe again or the manager to forget, and the books it no longer updates are invalidated
			e.wsChannels.park(conn, event.ChannelID)
			e.invalidateUnfedBooks(s)
			return nil
		}
		return err
	case "error":
		switch {
		case event.SubscriptionID != "":
			e.wsChannels.removePending(event.SubscriptionID)
			if conn.IncomingWithData(wsSubscribeSignature(event.SubscriptionID), respRaw) {
				return nil
			}
			// A refusal arriving after its request stopped waiting
			return fmt.Errorf("%w: %s (code %d)", websocket.ErrSubscriptionFailure, event.Message, event.Code)
		case event.ChannelID != 0:
			// Bitfinex no longer having a draining channel leaves nothing to unsubscribe
			if e.wsChannels.drained(conn, event.ChannelID) {
				return nil
			}
			return conn.RequireMatchWithData(wsUnsubscribeSignature(event.ChannelID), respRaw)
		}
		return fmt.Errorf("%w: %s (code %d)", errWebsocketEventFailed, event.Message, event.Code)
	case "auth":
		// Recorded before the reply wakes the caller, which goes on to use the login
		e.wsLogin.finish(conn, event.Status == "OK")
		return conn.RequireMatchWithData(wsAuthSignature, respRaw)
	case "conf":
		if event.Status != "OK" {
			return fmt.Errorf("%w: conf flags %d: %s", errWebsocketEventFailed, wsConfFlags, respRaw)
		}
		return nil
	case "info":
		return e.wsHandleInfo(ctx, &event)
	case "pong":
		return nil
	}
	return e.Websocket.DataHandler.Send(ctx, websocket.UnhandledMessageWarning{Message: e.Name + websocket.UnhandledMessage + string(respRaw)})
}

// wsHandleInfo relays the information events about the platform, other than the version Bitfinex sends on connecting
func (e *Exchange) wsHandleInfo(ctx context.Context, event *wsEvent) error {
	switch event.Code {
	case 0:
		return nil
	case wsInfoServerRestart:
		// Bitfinex closes the connection, which reconnects
		log.Warnf(log.WebsocketMgr, "%s websocket server is restarting: %s", e.Name, event.Message)
	case wsInfoMaintenanceStart:
		log.Warnf(log.WebsocketMgr, "%s platform maintenance has started, orders cannot be placed or cancelled: %s", e.Name, event.Message)
	case wsInfoMaintenanceEnd:
		log.Infof(log.WebsocketMgr, "%s platform maintenance has ended: %s", e.Name, event.Message)
	}
	return e.Websocket.DataHandler.Send(ctx, &PlatformInfoEvent{Code: event.Code, Message: event.Message})
}

// wsSubscribeSignature matches a subscribe request with its reply
func wsSubscribeSignature(subID string) string {
	return "subscribe:" + subID
}

// wsUnsubscribeSignature matches an unsubscribe request with its reply
func wsUnsubscribeSignature(channelID uint64) string {
	return "unsubscribe:" + strconv.FormatUint(channelID, 10)
}

// isConnectionClosed reports whether a connection reports itself disconnected; the manager's connections do
var isConnectionClosed = func(conn websocket.Connection) bool {
	c, ok := conn.(interface{ IsConnected() bool })
	return ok && !c.IsConnected()
}
