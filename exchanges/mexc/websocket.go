package mexc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mexc/mexc_proto_types"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"google.golang.org/protobuf/proto"
)

const (
	spotWebsocketURL = "wss://wbs-api.mexc.com/ws"

	channelBookTicker        = "public.aggre.bookTicker.v3.api.pb"
	channelMiniTickerV3      = "public.miniTicker.v3.api.pb"
	channelMiniTickersV3     = "public.miniTickers.v3.api.pb"
	channelAggregatedDealsV3 = "public.aggre.deals.v3.api.pb"
	channelKlineV3           = "public.kline.v3.api.pb"
	channelLimitDepthV3      = "public.limit.depth.v3.api.pb"
	channelBookTickerBatch   = "public.bookTicker.batch.v3.api.pb"
	channelAccountV3         = "private.account.v3.api.pb"
	channelPrivateDealsV3    = "private.deals.v3.api.pb"
	channelPrivateOrdersAPI  = "private.orders.v3.api.pb"

	// miniTickerTimezone is a mandatory suffix of the spot miniTicker and miniTickers channels: MEXC
	// rejects the subscription without it ("Not Subscribed successfully! ... Reason: Blocked!", measured
	// live).
	// It only shifts the rate fields we do not consume; price/high/low/volume are timezone-agnostic.
	miniTickerTimezone = "UTC+8"
	// wsPongMessage is the msg field of the spot ping acknowledgement
	wsPongMessage = "PONG"
)

// privateConnection filters the connection carrying the private channels
const privateConnection = "private"

// spotWebsocketResponseMaxLimit bounds the wait for a reply on a spot connection. A variable rather than a constant so
// tests can lengthen it.
var spotWebsocketResponseMaxLimit = 3 * time.Second

var errNoListenKey = errors.New("the private channels need a listen key")

// WebsocketConnect initiates a public websocket connection
func (e *Exchange) WebsocketConnect(ctx context.Context, conn websocket.Connection) error {
	return e.wsDial(ctx, conn, false)
}

// wsConnectPrivate initiates the websocket connection carrying the private channels
func (e *Exchange) wsConnectPrivate(ctx context.Context, conn websocket.Connection) error {
	return e.wsDial(ctx, conn, true)
}

func (e *Exchange) wsDial(ctx context.Context, conn websocket.Connection, private bool) error {
	var listenKey string
	if private {
		// Taken before anything can return, so that a key minted for this dial is released rather than left behind
		if pending := e.pendingListenKey.Swap(nil); pending != nil {
			listenKey = *pending
		}
	}
	if !e.Websocket.IsEnabled() || !e.IsEnabled() {
		if listenKey != "" {
			e.releaseListenKey(ctx, listenKey)
		}
		return websocket.ErrWebsocketNotEnabled
	}
	// Without the authenticated websocket the private channels are left out, so the manager dials the private connection
	// only when it connects every connection without subscriptions, as tests do, and it is dialled as a public one, as
	// the manager skips a connection's login then
	if private && listenKey == "" && e.Websocket.CanUseAuthenticatedEndpoints() {
		// Dialled without a key, the connection would hold no subscription, and MEXC closes such a connection after 30
		// seconds, which the manager answers by reconnecting every connection
		var err error
		if listenKey, err = e.mintListenKey(ctx); err != nil {
			return err
		}
	}
	if listenKey != "" {
		// Added to any query the configured URL carries, where appending another query would leave the key out. The query
		// is parsed strictly, as a lenient parse drops what it can't read, which the URL would then lose
		u, err := url.Parse(conn.GetURL())
		var query url.Values
		if err == nil {
			query, err = url.ParseQuery(u.RawQuery)
		}
		if err != nil {
			e.releaseListenKey(ctx, listenKey)
			return fmt.Errorf("error parsing the private websocket URL: %w", err)
		}
		query.Set("listenKey", listenKey)
		u.RawQuery = query.Encode()
		conn.SetURL(u.String())
	}
	if err := conn.Dial(ctx, &gws.Dialer{
		EnableCompression: true,
		ReadBufferSize:    8192,
		WriteBufferSize:   8192,
	}, http.Header{}, nil); err != nil {
		if listenKey != "" {
			// No renewer owns the key until the connection is up, so release it here: the monitor retries a
			// failed connect every few seconds and would otherwise use up the account's listen keys.
			e.releaseListenKey(ctx, listenKey)
		}
		return err
	}
	conn.SetupPingHandler(request.Unset, websocket.PingHandler{
		MessageType: gws.TextMessage,
		Message:     []byte(`{"method": "PING"}`),
		Delay:       time.Second * 20,
	})
	if listenKey != "" {
		// The stream closes 60 minutes after creation unless a keepalive is sent; renew this
		// connection's own key on a timer, but only once the connection is up so a failed dial does
		// not leak the renewer. Counted before it starts, so that a shutdown racing its start waits for
		// it to release the key.
		e.Websocket.Wg.Go(func() { e.keepListenKeyAlive(ctx, conn, listenKey) })
	}
	return nil
}

