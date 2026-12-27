package binance

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/log"
)

const (
	binanceWebsocketAPIURL = "wss://ws-api.binance.com:443/ws-api/v3"
	// spotWebsocketAPI is the message filter of the spot WebSocket API connection
	spotWebsocketAPI = "Spot-Websocket-API"
	// wsAPIResponseMaxLimit is the least time the WebSocket API connection waits for a response. Binance gives a request
	// 10 seconds before answering -1007, execution status unknown, so a shorter wait reports an order Binance may still
	// place as failed, and a caller that retries can place it twice
	wsAPIResponseMaxLimit = 11 * time.Second
)

var (
	errWebsocketAPIRequestFailed         = errors.New("websocket API request failed")
	errOrderListIDRequired               = errors.New("order list ID or client order list ID required")
	errStopPriceOrTrailingDeltaRequired  = errors.New("stop price or trailing delta required")
	errUserDataEventWithoutSubscription  = errors.New("user data event without a subscription ID")
	errUnknownUserDataStreamSubscription = errors.New("unknown user data stream subscription")
)

// websocketAPIConnection keeps the WebSocket API connection for the requests sent on it. Looking the connection up
// through the websocket manager waits on the manager's lock, which connecting and flushing hold while they dial the
// streams, so each order request would wait while a stream connects
type websocketAPIConnection struct {
	mu   sync.RWMutex
	conn websocket.Connection
	// requests counts the requests sent on conn that have not returned, and retired stops conn taking more once a
	// serverShutdown event warns that its server, or the stream server, is about to disconnect. The server still answers
	// what it has, so the connection is closed once those requests return, or responseLimit has passed, rather than
	// failing orders it has placed
	requests      *sync.WaitGroup
	retired       bool
	responseLimit time.Duration
}

// set keeps conn for requests, which wait up to responseLimit for their responses
func (w *websocketAPIConnection) set(conn websocket.Connection, responseLimit time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.conn, w.requests, w.retired, w.responseLimit = conn, new(sync.WaitGroup), false, responseLimit
}

// get returns the connection kept for requests, or nil once it has been retired
func (w *websocketAPIConnection) get() websocket.Connection {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.retired {
		return nil
	}
	return w.conn
}

// kept returns the connection kept for requests, retired or not
func (w *websocketAPIConnection) kept() websocket.Connection {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.conn
}

// acquire returns the connection kept for requests, counting a request in flight on it until release is called, or a
// nil connection once it has been retired
func (w *websocketAPIConnection) acquire() (conn websocket.Connection, release func()) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.conn == nil || w.retired {
		return nil, nil
	}
	w.requests.Add(1)
	return w.conn, w.requests.Done
}

// retire stops conn taking requests, when it is the connection kept for them, and returns a function that waits for the
// requests in flight on it to return, or for their response limit. A second notice for the same connection waits for
// the same requests
func (w *websocketAPIConnection) retire(conn websocket.Connection) (wait func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if conn == nil || w.conn != conn {
		return func() {}
	}
	w.retired = true
	requests, limit := w.requests, w.responseLimit
	return func() {
		returned := make(chan struct{})
		go func() {
			requests.Wait()
			close(returned)
		}()
		timer := time.NewTimer(limit)
		defer timer.Stop()
		select {
		case <-returned:
		case <-timer.C:
		}
	}
}

// assetAccount is the account that credentials sign for, on one of its assets
type assetAccount struct {
	creds accounts.Credentials
	asset asset.Item
}

// userDataStreams maps the WebSocket API connection's User Data Stream subscriptions to the account they were signed
// for, since events only carry their subscription's ID, and are that account's whichever one is configured when they
// arrive
type userDataStreams struct {
	mu sync.Mutex
	// pending maps the request IDs of subscription requests in flight to their account, so the response handler records
	// each subscription before any of its events can be processed. A sent request stays pending until its response or
	// the next connection, since Binance subscribes whatever became of the caller
	pending map[string]assetAccount
	// awaiting holds the pending requests whose senders still wait for their responses. A request that timed out or was
	// cancelled stays pending, for a late response to be recorded, but no longer holds back a retry
	awaiting      map[string]assetAccount
	subscriptions map[uint64]assetAccount
}

// expect registers a subscription request before it is sent
func (u *userDataStreams) expect(requestID string, account *assetAccount) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.pending == nil {
		u.pending = make(map[string]assetAccount)
		u.awaiting = make(map[string]assetAccount)
	}
	u.pending[requestID], u.awaiting[requestID] = *account, *account
}

// returned records that a subscription request's sender stopped waiting for its response
func (u *userDataStreams) returned(requestID string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.awaiting, requestID)
}

// recordResponse records the subscription a successful response to a pending subscription request created
func (u *userDataStreams) recordResponse(requestID string, respRaw []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	account, ok := u.pending[requestID]
	if !ok {
		return
	}
	delete(u.pending, requestID)
	delete(u.awaiting, requestID)
	id, err := parseSubscriptionID(respRaw, "result", "subscriptionId")
	if err != nil {
		return
	}
	if u.subscriptions == nil {
		u.subscriptions = make(map[uint64]assetAccount)
	}
	u.subscriptions[id] = account
}

// parseSubscriptionID returns the subscription ID at path
func parseSubscriptionID(data []byte, path ...string) (uint64, error) {
	raw, _, _, err := jsonparser.Get(data, path...)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(string(raw), 10, 64)
}

// account returns the account of a subscription
func (u *userDataStreams) account(subscriptionID uint64) (assetAccount, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	account, ok := u.subscriptions[subscriptionID]
	return account, ok
}

// has reports whether an account's stream is subscribed, or has a subscription request whose sender awaits its
// response. A request whose sender gave up is not counted, so that a retry subscribes the account instead, for which
// Binance allows one active subscription on a connection
func (u *userDataStreams) has(account *assetAccount) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, subscribed := range u.subscriptions {
		if subscribed == *account {
			return true
		}
	}
	for _, requested := range u.awaiting {
		if requested == *account {
			return true
		}
	}
	return false
}

// remove removes an ended subscription
func (u *userDataStreams) remove(subscriptionID uint64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.subscriptions, subscriptionID)
}

// reset forgets every subscription and subscription request, since they end with their connection
func (u *userDataStreams) reset() {
	u.mu.Lock()
	defer u.mu.Unlock()
	clear(u.pending)
	clear(u.awaiting)
	clear(u.subscriptions)
}

// websocketParams holds a WebSocket API request's parameters as the JSON types the documentation gives them: strings
// (including decimals), integers, booleans and string arrays. A SIGNED request's signature covers the same text
type websocketParams map[string]any

func (p websocketParams) setString(key, value string) {
	if value != "" {
		p[key] = value
	}
}

func (p websocketParams) setUint(key string, value uint64) {
	if value != 0 {
		p[key] = value
	}
}

// setFloat sends a decimal as a string in plain notation, since Binance rejects exponents
func (p websocketParams) setFloat(key string, value float64) {
	if value != 0 {
		p[key] = strconv.FormatFloat(value, 'f', -1, 64)
	}
}

func (p websocketParams) setTime(key string, value time.Time) {
	if !value.IsZero() {
		p[key] = value.UnixMilli()
	}
}

func (p websocketParams) setBool(key string, value bool) {
	if value {
		p[key] = true
	}
}

// signaturePayload returns the parameters as name=value pairs sorted by name and joined by '&', which is what a SIGNED
// request signs; values are not percent-encoded
func (p websocketParams) signaturePayload() (string, error) {
	var sb strings.Builder
	for i, key := range slices.Sorted(maps.Keys(p)) {
		if i > 0 {
			sb.WriteByte('&')
		}
		sb.WriteString(key)
		sb.WriteByte('=')
		switch v := p[key].(type) {
		case string:
			sb.WriteString(v)
		case uint64:
			sb.WriteString(strconv.FormatUint(v, 10))
		case int64:
			sb.WriteString(strconv.FormatInt(v, 10))
		case bool:
			sb.WriteString(strconv.FormatBool(v))
		default:
			// A named string type, such as an enum type, signs as its text, which is how the request sends it
			if rv := reflect.ValueOf(v); rv.Kind() == reflect.String {
				sb.WriteString(rv.String())
				break
			}
			raw, err := json.Marshal(v)
			if err != nil {
				return "", fmt.Errorf("%w %q: %w", errWebsocketAPIRequestFailed, key, err)
			}
			sb.Write(raw)
		}
	}
	return sb.String(), nil
}