// Subscribe subscribes to spot channels. MEXC serves a private channel only over a connection dialled with a listen
// key, which wsDial adds to the connection's URL, so a batch holding one is refused whole on a connection whose URL
// carries none
func (e *Exchange) Subscribe(ctx context.Context, conn websocket.Connection, channelsToSubscribe subscription.List) error {
	if slices.ContainsFunc(channelsToSubscribe, isPrivateChannel) && (!e.Websocket.CanUseAuthenticatedEndpoints() || !hasListenKey(conn)) {
		return errNoListenKey
	}
	return e.handleSubscription(ctx, conn, "SUBSCRIPTION", channelsToSubscribe)
}

// hasListenKey reports whether a connection's URL carries a listen key, as wsDial adds the key it dials with to the URL
func hasListenKey(conn websocket.Connection) bool {
	u, err := url.Parse(conn.GetURL())
	return err == nil && u.Query().Get("listenKey") != ""
}

// Unsubscribe unsubscribes to a channel
func (e *Exchange) Unsubscribe(ctx context.Context, conn websocket.Connection, channelsToSubscribe subscription.List) error {
	return e.handleSubscription(ctx, conn, "UNSUBSCRIPTION", channelsToSubscribe)
}

func assetTypeToString(assetType asset.Item) string {
	if assetType != asset.Spot {
		return ""
	}
	return strings.ToLower(assetType.String())
}

func channelName(s *subscription.Subscription) string {
	if s.Asset == asset.Spot {
		switch s.Channel {
		case subscription.TickerChannel:
			return channelBookTicker
		case subscription.OrderbookChannel:
			return channelLimitDepthV3
		case subscription.AllTradesChannel:
			return channelAggregatedDealsV3
		case subscription.CandlesChannel:
			return channelKlineV3
		case subscription.MyTradesChannel:
			return channelPrivateDealsV3
		case subscription.MyOrdersChannel:
			return channelPrivateOrdersAPI
		case subscription.MyAccountChannel:
			return channelAccountV3
		}
	}
	return s.Channel
}

var defaultSubscriptions = subscription.List{
	{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 20},
	{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.FifteenMin},
	{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Interval: kline.HundredMilliseconds},
	// bookTicker (above) carries only the best bid/offer; miniTicker carries last/high/low/volume.
	// Both feed the same ticker.Price: without the second one the websocket ticker would suppress
	// the REST ticker sync and freeze last/high/low/volume at their last polled value.
	{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3},
	{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel, Interval: kline.HundredMilliseconds},

	{Enabled: true, Asset: asset.Spot, Channel: subscription.MyTradesChannel, Authenticated: true},
	{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true},
	{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel, Authenticated: true},

	{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
	{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel, Levels: futuresDefaultDepthLevels},
	{Enabled: true, Asset: asset.Futures, Channel: subscription.AllTradesChannel},
	{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.FifteenMin},
	{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true},
	{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, Authenticated: true},
	{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Authenticated: true},
	{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel, Authenticated: true},
}

// generateSubscriptions returns the configured subscriptions, each expanded on its own so that one which can't be, such
// as a futures channel or interval the venue doesn't serve, leaves the others. Why one failed is returned with
// websocket.ErrSubscriptionPartial when reports names it, or for every one when reports is nil, so that one connection
// reports each failure
func (e *Exchange) generateSubscriptions(reports func(*subscription.Subscription) bool) (subscription.List, error) {
	var subs subscription.List
	var errs error
	for _, s := range e.Features.Subscriptions {
		expanded, err := subscription.List{s}.ExpandTemplates(e)
		if err != nil {
			if reports == nil || reports(s) {
				errs = common.AppendError(errs, err)
			}
			continue
		}
		subs = append(subs, expanded...)
	}
	if errs != nil {
		return subs, fmt.Errorf("%w: %w", websocket.ErrSubscriptionPartial, errs)
	}
	return subs, nil
}

// isSpotSubscription reports whether a configured subscription is expanded with the spot template, as every one but a
// futures one is, one for every asset included, so that the spot connections report its failure to expand
func isSpotSubscription(s *subscription.Subscription) bool {
	return s.Asset != asset.Futures
}

// isPrivateChannel reports whether an expanded subscription is to a private channel, which is only served
// over a connection dialled with a listen key. It goes by the qualified channel rather than the
// Authenticated flag, which a configured subscription can leave out.
func isPrivateChannel(s *subscription.Subscription) bool {
	switch wsChannelName(s.QualifiedChannel) {
	case channelAccountV3, channelPrivateDealsV3, channelPrivateOrdersAPI:
		return true
	}
	return false
}

// generatePublicSubscriptions returns the configured subscriptions to the public spot channels. Of the spot subscriptions
// which can't be expanded it reports those without the Authenticated flag; the private connection reports the others,
// which are only expanded when it can be used
func (e *Exchange) generatePublicSubscriptions(_ context.Context) (subscription.List, error) {
	subs, err := e.generateSubscriptions(func(s *subscription.Subscription) bool { return isSpotSubscription(s) && !s.Authenticated })
	return slices.DeleteFunc(subs, func(s *subscription.Subscription) bool { return s.Asset != asset.Spot || isPrivateChannel(s) }), err
}

// generatePrivateSubscriptions returns the configured subscriptions to the private spot channels, none unless the
// authenticated websocket can be used, and reports the spot subscriptions with the Authenticated flag which can't be
// expanded. A private channel is subscribed without the pairs, levels or interval a subscription names, so each is
// subscribed once, as first configured: the subscriptions then share one connection and its listen key, whose pushes
// are relayed once. A connect dials the private connection only for the subscriptions this returns, so during one it
// also mints the listen key that connection needs, and a key it can't mint leaves the connection undialled for that
// connect, with the reason, rather than dialled without one
func (e *Exchange) generatePrivateSubscriptions(ctx context.Context) (subscription.List, error) {
	if !e.Websocket.CanUseAuthenticatedEndpoints() {
		return nil, nil
	}
	subs, err := e.generateSubscriptions(func(s *subscription.Subscription) bool { return isSpotSubscription(s) && s.Authenticated })
	channels := make(common.Seen[string])
	subs = slices.DeleteFunc(subs, func(s *subscription.Subscription) bool {
		return s.Asset != asset.Spot || !isPrivateChannel(s) || channels.CheckAndRecord(s.QualifiedChannel)
	})
	if len(subs) == 0 || !e.Websocket.IsConnecting() {
		return subs, err
	}
	// A key left from an earlier connect is released before another is minted, as MEXC caps the keys an account holds
	if stale := e.pendingListenKey.Swap(nil); stale != nil {
		e.releaseListenKey(ctx, *stale)
	}
	listenKey, keyErr := e.mintListenKey(ctx)
	if keyErr != nil {
		return nil, common.AppendError(err, fmt.Errorf("%w: %w", websocket.ErrSubscriptionPartial, keyErr))
	}
	e.pendingListenKey.Store(&listenKey)
	return subs, err
}

// GetSubscriptionTemplate returns a subscription channel template
func (e *Exchange) GetSubscriptionTemplate(s *subscription.Subscription) (*template.Template, error) {
	if s != nil && s.Asset == asset.Futures {
		return e.futuresSubscriptionTemplate()
	}
	return template.New("master.tmpl").
		Funcs(template.FuncMap{
			"channelName":       channelName,
			"channelSuffix":     channelSuffix,
			"assetTypeToString": assetTypeToString,
			"wsIntervalString":  wsIntervalString,
			"isSymbolChannel":   isSymbolChannel,
			"formatPair":        e.FormatExchangeCurrency,
		}).
		Parse(subscriptionTemplateText)
}

// wsIntervalString returns the spot websocket's name for a subscription's interval. It refuses an interval with no
// websocket name, one of less than a minute for the kline channel, whose candles last a minute or more, and one of a
// minute or more for any other channel, as the book ticker and deals channels take update intervals
func wsIntervalString(s *subscription.Subscription) (string, error) {
	if name := channelName(s); (name == channelKlineV3) != (s.Interval >= kline.OneMin) {
		return "", fmt.Errorf("%w: %s for %s", kline.ErrUnsupportedInterval, s.Interval, name)
	}
	return intervalToString(s.Interval, true)
}

// wsChannelName returns the channel name of a qualified push channel. MEXC qualifies a channel as
// "spot@<name>[@<extra>...]": a public channel carries an interval and/or a symbol after the name,
// a private channel carries nothing. The name must be read from the decoded frame: splitting the
// raw protobuf bytes on "@" returns the name glued to the binary body whenever nothing follows it,
// which matched no case and made every private channel unroutable.
func wsChannelName(qualifiedChannel string) string {
	parts := strings.Split(qualifiedChannel, "@")
	if len(parts) < 2 {
		return ""
	}
	return parts[1]
}

// wsUnhandled reports a frame the handler has no mapping for
func (e *Exchange) wsUnhandled(ctx context.Context, respRaw []byte) error {
	return e.Websocket.DataHandler.Send(ctx, websocket.UnhandledMessageWarning{
		Message: string(respRaw) + websocket.UnhandledMessage,
	})
}

// isSymbolChannel reports whether a channel is subscribed per symbol. The private channels and the
// all-symbols miniTickers channel carry no symbol.
func isSymbolChannel(channel string) bool {
	return !slices.Contains([]string{channelAccountV3, channelPrivateDealsV3, channelPrivateOrdersAPI, channelMiniTickersV3}, channel)
}

// channelSuffix returns the trailing element a channel requires after the symbol, or after the channel
// name when it carries no symbol, if any
func channelSuffix(channel string) string {
	if channel == channelMiniTickerV3 || channel == channelMiniTickersV3 {
		return "@" + miniTickerTimezone
	}
	return ""
}

// subscriptionAccepted reports whether MEXC actually accepted the subscribe or unsubscribe request.
// MEXC answers a rejected request with code 0 and an error text in msg (measured live:
// `code=0 msg="Not Subscribed successfully! [<channel>]. Reason: Blocked!"`), so the code alone
// cannot distinguish success from failure. Both the subscribe and unsubscribe acknowledgements echo
// the qualified channel back verbatim; anything else (including an unsubscribe reply that does not
// name the channel) is a rejection, so treating it as accepted would drop a still-live channel.
func subscriptionAccepted(method, qualifiedChannel, msg string) bool {
	return (method == "SUBSCRIPTION" || method == "UNSUBSCRIPTION") && msg == qualifiedChannel
}

func (e *Exchange) handleSubscription(ctx context.Context, conn websocket.Connection, method string, subs subscription.List) error {
	var confirmed, rejected subscription.List
	for s := range subs {
		id := e.MessageSequence()
		data, err := conn.SendMessageReturnResponse(ctx, request.UnAuth, id, &WebsocketSubscriptionRequest{
			ID:     id,
			Method: method,
			Params: []string{subs[s].QualifiedChannel},
		})
		if err != nil {
			return err
		}
		var resp *WebsocketSubscriptionResponse
		if err := json.Unmarshal(data, &resp); err != nil {
			return err
		} else if resp.Code != 0 || !subscriptionAccepted(method, subs[s].QualifiedChannel, resp.Message) {
			rejected = append(rejected, subs[s])
		} else {
			confirmed = append(confirmed, subs[s])
		}
	}
	// A confirmed request updates the local set either way: an unsubscription removes the channels, a
	// subscription registers them. A rejected channel keeps its previous state - a rejected unsubscribe
	// is still live, a rejected subscription was never stored - and is named in the returned error so
	// the caller is not told the request succeeded. The earlier code returned straight after removing
	// the confirmed unsubscriptions, dropping the rejected ones silently.
	var err error
	if method == "UNSUBSCRIPTION" {
		err = e.Websocket.RemoveSubscriptions(conn, confirmed...)
	} else {
		err = e.Websocket.AddSuccessfulSubscriptions(conn, confirmed...)
	}
	if len(rejected) > 0 {
		err = common.AppendError(err, fmt.Errorf("%w: %s", websocket.ErrSubscriptionFailure, rejected))
	}
	return err
}

// wsSendTime returns the exchange send time of a push frame, falling back to local time when absent
func wsSendTime(w *mexc_proto_types.PushDataV3ApiWrapper) time.Time {
	if st := w.GetSendTime(); st != 0 {
		return time.UnixMilli(st)
	}
	return time.Now()
}

// isSpotPongMessage reports whether the payload is the acknowledgement of {"method":"PING"}.
// It arrives as {"id":0,"code":0,"msg":"PONG"}: id 0 matches no pending request, so without
// this check it would be reported as an unhandled message.
func isSpotPongMessage(respRaw []byte) bool {
	msg, err := jsonparser.GetString(respRaw, "msg")
	return err == nil && strings.EqualFold(msg, wsPongMessage)
}

// WebsocketHandleData will read websocket raw data and pass to appropriate handler
func (e *Exchange) WebsocketHandleData(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	if strings.HasPrefix(string(respRaw), "{") {
		if isSpotPongMessage(respRaw) {
			return nil
		}
		if id, err := jsonparser.GetInt(respRaw, "id"); err == nil {
			if !conn.IncomingWithData(id, respRaw) {
				return e.wsUnhandled(ctx, respRaw)
			}
		}
		// Ignore json messages which doesn't have an ID.
		return nil
	}
	result := &mexc_proto_types.PushDataV3ApiWrapper{}
	if err := proto.Unmarshal(respRaw, result); err != nil {
		return err
	}
	switch wsChannelName(result.GetChannel()) {
	case channelBookTicker:
		return e.wsHandleBookTicker(ctx, respRaw, result)
	case channelMiniTickerV3:
		return e.wsHandleMiniTicker(ctx, respRaw, result)
	case channelMiniTickersV3:
		return e.wsHandleMiniTickers(ctx, respRaw, result)
	case channelAggregatedDealsV3:
		return e.wsHandleAggregatedDeals(ctx, respRaw, result)
	case channelKlineV3:
		return e.wsHandleKline(ctx, respRaw, result)
	case channelLimitDepthV3:
		return e.wsHandleLimitDepth(ctx, respRaw, result)
	case channelBookTickerBatch:
		return e.wsHandleBookTickerBatch(ctx, respRaw, result)
	case channelAccountV3:
		return e.wsHandlePrivateAccount(ctx, respRaw, result)
	case channelPrivateDealsV3:
		return e.wsHandlePrivateDeals(ctx, respRaw, result)
	case channelPrivateOrdersAPI:
		return e.wsHandlePrivateOrders(ctx, respRaw, result)
	default:
		return e.wsUnhandled(ctx, respRaw)
	}
}

const subscriptionTemplateText = `
{{- with $name := channelName $.S }}
		{{- if isSymbolChannel $name -}}
			{{- range $asset, $pairs := $.AssetPairs }}
				{{- if (gt $.S.Interval 0) }}
					{{- range $p := $pairs -}}
						{{- if  (eq $name "public.kline.v3.api.pb") -}}
							{{- assetTypeToString $asset }}@{{- $name -}}@{{- formatPair $p $asset }}@{{- wsIntervalString $.S}}
						{{- else }}
							{{- assetTypeToString $asset }}@{{- $name -}}@{{- wsIntervalString $.S}}@{{- formatPair $p $asset }}
						{{- end }}
						{{- $.PairSeparator }}
					{{- end }}
				{{- else if (gt $.S.Levels 0) }}
					{{- range $p := $pairs -}}
						{{- assetTypeToString $asset }}@{{- $name -}}@{{- formatPair $p $asset }}@{{ $.S.Levels }}
						{{- $.PairSeparator }}
					{{- end }}
				{{- else }}
					{{- range $p := $pairs -}}
						{{- assetTypeToString $asset }}@{{- $name -}}@{{- formatPair $p $asset }}{{- channelSuffix $name }}
						{{- $.PairSeparator }}
					{{- end }}
				{{- end }}
				{{- $.AssetSeparator }}
			{{- end }}
	{{- else }}
		{{- assetTypeToString $.S.Asset}}@{{- $name -}}{{- channelSuffix $name }}
	{{- end }}
{{- end }}
`