// setSymbols sets symbol for one pair and symbols for several, the two forms the market data methods accept
func (e *Exchange) setSymbols(params websocketParams, pairs currency.Pairs) error {
	symbols := make([]string, len(pairs))
	for i := range pairs {
		if pairs[i].IsEmpty() {
			return currency.ErrCurrencyPairEmpty
		}
		var err error
		if symbols[i], err = e.FormatSymbol(pairs[i], asset.Spot); err != nil {
			return err
		}
	}
	switch len(symbols) {
	case 0:
	case 1:
		params["symbol"] = symbols[0]
	default:
		params["symbols"] = symbols
	}
	return nil
}

// setSymbol sets a required symbol
func (e *Exchange) setSymbol(params websocketParams, pair currency.Pair) error {
	if pair.IsEmpty() {
		return currency.ErrCurrencyPairEmpty
	}
	symbol, err := e.FormatSymbol(pair, asset.Spot)
	if err != nil {
		return err
	}
	params["symbol"] = symbol
	return nil
}

// spotWebsocketAPIConnectionSetup returns the setup of the spot WebSocket API connection, which also delivers the spot
// account's User Data Stream. Binance limits WebSocket API requests by the weight pools they share with REST, not by a
// message rate, so the connection has no rate limit of its own and a SIGNED request that has already waited for its
// pool is sent at once
func (e *Exchange) spotWebsocketAPIConnectionSetup(exch *config.Exchange) *websocket.ConnectionSetup {
	return &websocket.ConnectionSetup{
		URL:                      binanceWebsocketAPIURL,
		Connector:                e.WebsocketConnectAPI,
		Authenticate:             e.WebsocketAuthenticateAPI,
		Handler:                  e.wsHandleSpotAPIData,
		MessageFilter:            spotWebsocketAPI,
		ResponseCheckTimeout:     exch.WebsocketResponseCheckTimeout,
		ResponseMaxLimit:         wsAPIResponseLimit(exch),
		SubscriptionsNotRequired: true,
		Optional:                 true,
	}
}

// wsAPIResponseLimit returns how long the WebSocket API connection waits for a response
func wsAPIResponseLimit(exch *config.Exchange) time.Duration {
	return max(exch.WebsocketResponseMaxLimit, wsAPIResponseMaxLimit)
}

// WebsocketConnectAPI connects to the spot WebSocket API and keeps the connection for the requests sent on it
func (e *Exchange) WebsocketConnectAPI(ctx context.Context, conn websocket.Connection) error {
	e.userData.reset()
	e.wsAPI.set(nil, 0)
	dialer := gws.Dialer{
		HandshakeTimeout: e.Config.HTTPTimeout,
		Proxy:            http.ProxyFromEnvironment,
	}
	if err := conn.Dial(ctx, &dialer, http.Header{}, nil); err != nil {
		return fmt.Errorf("%s unable to connect to the WebSocket API: %w", e.Name, err)
	}
	conn.SetupPingHandler(wsConnectionMessageRate, websocket.PingHandler{
		UseGorillaHandler: true,
		MessageType:       gws.PongMessage,
		Delay:             pingDelay,
	})
	e.wsAPI.set(conn, wsAPIResponseLimit(e.Config))
	return nil
}

// WebsocketAuthenticateAPI subscribes the WebSocket API connection to the spot account's User Data Stream when spot is
// enabled. A failure is reported instead of returned, and tried again in the background: an authentication error would
// close the connection, which still serves requests without user data. The stream is that of configuredAccountContext's
// account, while WebsocketSubscribeUserDataStream subscribes its caller's
func (e *Exchange) WebsocketAuthenticateAPI(ctx context.Context, conn websocket.Connection) error {
	ctx = e.configuredAccountContext(ctx)
	if e.CurrencyPairs.IsAssetEnabled(asset.Spot) == nil {
		if _, err := e.subscribeUserDataStream(ctx, conn); err != nil {
			e.reportUserDataStreamError(ctx, asset.Spot, err)
			e.retrySpotUserDataStream(ctx, conn, false)
		}
	}
	return nil
}

// retrySpotUserDataStream subscribes the WebSocket API connection to the spot account's User Data Stream in the
// background, and again after each failure, while the connection is kept for requests and spot is enabled with usable
// credentials, and until a subscription, or a request for one awaiting its response, is recorded for that account
func (e *Exchange) retrySpotUserDataStream(ctx context.Context, conn websocket.Connection, immediately bool) {
	e.retryUserDataSubscription(ctx, conn, asset.Spot, asset.Spot, immediately, func(ctx context.Context) (bool, error) {
		enabled := e.CurrencyPairs.IsAssetEnabled(asset.Spot) == nil
		if e.wsAPI.get() != conn || !enabled || !e.AreCredentialsValid(ctx) {
			return true, nil
		}
		creds, err := e.GetCredentials(ctx)
		if err != nil || e.userData.has(&assetAccount{creds: *creds, asset: asset.Spot}) {
			return true, err
		}
		_, err = e.subscribeUserDataStream(ctx, conn)
		return err == nil, err
	})
}

// reportUserDataStreamError relays why an account's user data stream is unavailable, unless ctx has ended, as it does
// when its connection is shut down
func (e *Exchange) reportUserDataStreamError(ctx context.Context, a asset.Item, err error) {
	if ctx.Err() != nil {
		return
	}
	err = fmt.Errorf("%s %s user data stream unavailable: %w", e.Name, a, err)
	if errSend := e.Websocket.DataHandler.Send(ctx, err); errSend != nil {
		log.Errorf(log.WebsocketMgr, "%s: %s", errSend, err)
	}
}

// IsAPIStreamConnected reports whether the WebSocket API connection is established and taking requests
func (e *Exchange) IsAPIStreamConnected() bool {
	_, release, err := e.acquireWebsocketAPIConnection()
	if err != nil {
		return false
	}
	release()
	return true
}

// wsHandleSpotAPIData routes WebSocket API responses to their requests, and User Data Stream and connection events to
// their handlers
func (e *Exchange) wsHandleSpotAPIData(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	ctx = e.configuredAccountContext(ctx)
	if id, err := jsonparser.GetString(respRaw, "id"); err == nil {
		e.userData.recordResponse(id, respRaw)
		return conn.RequireMatchWithData(id, respRaw)
	}
	event, _, _, err := jsonparser.Get(respRaw, "event")
	if err != nil {
		return fmt.Errorf("%w: %s", errUnhandledMessage, respRaw)
	}
	eventType, err := jsonparser.GetString(event, "e")
	if err != nil {
		return fmt.Errorf("%w: %s", errUnhandledMessage, respRaw)
	}
	if eventType == "serverShutdown" {
		// The WebSocket API connection is optional, so the connection monitor replaces it alone, leaving the streams up
		return e.handleServerShutdown(event, conn, func() error {
			if !isConnected(conn) {
				return nil
			}
			return conn.Shutdown()
		})
	}
	subscriptionID, err := parseSubscriptionID(respRaw, "subscriptionId")
	if err != nil {
		return fmt.Errorf("%w: %s", errUserDataEventWithoutSubscription, respRaw)
	}
	account, ok := e.userData.account(subscriptionID)
	if !ok {
		return fmt.Errorf("%w %d: %s", errUnknownUserDataStreamSubscription, subscriptionID, respRaw)
	}
	switch eventType {
	case "outboundAccountPosition":
		return e.processAccountPosition(accounts.DeployCredentialsToContext(ctx, &account.creds), account.asset, event)
	case "balanceUpdate":
		var resp WebsocketBalanceUpdate
		if err := json.Unmarshal(event, &resp); err != nil {
			return err
		}
		return e.Websocket.DataHandler.Send(ctx, &resp)
	case "executionReport":
		return e.processExecutionReport(ctx, account.asset, event)
	case "listStatus":
		return e.processListStatus(ctx, account.asset, event)
	case "externalLockUpdate":
		var resp WebsocketExternalLockUpdate
		if err := json.Unmarshal(event, &resp); err != nil {
			return err
		}
		return e.Websocket.DataHandler.Send(ctx, &resp)
	case "eventStreamTerminated":
		var resp WebsocketEventStreamTerminated
		if err := json.Unmarshal(event, &resp); err != nil {
			return err
		}
		e.userData.remove(subscriptionID)
		log.Warnf(log.WebsocketMgr, "%s %s user data stream ended at %s, resubscribing", e.Name, account.asset, resp.EventTime.Time())
		// A subscription request waits for its response, which this reader has to deliver, so it is made in the
		// background, and made again should it fail
		e.retrySpotUserDataStream(ctx, conn, true)
		return nil
	default:
		return fmt.Errorf("%w: %s", errUnhandledMessage, respRaw)
	}
}

// processAccountPosition stores the balances of a spot outboundAccountPosition event and relays them, and relays a
// margin event as it is. A margin event carries no borrowing, so after a borrow its free balance would count the loan
// as the account's own, and REST's margin snapshot gives no time to order the two by, so margin balances come from REST
// alone. A spot event is ordered against its account's REST snapshots by account update time: one predating the stored
// snapshot is left out, as the snapshot holds its balances and maybe later ones
func (e *Exchange) processAccountPosition(ctx context.Context, a asset.Item, event []byte) error {
	var resp WebsocketAccountPosition
	if err := json.Unmarshal(event, &resp); err != nil {
		return err
	}
	if a != asset.Spot {
		return e.Websocket.DataHandler.Send(ctx, &resp)
	}
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return err
	}
	o := &e.balanceOrder
	o.mu.Lock()
	defer o.mu.Unlock()
	state := o.stateOf(creds, a)
	// REST gives this time in milliseconds, while the WebSocket API's URL can ask for microseconds
	updated := resp.LastAccountUpdateTime.Time().Truncate(time.Millisecond)
	if len(resp.Balances) == 0 || updated.Before(state.replyTime) {
		return nil
	}
	latest := spotBalanceEvent{updated: updated, number: o.number.Add(1)}
	subAccount := accounts.NewSubAccount(a, "")
	for i := range resp.Balances {
		b := &resp.Balances[i]
		free, locked := b.Free.Float64(), b.Locked.Float64()
		subAccount.Balances.Set(b.Asset, accounts.Balance{Total: free + locked, Free: free, Hold: locked})
		state.events[b.Asset.Item] = latest
	}
	if err := e.saveEventBalances(ctx, subAccount); err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, accounts.SubAccounts{subAccount})
}

// saveEventBalances stores the balances of a user data stream event with one save, so that no read of the account falls
// between the two sides of a trade. A balance that names no asset is left out and its error returned, rather than holding
// back the others: the event is recorded for the currencies it names by then, so an older reply leaves their stored
// balances as they are. The caller holds e.balanceOrder.mu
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

// keepStreamedSpotBalances gives a spot reply the stored balance of each currency that the user data stream reported after
// the reply's account update time, or in its millisecond and since its request, as the reply may then predate the event.
// The same goes for a currency that the reply leaves out. A reply without an update time is left as it is. The caller
// holds e.balanceOrder.mu until the reply is stored
func (e *Exchange) keepStreamedSpotBalances(creds *accounts.Credentials, subAccount *accounts.SubAccount, asOf time.Time, number uint64) {
	if asOf.IsZero() {
		return
	}
	for item, event := range e.balanceOrder.stateOf(creds, asset.Spot).events {
		if event.updated.Before(asOf) || event.updated.Equal(asOf) && event.number < number {
			continue
		}
		c := item.Currency()
		if stored, err := e.Accounts.GetBalance("", creds, asset.Spot, c); err == nil {
			subAccount.Balances.Set(c, stored)
		}
	}
}

// balanceOrder orders the replies to REST balance requests, and spot's against the balance events of its user data
// stream, by the account time they give and then by their number, so that the store keeps the later. The events come
// over one connection, so they are taken in the order they arrive
type balanceOrder struct {
	// number is raised by each request as it is made and by each event as it is stored, which orders those that carry no
	// time or the same one
	number atomic.Uint64
	// mu is held while balances are stored, so that each reply and event is judged against all of those stored before it
	mu     sync.Mutex
	states map[assetAccount]*balanceState
}

// balanceState holds what an account's balances of an asset were last taken from
type balanceState struct {
	// request is the number of the request whose reply was taken last, and replyTime the time the reply gives the account
	request   uint64
	replyTime time.Time
	// events holds the last spot event taken for each currency
	events map[*currency.Item]spotBalanceEvent
}

// spotBalanceEvent holds a spot balance event's account update time and its number
type spotBalanceEvent struct {
	updated time.Time
	number  uint64
}

// stateOf returns the state of an account's asset, adding it on first use. The caller holds o.mu
func (o *balanceOrder) stateOf(creds *accounts.Credentials, a asset.Item) *balanceState {
	account := assetAccount{creds: *creds, asset: a}
	state, ok := o.states[account]
	if !ok {
		state = &balanceState{events: make(map[*currency.Item]spotBalanceEvent)}
		if o.states == nil {
			o.states = make(map[assetAccount]*balanceState)
		}
		o.states[account] = state
	}
	return state
}

// allocationMatchType is the match type of a fill that smart order routing (SOR) makes by allocation rather than by a
// trade
const allocationMatchType = "ONE_PARTY_TRADE_REPORT"

// processExecutionReport relays an executionReport event as an order update
func (e *Exchange) processExecutionReport(ctx context.Context, a asset.Item, event []byte) error {
	var resp WebsocketExecutionReport
	if err := json.Unmarshal(event, &resp); err != nil {
		return err
	}
	pair, err := e.userDataPair(resp.Symbol, a)
	if err != nil {
		return err
	}
	orderID := strconv.FormatUint(resp.OrderID, 10)
	status, err := stringToOrderStatus(resp.CurrentOrderStatus)
	if err != nil {
		return e.Websocket.DataHandler.Send(ctx, order.ClassificationError{Exchange: e.Name, OrderID: orderID, Err: err})
	}
	oType, err := stringToSpotOrderType(resp.OrderType)
	if err != nil {
		return e.Websocket.DataHandler.Send(ctx, order.ClassificationError{Exchange: e.Name, OrderID: orderID, Err: err})
	}
	if a == asset.Spot {
		// Margin's order queries carry no trailing delta, so its trailing stops keep one type here and there
		oType = trailingOrderType(oType, resp.TrailingDeltaInBasisPoints)
	}
	side, err := order.StringToOrderSide(string(resp.Side))
	if err != nil {
		return e.Websocket.DataHandler.Send(ctx, order.ClassificationError{Exchange: e.Name, OrderID: orderID, Err: err})
	}
	tif, err := order.StringToTimeInForce(string(resp.TimeInForce))
	if err != nil {
		return e.Websocket.DataHandler.Send(ctx, order.ClassificationError{Exchange: e.Name, OrderID: orderID, Err: err})
	}
	clientOrderID := resp.ClientOrderID
	if status == order.Cancelled {
		// A cancellation reports the cancel request's ID in c and the order's own ID in C
		clientOrderID = resp.OriginalClientOrderID
	}
	detail := &order.Detail{
		Price:                resp.OrderPrice.Float64(),
		Amount:               resp.OrderQuantity.Float64(),
		TriggerPrice:         resp.StopPrice.Float64(),
		AverageExecutedPrice: averagePrice(resp.CumulativeQuoteAssetTransactedQuantity, resp.CumulativeFilledQuantity),
		QuoteAmount:          resp.QuoteOrderQuantity.Float64(),
		ExecutedAmount:       resp.CumulativeFilledQuantity.Float64(),
		RemainingAmount:      spotRemainingAmount(resp.OrderQuantity, resp.CumulativeFilledQuantity, resp.PreventedQuantity),
		Cost:                 resp.CumulativeQuoteAssetTransactedQuantity.Float64(),
		CostAsset:            pair.Quote,
		FeeAsset:             resp.CommissionAsset,
		Exchange:             e.Name,
		OrderID:              orderID,
		ClientOrderID:        clientOrderID,
		Type:                 oType,
		Side:                 side,
		Status:               status,
		AssetType:            a,
		Date:                 resp.OrderCreationTime.Time(),
		LastUpdated:          resp.TransactionTime.Time(),
		CloseTime:            timeIfClosed(status, resp.TransactionTime.Time()),
		Pair:                 pair,
		TimeInForce:          spotTimeInForce(oType, tif),
	}
	if resp.CurrentExecutionType == "TRADE" {
		tid := strconv.FormatInt(resp.TradeID, 10)
		if resp.MatchType == allocationMatchType {
			// Allocations are not trades: order replies give each one trade ID -1, so its allocation ID tells it apart
			tid = "alloc-" + strconv.FormatUint(resp.AllocationID, 10)
		}
		// An order event's fee is its trade's commission: see docs/WS_ORDER_EVENTS.md
		detail.Fee = resp.CommissionAmount.Float64()
		detail.Trades = []order.TradeHistory{{
			Price:     resp.LastExecutedPrice.Float64(),
			Amount:    resp.LastExecutedQuantity.Float64(),
			Fee:       detail.Fee,
			FeeAsset:  resp.CommissionAsset.String(),
			Exchange:  e.Name,
			TID:       tid,
			Type:      oType,
			Side:      side,
			Timestamp: resp.TransactionTime.Time(),
			IsMaker:   resp.IsMaker,
			Total:     resp.LastQuoteAssetTransactedQuantity.Float64(),
		}}
	}
	return e.Websocket.DataHandler.Send(ctx, detail)
}

// processListStatus relays a listStatus event, and an OCO order list as the order GCT tracks it: SubmitOrder returns an
// OCO order list by its order list ID, tagged as an order list's, which only this event updates, since the legs'
// executionReport events carry their own order IDs. A REJECT list order status answers a failed placement or
// cancellation rather than reporting the list's state, so it updates no order
func (e *Exchange) processListStatus(ctx context.Context, a asset.Item, event []byte) error {
	var resp WebsocketListStatus
	if err := json.Unmarshal(event, &resp); err != nil {
		return err
	}
	list := resp // As a consumer may change the event it receives
	if err := e.Websocket.DataHandler.Send(ctx, &resp); err != nil {
		return err
	}
	if list.ContingencyType != oneCancelsTheOtherContingencyType || list.ListOrderStatus == "REJECT" {
		return nil
	}
	pair, err := e.userDataPair(list.Symbol, a)
	if err != nil {
		return err
	}
	detail, err := e.orderListDetail(a, list.OrderListID, list.ListClientOrderID, list.ListOrderStatus, list.TransactionTime.Time(), pair)
	if err != nil {
		return e.Websocket.DataHandler.Send(ctx, order.ClassificationError{Exchange: e.Name, OrderID: detail.OrderID, Err: err})
	}
	return e.Websocket.DataHandler.Send(ctx, &detail)
}

// acquireWebsocketAPIConnection returns the WebSocket API connection while the websocket is connected, counting a
// request in flight on it until release is called, so that a serverShutdown event closes the connection only once the
// request returns or its response limit passes. The connection kept is the one last connected; connecting the WebSocket
// API again, as the websocket reconnects or as the connection monitor replaces it alone, keeps the new one
func (e *Exchange) acquireWebsocketAPIConnection() (conn websocket.Connection, release func(), err error) {
	if !e.Websocket.IsConnected() {
		return nil, nil, websocket.ErrNotConnected
	}
	conn, release = e.wsAPI.acquire()
	if conn == nil {
		return nil, nil, fmt.Errorf("%w: %s", websocket.ErrNotConnected, spotWebsocketAPI)
	}
	// The websocket counts as connected until its shutdown has closed every connection, and a connection whose reads
	// failed or that was closed stays down until a new one replaces it, so orders go over REST rather than to a closed
	// connection
	if !isConnected(conn) {
		release()
		return nil, nil, fmt.Errorf("%w: %s", websocket.ErrNotConnected, spotWebsocketAPI)
	}
	return conn, release, nil
}

// isConnected reports whether a connection is up, taking one that cannot tell as up
func isConnected(conn websocket.Connection) bool {
	c, ok := conn.(interface{ IsConnected() bool })
	return !ok || c.IsConnected()
}

// SendWebsocketAPIRequest sends a WebSocket API request and decodes its result into result, which may be nil
func (e *Exchange) SendWebsocketAPIRequest(ctx context.Context, epl request.EndpointLimit, method string, params map[string]any, result any) error {
	conn, release, err := e.acquireWebsocketAPIConnection()
	if err != nil {
		return err
	}
	defer release()
	return e.sendWebsocketAPIRequestOn(ctx, conn, epl, &WebsocketAPIRequest{ID: e.MessageID(), Method: method, Params: params}, result)
}

// SendSignedWebsocketAPIRequest signs a WebSocket API request with the API key and secret, sends it and decodes its
// result into result, which may be nil
func (e *Exchange) SendSignedWebsocketAPIRequest(ctx context.Context, epl request.EndpointLimit, method string, params map[string]any, result any) error {
	conn, release, err := e.acquireWebsocketAPIConnection()
	if err != nil {
		return err
	}
	defer release()
	if params == nil {
		params = make(map[string]any)
	}
	if err := e.rateLimitAndSignWebsocketAPIParams(ctx, epl, params); err != nil {
		return err
	}
	return e.sendWebsocketAPIRequestOn(ctx, conn, wsConnectionMessageRate, &WebsocketAPIRequest{ID: e.MessageID(), Method: method, Params: params}, result)
}

// rateLimitAndSignWebsocketAPIParams waits for a SIGNED request's rate limit, then signs it. Binance rejects a
// timestamp older than recvWindow when the request arrives, which a wait after signing could exceed when requests queue
// for a pool. The request is then sent on wsConnectionMessageRate, which finds no limiter on the WebSocket API
// connection, so the pool is charged once
func (e *Exchange) rateLimitAndSignWebsocketAPIParams(ctx context.Context, epl request.EndpointLimit, params websocketParams) error {
	if err := e.Requester.InitiateRateLimit(ctx, epl); err != nil {
		return err
	}
	return e.signWebsocketAPIParams(ctx, params)
}

// signWebsocketAPIParams adds the API key, timestamp and HMAC-SHA256 signature a SIGNED request requires. A signature
// from an earlier attempt is left out of the new one, since Binance verifies the signature over every other parameter
func (e *Exchange) signWebsocketAPIParams(ctx context.Context, params websocketParams) error {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return err
	}
	delete(params, "signature")
	params["apiKey"] = creds.Key
	params["timestamp"] = time.Now().UnixMilli()
	payload, err := params.signaturePayload()
	if err != nil {
		return err
	}
	signature, err := crypto.GetHMAC(crypto.HashSHA256, []byte(payload), []byte(creds.Secret))
	if err != nil {
		return err
	}
	params["signature"] = hex.EncodeToString(signature)
	return nil
}

// sendWebsocketAPIRequestOn sends a WebSocket API request on conn and decodes its result into result, which may be nil
func (e *Exchange) sendWebsocketAPIRequestOn(ctx context.Context, conn websocket.Connection, epl request.EndpointLimit, req *WebsocketAPIRequest, result any) error {
	// The connection writes a request whatever its context, so a request cancelled while it waited, such as an order,
	// must not be sent
	if err := ctx.Err(); err != nil {
		return err
	}
	respRaw, err := conn.SendMessageReturnResponse(ctx, epl, req.ID, req)
	if err != nil {
		return err
	}
	var resp *WebsocketAPIResponse
	if err := json.Unmarshal(respRaw, &resp); err != nil {
		return err
	}
	if resp == nil {
		return fmt.Errorf("%w: %s: %w", errWebsocketAPIRequestFailed, req.Method, common.ErrNoResponse)
	}
	if resp.Error != nil {
		return fmt.Errorf("%w: %s status %d: %w", errWebsocketAPIRequestFailed, req.Method, resp.Status, &APIError{Code: resp.Error.Code, Message: resp.Error.Message, Data: resp.Error.Data})
	}
	if resp.Status != http.StatusOK {
		return fmt.Errorf("%w: %s status %d", errWebsocketAPIRequestFailed, req.Method, resp.Status)
	}
	if result == nil {
		return nil
	}
	if len(resp.Result) == 0 || string(resp.Result) == json.Null {
		return common.ErrNoResponse
	}
	return json.Unmarshal(resp.Result, result)
}

// sendUserDataStreamSubscription sends a User Data Stream subscription request on the endpoint limit epl, recording the
// subscription against the account params were signed for
func (e *Exchange) sendUserDataStreamSubscription(ctx context.Context, conn websocket.Connection, account *assetAccount, epl request.EndpointLimit, method string, params websocketParams, result any) error {
	// A request cancelled before it is sent creates no subscription to wait for
	if err := ctx.Err(); err != nil {
		return err
	}
	req := &WebsocketAPIRequest{ID: e.MessageID(), Method: method, Params: params}
	e.userData.expect(req.ID, account)
	defer e.userData.returned(req.ID)
	return e.sendWebsocketAPIRequestOn(ctx, conn, epl, req, result)
}

// GetWebsocketAveragePrice returns the current average price of a symbol (Current average price)
func (e *Exchange) GetWebsocketAveragePrice(ctx context.Context, symbol currency.Pair) (*WebsocketAveragePriceResponse, error) {
	params := websocketParams{}
	if err := e.setSymbol(params, symbol); err != nil {
		return nil, err
	}
	var resp *WebsocketAveragePriceResponse
	return resp, e.SendWebsocketAPIRequest(ctx, getCurrentAveragePriceRate, "avgPrice", params, &resp)
}

// GetWebsocketOrderbook returns the order book of a symbol (Order book); limit defaults to 100 levels when zero, and
// symbolStatus filters by trading status (TRADING, HALT, BREAK or CANCEL_ONLY) when set
func (e *Exchange) GetWebsocketOrderbook(ctx context.Context, symbol currency.Pair, limit uint64, symbolStatus SymbolStatus) (*OrderBookResponse, error) {
	params := websocketParams{}
	if err := e.setSymbol(params, symbol); err != nil {
		return nil, err
	}
	params.setUint("limit", limit)
	params.setString("symbolStatus", string(symbolStatus))
	var resp *OrderBookResponse
	return resp, e.SendWebsocketAPIRequest(ctx, spotOrderbookLimit(limit), "depth", params, &resp)
}

// GetWebsocketCandlestick returns klines of a symbol (Klines)
func (e *Exchange) GetWebsocketCandlestick(ctx context.Context, arg *WebsocketKlinesRequest) ([]CandleStickResponse, error) {
	return e.getWebsocketKlines(ctx, "klines", arg)
}

func (e *Exchange) getWebsocketKlines(ctx context.Context, method string, arg *WebsocketKlinesRequest) ([]CandleStickResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	interval, err := intervalToString(arg.Interval)
	if err != nil {
		return nil, err
	}
	params["interval"] = interval
	if err := common.StartEndTimeCheckSkipZero(arg.StartTime, arg.EndTime); err != nil {
		return nil, err
	}
	params.setTime("startTime", arg.StartTime)
	params.setTime("endTime", arg.EndTime)
	params.setString("timeZone", arg.TimeZone)
	params.setUint("limit", arg.Limit)
	var resp []CandleStickResponse
	return resp, e.SendWebsocketAPIRequest(ctx, getKlineRate, method, params, &resp)
}

// GetWebsocketRollingWindowPriceChanges returns price change statistics of up to 100 symbols over a custom rolling
// window (Rolling window price change statistics)
func (e *Exchange) GetWebsocketRollingWindowPriceChanges(ctx context.Context, arg *WebsocketRollingWindowTickerRequest) ([]PriceChangeStatsResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if len(arg.Symbols) == 0 {
		return nil, currency.ErrCurrencyPairsEmpty
	}
	if err := checkListLength("symbols", len(arg.Symbols), tickerSymbolsLimit); err != nil {
		return nil, err
	}
	params := websocketParams{}
	if err := e.setSymbols(params, arg.Symbols); err != nil {
		return nil, err
	}
	if arg.WindowSize != 0 {
		windowSize, err := windowSizeToString(arg.WindowSize)
		if err != nil {
			return nil, err
		}
		params["windowSize"] = windowSize
	}
	params.setString("type", string(arg.Type))
	params.setString("symbolStatus", string(arg.SymbolStatus))
	var resp objectOrArray[PriceChangeStatsResponse]
	return resp, e.SendWebsocketAPIRequest(ctx, spotTickerSymbolsLimit(len(arg.Symbols)), "ticker", params, &resp)
}

// windowSizeToString formats a rolling window as a whole number of minutes, hours or days, the units the ticker
// method accepts
func windowSizeToString(windowSize time.Duration) (string, error) {
	const day = 24 * time.Hour
	switch {
	case windowSize >= day && windowSize <= 7*day && windowSize%day == 0:
		return strconv.FormatInt(int64(windowSize/day), 10) + "d", nil
	case windowSize >= time.Hour && windowSize < day && windowSize%time.Hour == 0:
		return strconv.FormatInt(int64(windowSize/time.Hour), 10) + "h", nil
	case windowSize >= time.Minute && windowSize < time.Hour && windowSize%time.Minute == 0:
		return strconv.FormatInt(int64(windowSize/time.Minute), 10) + "m", nil
	}
	return "", fmt.Errorf("%w: %s", errInvalidWindowSize, windowSize)
}

// GetWebsocket24HourPriceChanges returns 24 hour rolling window price change statistics (24hr ticker price change
// statistics); every symbol's when arg.Symbols is empty
func (e *Exchange) GetWebsocket24HourPriceChanges(ctx context.Context, arg *WebsocketTickerRequest) ([]PriceChangeStatsResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	params := websocketParams{}
	if err := e.setSymbols(params, arg.Symbols); err != nil {
		return nil, err
	}
	params.setString("type", string(arg.Type))
	params.setString("symbolStatus", string(arg.SymbolStatus))
	var resp objectOrArray[PriceChangeStatsResponse]
	return resp, e.SendWebsocketAPIRequest(ctx, spotTicker24HourLimit(len(arg.Symbols)), "ticker.24hr", params, &resp)
}

// GetWebsocketSymbolOrderbookTicker returns the best bid and ask of symbols (Symbol order book ticker); every symbol's
// when symbols is empty. symbolStatus filters by trading status (TRADING, HALT, BREAK or CANCEL_ONLY) when set
func (e *Exchange) GetWebsocketSymbolOrderbookTicker(ctx context.Context, symbols currency.Pairs, symbolStatus SymbolStatus) ([]WebsocketBookTickerResponse, error) {
	params := websocketParams{}
	if err := e.setSymbols(params, symbols); err != nil {
		return nil, err
	}
	params.setString("symbolStatus", string(symbolStatus))
	epl := spotOrderbookTickerAllRate
	if len(symbols) == 1 {
		epl = spotBookTickerRate
	}
	var resp objectOrArray[WebsocketBookTickerResponse]
	return resp, e.SendWebsocketAPIRequest(ctx, epl, "ticker.book", params, &resp)
}

// GetWebsocketSymbolPriceTicker returns the latest price of symbols (Symbol price ticker); every symbol's when symbols
// is empty. symbolStatus filters by trading status (TRADING, HALT, BREAK or CANCEL_ONLY) when set
func (e *Exchange) GetWebsocketSymbolPriceTicker(ctx context.Context, symbols currency.Pairs, symbolStatus SymbolStatus) ([]WebsocketPriceTickerResponse, error) {
	params := websocketParams{}
	if err := e.setSymbols(params, symbols); err != nil {
		return nil, err
	}
	params.setString("symbolStatus", string(symbolStatus))
	epl := spotSymbolPriceAllRate
	if len(symbols) == 1 {
		epl = spotSymbolPriceRate
	}
	var resp objectOrArray[WebsocketPriceTickerResponse]
	return resp, e.SendWebsocketAPIRequest(ctx, epl, "ticker.price", params, &resp)
}

// GetWebsocketTradingDayTickers returns price change statistics of up to 100 symbols for the current trading day
// (Trading Day Ticker)
func (e *Exchange) GetWebsocketTradingDayTickers(ctx context.Context, arg *WebsocketTradingDayTickerRequest) ([]PriceChangeStatsResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if len(arg.Symbols) == 0 {
		return nil, currency.ErrCurrencyPairsEmpty
	}
	if err := checkListLength("symbols", len(arg.Symbols), tickerSymbolsLimit); err != nil {
		return nil, err
	}
	params := websocketParams{}
	if err := e.setSymbols(params, arg.Symbols); err != nil {
		return nil, err
	}
	params.setString("timeZone", arg.TimeZone)
	params.setString("type", string(arg.Type))
	params.setString("symbolStatus", string(arg.SymbolStatus))
	var resp objectOrArray[PriceChangeStatsResponse]
	return resp, e.SendWebsocketAPIRequest(ctx, spotTickerSymbolsLimit(len(arg.Symbols)), "ticker.tradingDay", params, &resp)
}

// GetWebsocketAggregatedTrades returns aggregate trades of a symbol (Aggregate trades)
func (e *Exchange) GetWebsocketAggregatedTrades(ctx context.Context, arg *WebsocketAggregatedTradesRequest) ([]AggregatedTradeResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	if err := common.StartEndTimeCheckSkipZero(arg.StartTime, arg.EndTime); err != nil {
		return nil, err
	}
	params.setUint("fromId", arg.FromID)
	params.setTime("startTime", arg.StartTime)
	params.setTime("endTime", arg.EndTime)
	params.setUint("limit", arg.Limit)
	var resp []AggregatedTradeResponse
	return resp, e.SendWebsocketAPIRequest(ctx, aggTradesRate, "trades.aggregate", params, &resp)
}

// GetWebsocketMostRecentTrades returns the most recent trades of a symbol (Recent trades); limit defaults to 500 when
// zero
func (e *Exchange) GetWebsocketMostRecentTrades(ctx context.Context, symbol currency.Pair, limit uint64) ([]RecentTradeResponse, error) {
	params := websocketParams{}
	if err := e.setSymbol(params, symbol); err != nil {
		return nil, err
	}
	params.setUint("limit", limit)
	var resp []RecentTradeResponse
	return resp, e.SendWebsocketAPIRequest(ctx, getRecentTradesListRate, "trades.recent", params, &resp)
}

// GetWebsocketOptimisedCandlestick returns klines of a symbol modified for the presentation of candlestick charts (UI
// Klines)
func (e *Exchange) GetWebsocketOptimisedCandlestick(ctx context.Context, arg *WebsocketKlinesRequest) ([]CandleStickResponse, error) {
	return e.getWebsocketKlines(ctx, "uiKlines", arg)
}

// WebsocketLogOutOfSession forgets the API key a session.logon authenticated the session with (Log out of the session)
func (e *Exchange) WebsocketLogOutOfSession(ctx context.Context) (*WebsocketSessionStatusResponse, error) {
	var resp *WebsocketSessionStatusResponse
	return resp, e.SendWebsocketAPIRequest(ctx, wsSessionRate, "session.logout", nil, &resp)
}

// GetWebsocketSessionStatus returns the WebSocket API session's status, including the API key authenticating it if any
// (Query session status)
func (e *Exchange) GetWebsocketSessionStatus(ctx context.Context) (*WebsocketSessionStatusResponse, error) {
	var resp *WebsocketSessionStatusResponse
	return resp, e.SendWebsocketAPIRequest(ctx, wsSessionRate, "session.status", nil, &resp)
}

// WebsocketCancelOpenOrders cancels every open order of a symbol, including order lists (Cancel open orders)
func (e *Exchange) WebsocketCancelOpenOrders(ctx context.Context, symbol currency.Pair) ([]WebsocketCancelOrderResponse, error) {
	params := websocketParams{}
	if err := e.setSymbol(params, symbol); err != nil {
		return nil, err
	}
	var resp []WebsocketCancelOrderResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, spotCancelRate, "openOrders.cancelAll", params, &resp)
}

// WebsocketCancelExistingOrder cancels an order (Cancel order); cancelling an order list's leg cancels the whole list
func (e *Exchange) WebsocketCancelExistingOrder(ctx context.Context, arg *WebsocketCancelOrderRequest) (*WebsocketCancelOrderResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if arg.OrderID == 0 && arg.OriginalClientOrderID == "" {
		return nil, order.ErrOrderIDNotSet
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	params.setUint("orderId", arg.OrderID)
	params.setString("origClientOrderId", arg.OriginalClientOrderID)
	params.setString("newClientOrderId", arg.NewClientOrderID)
	params.setString("cancelRestrictions", string(arg.CancelRestrictions))
	var resp *WebsocketCancelOrderResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, spotCancelRate, "order.cancel", params, &resp)
}

// WebsocketCancelAndReplaceTradeOrder cancels an order and places a new order in its place (Cancel and replace order)
func (e *Exchange) WebsocketCancelAndReplaceTradeOrder(ctx context.Context, arg *WebsocketCancelReplaceOrderRequest) (*WebsocketCancelReplaceOrderResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if arg.CancelReplaceMode == "" {
		return nil, errCancelReplaceModeRequired
	}
	if arg.CancelOrderID == 0 && arg.CancelOriginalClientOrderID == "" {
		return nil, order.ErrOrderIDNotSet
	}
	if arg.Side == "" {
		return nil, order.ErrSideIsInvalid
	}
	if arg.Type == "" {
		return nil, order.ErrTypeIsInvalid
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	params["cancelReplaceMode"] = arg.CancelReplaceMode
	params.setUint("cancelOrderId", arg.CancelOrderID)
	params.setString("cancelOrigClientOrderId", arg.CancelOriginalClientOrderID)
	params.setString("cancelNewClientOrderId", arg.CancelNewClientOrderID)
	params["side"] = arg.Side
	params["type"] = arg.Type
	params.setString("timeInForce", string(arg.TimeInForce))
	params.setFloat("price", arg.Price)
	params.setFloat("quantity", arg.Quantity)
	params.setFloat("quoteOrderQty", arg.QuoteOrderQuantity)
	params.setString("newClientOrderId", arg.NewClientOrderID)
	params.setString("newOrderRespType", string(arg.NewOrderResponseType))
	params.setFloat("stopPrice", arg.StopPrice)
	params.setUint("trailingDelta", arg.TrailingDeltaInBasisPoints)
	params.setFloat("icebergQty", arg.IcebergQuantity)
	params.setUint("strategyId", arg.StrategyID)
	params.setUint("strategyType", arg.StrategyType)
	params.setString("selfTradePreventionMode", string(arg.SelfTradePreventionMode))
	params.setString("cancelRestrictions", string(arg.CancelRestrictions))
	params.setString("orderRateLimitExceededMode", string(arg.OrderRateLimitExceededMode))
	params.setString("pegPriceType", string(arg.PegPriceType))
	params.setUint("pegOffsetValue", arg.PegOffsetValue)
	params.setString("pegOffsetType", string(arg.PegOffsetType))
	var resp *WebsocketCancelReplaceOrderResponse
	err := e.SendSignedWebsocketAPIRequest(ctx, spotOrderRate, "order.cancelReplace", params, &resp)
	return cancelReplaceOutcome(resp, err)
}

// WebsocketCancelOneCancelsTheOtherOrder cancels an order list (Cancel Order list)
func (e *Exchange) WebsocketCancelOneCancelsTheOtherOrder(ctx context.Context, arg *WebsocketCancelOrderListRequest) (*WebsocketCancelOrderResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if arg.OrderListID == 0 && arg.ListClientOrderID == "" {
		return nil, errOrderListIDRequired
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	params.setUint("orderListId", arg.OrderListID)
	params.setString("listClientOrderId", arg.ListClientOrderID)
	params.setString("newClientOrderId", arg.NewClientOrderID)
	var resp *WebsocketCancelOrderResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, spotCancelRate, "orderList.cancel", params, &resp)
}

// WebsocketPlaceOneCancelsTheOtherOrder places a one-cancels-the-other order list: a LIMIT_MAKER order and a STOP_LOSS
// or STOP_LOSS_LIMIT order, where the activation of one cancels the other (Place new OCO - Deprecated). Binance
// deprecated the method in favour of orderList.place.oco but still serves it
func (e *Exchange) WebsocketPlaceOneCancelsTheOtherOrder(ctx context.Context, arg *WebsocketPlaceOneCancelsTheOtherOrderRequest) (*WebsocketOrderListResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if arg.Side == "" {
		return nil, order.ErrSideIsInvalid
	}
	if arg.Price <= 0 {
		return nil, limits.ErrPriceBelowMin
	}
	if arg.Quantity <= 0 {
		return nil, limits.ErrAmountBelowMin
	}
	if arg.StopPrice <= 0 && arg.TrailingDeltaInBasisPoints == 0 {
		return nil, errStopPriceOrTrailingDeltaRequired
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	params["side"] = arg.Side
	params.setFloat("price", arg.Price)
	params.setFloat("quantity", arg.Quantity)
	params.setString("listClientOrderId", arg.ListClientOrderID)
	params.setString("limitClientOrderId", arg.LimitClientOrderID)
	params.setFloat("limitIcebergQty", arg.LimitIcebergQuantity)
	params.setUint("limitStrategyId", arg.LimitStrategyID)
	params.setUint("limitStrategyType", arg.LimitStrategyType)
	params.setFloat("stopPrice", arg.StopPrice)
	params.setUint("trailingDelta", arg.TrailingDeltaInBasisPoints)
	params.setString("stopClientOrderId", arg.StopClientOrderID)
	params.setFloat("stopLimitPrice", arg.StopLimitPrice)
	params.setString("stopLimitTimeInForce", string(arg.StopLimitTimeInForce))
	params.setFloat("stopIcebergQty", arg.StopIcebergQuantity)
	params.setUint("stopStrategyId", arg.StopStrategyID)
	params.setUint("stopStrategyType", arg.StopStrategyType)
	params.setString("newOrderRespType", string(arg.NewOrderResponseType))
	params.setString("selfTradePreventionMode", string(arg.SelfTradePreventionMode))
	var resp *WebsocketOrderListResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, spotOneCancelsTheOtherOrderRate, "orderList.place", params, &resp)
}

// WebsocketPlaceOneCancelsTheOtherOrderList places a one-cancels-the-other order list of an above and a below order,
// where the activation of one order cancels the other (Place new Order list - OCO). One order must be LIMIT_MAKER,
// TAKE_PROFIT or TAKE_PROFIT_LIMIT and the other STOP_LOSS or STOP_LOSS_LIMIT, and the list counts as two orders
// against the unfilled order count
func (e *Exchange) WebsocketPlaceOneCancelsTheOtherOrderList(ctx context.Context, arg *OneCancelsTheOtherOrderListRequest) (*WebsocketOrderListResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if arg.Side == "" {
		return nil, order.ErrSideIsInvalid
	}
	if arg.Quantity <= 0 {
		return nil, limits.ErrAmountBelowMin
	}
	if arg.Above.Type == "" {
		return nil, fmt.Errorf("%w: aboveType is required", order.ErrTypeIsInvalid)
	}
	if arg.Below.Type == "" {
		return nil, fmt.Errorf("%w: belowType is required", order.ErrTypeIsInvalid)
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	params["side"] = arg.Side
	params.setFloat("quantity", arg.Quantity)
	params.setString("listClientOrderId", arg.ListClientOrderID)
	setWebsocketOneCancelsTheOtherLegParams(params, "above", &arg.Above)
	setWebsocketOneCancelsTheOtherLegParams(params, "below", &arg.Below)
	params.setString("newOrderRespType", string(arg.NewOrderResponseType))
	params.setString("selfTradePreventionMode", string(arg.SelfTradePreventionMode))
	var resp *WebsocketOrderListResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, spotOneCancelsTheOtherOrderRate, "orderList.place.oco", params, &resp)
}

// setWebsocketOneCancelsTheOtherLegParams sets the parameters of an order list's above or below order, which carry the
// order's position as a prefix
func setWebsocketOneCancelsTheOtherLegParams(params websocketParams, leg string, arg *OneCancelsTheOtherOrderListLeg) {
	params[leg+"Type"] = arg.Type
	params.setString(leg+"ClientOrderId", arg.ClientOrderID)
	params.setFloat(leg+"IcebergQty", arg.IcebergQuantity)
	params.setFloat(leg+"Price", arg.Price)
	params.setFloat(leg+"StopPrice", arg.StopPrice)
	params.setUint(leg+"TrailingDelta", arg.TrailingDeltaInBasisPoints)
	params.setString(leg+"TimeInForce", string(arg.TimeInForce))
	params.setUint(leg+"StrategyId", arg.StrategyID)
	params.setUint(leg+"StrategyType", arg.StrategyType)
	params.setString(leg+"PegPriceType", string(arg.PegPriceType))
	params.setString(leg+"PegOffsetType", string(arg.PegOffsetType))
	params.setUint(leg+"PegOffsetValue", arg.PegOffsetValue)
}

// orderParams validates an order.place or order.test request and returns its parameters
func (e *Exchange) orderParams(arg *WebsocketPlaceOrderRequest) (websocketParams, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if arg.Side == "" {
		return nil, order.ErrSideIsInvalid
	}
	if arg.Type == "" {
		return nil, order.ErrTypeIsInvalid
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	params["side"] = arg.Side
	params["type"] = arg.Type
	params.setString("timeInForce", string(arg.TimeInForce))
	params.setFloat("price", arg.Price)
	params.setFloat("quantity", arg.Quantity)
	params.setFloat("quoteOrderQty", arg.QuoteOrderQuantity)
	params.setString("newClientOrderId", arg.NewClientOrderID)
	params.setString("newOrderRespType", string(arg.NewOrderResponseType))
	params.setFloat("stopPrice", arg.StopPrice)
	params.setUint("trailingDelta", arg.TrailingDeltaInBasisPoints)
	params.setFloat("icebergQty", arg.IcebergQuantity)
	params.setUint("strategyId", arg.StrategyID)
	params.setUint("strategyType", arg.StrategyType)
	params.setString("selfTradePreventionMode", string(arg.SelfTradePreventionMode))
	params.setString("pegPriceType", string(arg.PegPriceType))
	params.setUint("pegOffsetValue", arg.PegOffsetValue)
	params.setString("pegOffsetType", string(arg.PegOffsetType))
	return params, nil
}

// WebsocketPlaceNewOrder places an order (Place new order)
func (e *Exchange) WebsocketPlaceNewOrder(ctx context.Context, arg *WebsocketPlaceOrderRequest) (*WebsocketOrderResponse, error) {
	params, err := e.orderParams(arg)
	if err != nil {
		return nil, err
	}
	var resp *WebsocketOrderResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, spotOrderRate, "order.place", params, &resp)
}

// WebsocketTestNewOrder validates an order and the request's signature without sending the order to the matching engine
// (Test new order); the order's commission rates are returned when computeCommissionRates is set, and nil otherwise
func (e *Exchange) WebsocketTestNewOrder(ctx context.Context, arg *WebsocketPlaceOrderRequest, computeCommissionRates bool) (*WebsocketOrderCommissionRatesResponse, error) {
	params, err := e.orderParams(arg)
	if err != nil {
		return nil, err
	}
	if !computeCommissionRates {
		return nil, e.SendSignedWebsocketAPIRequest(ctx, spotDefaultRate, "order.test", params, nil)
	}
	params["computeCommissionRates"] = true
	var resp *WebsocketOrderCommissionRatesResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, testNewOrderWithCommissionRate, "order.test", params, &resp)
}

// wsSOROrderParams validates a sor.order.place or sor.order.test request and returns its parameters
func (e *Exchange) wsSOROrderParams(arg *WebsocketSOROrderRequest) (websocketParams, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if arg.Side == "" {
		return nil, order.ErrSideIsInvalid
	}
	if arg.Type == "" {
		return nil, order.ErrTypeIsInvalid
	}
	if arg.Quantity <= 0 {
		return nil, limits.ErrAmountBelowMin
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	params["side"] = arg.Side
	params["type"] = arg.Type
	params.setString("timeInForce", string(arg.TimeInForce))
	params.setFloat("price", arg.Price)
	params.setFloat("quantity", arg.Quantity)
	params.setString("newClientOrderId", arg.NewClientOrderID)
	params.setString("newOrderRespType", string(arg.NewOrderResponseType))
	params.setFloat("icebergQty", arg.IcebergQuantity)
	params.setUint("strategyId", arg.StrategyID)
	params.setUint("strategyType", arg.StrategyType)
	params.setString("selfTradePreventionMode", string(arg.SelfTradePreventionMode))
	return params, nil
}

// WebsocketPlaceNewSOROrder places an order using smart order routing (Place new order using SOR)
func (e *Exchange) WebsocketPlaceNewSOROrder(ctx context.Context, arg *WebsocketSOROrderRequest) ([]WebsocketSOROrderResponse, error) {
	params, err := e.wsSOROrderParams(arg)
	if err != nil {
		return nil, err
	}
	var resp []WebsocketSOROrderResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, spotOrderRate, "sor.order.place", params, &resp)
}

// WebsocketTestNewOrderUsingSOR validates an order using smart order routing and the request's signature without
// sending the order to the matching engine (Test new order using SOR); the order's commission rates are returned when
// computeCommissionRates is set, and nil otherwise
func (e *Exchange) WebsocketTestNewOrderUsingSOR(ctx context.Context, arg *WebsocketSOROrderRequest, computeCommissionRates bool) (*WebsocketSOROrderCommissionRatesResponse, error) {
	params, err := e.wsSOROrderParams(arg)
	if err != nil {
		return nil, err
	}
	if !computeCommissionRates {
		return nil, e.SendSignedWebsocketAPIRequest(ctx, spotDefaultRate, "sor.order.test", params, nil)
	}
	params["computeCommissionRates"] = true
	var resp *WebsocketSOROrderCommissionRatesResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, testNewOrderWithCommissionRate, "sor.order.test", params, &resp)
}

// WebsocketAccountCommissionRates returns the account's commission rates for a symbol (Account Commission Rates)
func (e *Exchange) WebsocketAccountCommissionRates(ctx context.Context, symbol currency.Pair) (*WebsocketAccountCommissionResponse, error) {
	params := websocketParams{}
	if err := e.setSymbol(params, symbol); err != nil {
		return nil, err
	}
	var resp *WebsocketAccountCommissionResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, getCommissionRate, "account.commission", params, &resp)
}

// WebsocketQueryAccountOrderRateLimits returns the account's unfilled order counts against the order rate limits
// (Unfilled Order Count)
func (e *Exchange) WebsocketQueryAccountOrderRateLimits(ctx context.Context) ([]WebsocketRateLimitResponse, error) {
	var resp []WebsocketRateLimitResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, currentOrderCountUsageRate, "account.rateLimits.orders", nil, &resp)
}

// GetWebsocketAccountInfo returns the account's information and balances (Account information); omitZeroBalances leaves
// out the zero balances
func (e *Exchange) GetWebsocketAccountInfo(ctx context.Context, omitZeroBalances bool) (*AccountResponse, error) {
	params := websocketParams{}
	params.setBool("omitZeroBalances", omitZeroBalances)
	var resp *AccountResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, spotAccountInformationRate, "account.status", params, &resp)
}

// WebsocketQueryAccountOneCancelsTheOtherOrderHistory returns the account's order lists, filtered by time range or
// starting from an order list ID (Account order list history)
func (e *Exchange) WebsocketQueryAccountOneCancelsTheOtherOrderHistory(ctx context.Context, arg *WebsocketOrderListHistoryRequest) ([]OneCancelsTheOtherOrderResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if err := common.StartEndTimeCheckSkipZero(arg.StartTime, arg.EndTime); err != nil {
		return nil, err
	}
	params := websocketParams{}
	params.setUint("fromId", arg.FromID)
	params.setTime("startTime", arg.StartTime)
	params.setTime("endTime", arg.EndTime)
	params.setUint("limit", arg.Limit)
	var resp []OneCancelsTheOtherOrderResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, getAllOneCancelsTheOtherOrdersRate, "allOrderLists", params, &resp)
}

// WebsocketQueryAccountOrderHistory returns the account's orders of a symbol, filtered by time range or starting from
// an order ID (Account order history)
func (e *Exchange) WebsocketQueryAccountOrderHistory(ctx context.Context, arg *WebsocketOrderHistoryRequest) ([]TradeOrderResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	if err := common.StartEndTimeCheckSkipZero(arg.StartTime, arg.EndTime); err != nil {
		return nil, err
	}
	params.setUint("orderId", arg.OrderID)
	params.setTime("startTime", arg.StartTime)
	params.setTime("endTime", arg.EndTime)
	params.setUint("limit", arg.Limit)
	var resp []TradeOrderResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, spotAllOrdersRate, "allOrders", params, &resp)
}

// WebsocketAccountAllocation returns the account's allocations from SOR order placement (Account allocations)
func (e *Exchange) WebsocketAccountAllocation(ctx context.Context, arg *WebsocketAllocationsRequest) ([]WebsocketAllocationResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	if err := common.StartEndTimeCheckSkipZero(arg.StartTime, arg.EndTime); err != nil {
		return nil, err
	}
	params.setTime("startTime", arg.StartTime)
	params.setTime("endTime", arg.EndTime)
	params.setUint("fromAllocationId", arg.FromAllocationID)
	params.setUint("limit", arg.Limit)
	params.setUint("orderId", arg.OrderID)
	var resp []WebsocketAllocationResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, getAllocationsRate, "myAllocations", params, &resp)
}

// WebsocketAccountPreventedMatches returns the account's orders expired by self-trade prevention (Account prevented
// matches)
func (e *Exchange) WebsocketAccountPreventedMatches(ctx context.Context, arg *WebsocketPreventedMatchesRequest) ([]WebsocketPreventedMatchResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if arg.PreventedMatchID == 0 && arg.OrderID == 0 {
		return nil, order.ErrOrderIDNotSet
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	params.setUint("preventedMatchId", arg.PreventedMatchID)
	params.setUint("orderId", arg.OrderID)
	params.setUint("fromPreventedMatchId", arg.FromPreventedMatchID)
	params.setUint("limit", arg.Limit)
	epl := preventedMatchesRate
	if arg.PreventedMatchID == 0 {
		epl = preventedMatchesByOrderIDRate
	}
	var resp []WebsocketPreventedMatchResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, epl, "myPreventedMatches", params, &resp)
}

// WebsocketAccountTradeHistory returns the account's trades of a symbol (Account trade history)
func (e *Exchange) WebsocketAccountTradeHistory(ctx context.Context, arg *WebsocketAccountTradesRequest) ([]WebsocketAccountTradeResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	params := websocketParams{}
	if err := e.setSymbol(params, arg.Symbol); err != nil {
		return nil, err
	}
	if err := common.StartEndTimeCheckSkipZero(arg.StartTime, arg.EndTime); err != nil {
		return nil, err
	}
	params.setUint("orderId", arg.OrderID)
	params.setTime("startTime", arg.StartTime)
	params.setTime("endTime", arg.EndTime)
	params.setUint("fromId", arg.FromID)
	params.setUint("limit", arg.Limit)
	var resp []WebsocketAccountTradeResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, spotAccountTradeListLimit(arg.OrderID), "myTrades", params, &resp)
}

// WebsocketCurrentOpenOneCancelsTheOtherOrders returns the account's open order lists (Current open Order lists)
func (e *Exchange) WebsocketCurrentOpenOneCancelsTheOtherOrders(ctx context.Context) ([]OneCancelsTheOtherOrderResponse, error) {
	var resp []OneCancelsTheOtherOrderResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, getOpenOneCancelsTheOtherListRate, "openOrderLists.status", nil, &resp)
}

// WebsocketCurrentOpenOrders returns the account's open orders of a symbol, or of every symbol when symbol is empty
// (Current open orders)
func (e *Exchange) WebsocketCurrentOpenOrders(ctx context.Context, symbol currency.Pair) ([]TradeOrderResponse, error) {
	return e.wsCurrentOpenOrdersAtRate(ctx, symbol, spotOpenOrdersAllRate)
}

// wsCurrentOpenOrdersAtRate lists open orders over the WebSocket API, drawing on allSymbols for a listing of every
// symbol's, so the listing a cancellation of every symbol's orders makes can draw on the cancel pool
func (e *Exchange) wsCurrentOpenOrdersAtRate(ctx context.Context, symbol currency.Pair, allSymbols request.EndpointLimit) ([]TradeOrderResponse, error) {
	params := websocketParams{}
	epl := allSymbols
	if !symbol.IsEmpty() {
		if err := e.setSymbol(params, symbol); err != nil {
			return nil, err
		}
		epl = spotOpenOrdersSpecificRate
	}
	var resp []TradeOrderResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, epl, "openOrders.status", params, &resp)
}

// WebsocketQueryOneCancelsTheOtherOrder returns an order list by its order list ID or client order list ID (Query Order
// list)
func (e *Exchange) WebsocketQueryOneCancelsTheOtherOrder(ctx context.Context, orderListID uint64, listClientOrderID string) (*OneCancelsTheOtherOrderResponse, error) {
	return e.wsQueryOneCancelsTheOtherOrderAtRate(ctx, orderListID, listClientOrderID, getOneCancelsTheOtherListRate)
}

// wsQueryOneCancelsTheOtherOrderAtRate returns an order list drawing on f, so the lookup an untyped cancellation makes
// can draw on the cancel pool
func (e *Exchange) wsQueryOneCancelsTheOtherOrderAtRate(ctx context.Context, orderListID uint64, listClientOrderID string, f request.EndpointLimit) (*OneCancelsTheOtherOrderResponse, error) {
	if orderListID == 0 && listClientOrderID == "" {
		return nil, errOrderListIDRequired
	}
	params := websocketParams{}
	params.setUint("orderListId", orderListID)
	// The method takes the client order list ID as origClientOrderId
	params.setString("origClientOrderId", listClientOrderID)
	var resp *OneCancelsTheOtherOrderResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, f, "orderList.status", params, &resp)
}

// WebsocketQueryOrder returns an order by its order ID or client order ID (Query order)
func (e *Exchange) WebsocketQueryOrder(ctx context.Context, symbol currency.Pair, orderID uint64, originalClientOrderID string) (*TradeOrderResponse, error) {
	return e.wsQueryOrderAtRate(ctx, symbol, orderID, originalClientOrderID, spotOrderQueryRate)
}

// wsQueryOrderAtRate returns an order drawing on f, so the lookup an untyped cancellation makes can draw on the cancel
// pool
func (e *Exchange) wsQueryOrderAtRate(ctx context.Context, symbol currency.Pair, orderID uint64, originalClientOrderID string, f request.EndpointLimit) (*TradeOrderResponse, error) {
	if orderID == 0 && originalClientOrderID == "" {
		return nil, order.ErrOrderIDNotSet
	}
	params := websocketParams{}
	if err := e.setSymbol(params, symbol); err != nil {
		return nil, err
	}
	params.setUint("orderId", orderID)
	params.setString("origClientOrderId", originalClientOrderID)
	var resp *TradeOrderResponse
	return resp, e.SendSignedWebsocketAPIRequest(ctx, f, "order.status", params, &resp)
}

// WebsocketSubscribeUserDataStream subscribes the WebSocket API connection to the spot account's User Data Stream
// (Subscribe to User Data Stream through signature subscription). It needs no session logon, so it works with every API
// key type
func (e *Exchange) WebsocketSubscribeUserDataStream(ctx context.Context) (*WebsocketUserDataStreamSubscriptionResponse, error) {
	conn, release, err := e.acquireWebsocketAPIConnection()
	if err != nil {
		return nil, err
	}
	defer release()
	return e.subscribeUserDataStream(ctx, conn)
}

func (e *Exchange) subscribeUserDataStream(ctx context.Context, conn websocket.Connection) (*WebsocketUserDataStreamSubscriptionResponse, error) {
	signingCtx, creds, err := e.pinCredentials(ctx)
	if err != nil {
		return nil, err
	}
	params := websocketParams{}
	if err := e.rateLimitAndSignWebsocketAPIParams(signingCtx, userDataStreamSubscribeRate, params); err != nil {
		return nil, err
	}
	var resp *WebsocketUserDataStreamSubscriptionResponse
	return resp, e.sendUserDataStreamSubscription(ctx, conn, &assetAccount{creds: *creds, asset: asset.Spot}, wsConnectionMessageRate, "userDataStream.subscribe.signature", params, &resp)
}
