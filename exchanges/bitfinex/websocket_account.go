package bitfinex

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/buger/jsonparser"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

// wsWalletCalcWait is how long a wallet's calc request goes unanswered before its next update asks again, as Bitfinex can
// answer calc requests sent too quickly with an error rather than a calculation; it performs at most 8 calculations a
// second, and a request holds up to 30
const wsWalletCalcWait = 10 * time.Second

// wsWalletCalcs holds the wallets Bitfinex has been asked to calculate the available balances of, by their calc request
// names, with when each was asked, until it sends them
type wsWalletCalcs struct {
	mu      sync.Mutex
	pending map[string]time.Time
}

// newWebsocketWalletCalcs returns calc requests holding no wallet
func newWebsocketWalletCalcs() *wsWalletCalcs {
	return &wsWalletCalcs{pending: make(map[string]time.Time)}
}

// request returns the calc requests of the wallets not asked about within wsWalletCalcWait, marking them asked
func (w *wsWalletCalcs) request(calcs []string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	asked := make([]string, 0, len(calcs))
	for _, c := range calcs {
		if at, ok := w.pending[c]; !ok || now.Sub(at) >= wsWalletCalcWait {
			w.pending[c] = now
			asked = append(asked, c)
		}
	}
	return asked
}

// done forgets wallets' calc requests, as their available balances have arrived or the requests were not sent
func (w *wsWalletCalcs) done(calcs ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range calcs {
		delete(w.pending, c)
	}
}

// reset forgets every calc request, as a new account connection's snapshot asks again
func (w *wsWalletCalcs) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	clear(w.pending)
}

// accountLogin tracks the account connection's logins. Bitfinex takes the connection's requests, and sends its events, for
// the account it is logged in as, whichever one is configured
type accountLogin struct {
	mu   sync.Mutex
	conn websocket.Connection
	// creds is the first login Bitfinex accepted, or nil before one is. unanswered are those it has yet to reply to, oldest
	// first, as a reply can come long after the login's caller has stopped waiting. waiting is whether the last login's
	// caller still is
	creds      *accounts.Credentials
	unanswered []*accounts.Credentials
	waiting    bool
}

// start records a login a connection is about to send. Bitfinex's replies do not name the login they answer, so another
// account's is refused while one is unanswered. Any is refused until the last one's caller returns: that keeps the record
// in the order sent, and a caller giving up just as its reply arrives would otherwise end the next one's wait. Another
// account's is refused once one is accepted too, as a request for the account logged in may still be on its way. So is a
// closed connection's, as a caller can still hold one a reconnect has replaced, and its login would replace the new
// connection's
func (l *accountLogin) start(conn websocket.Connection, creds *accounts.Credentials) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if isConnectionClosed(conn) {
		return websocket.ErrNotConnected
	}
	if l.conn != conn {
		l.conn, l.creds, l.unanswered, l.waiting = conn, nil, nil, false
	}
	switch {
	case l.creds != nil && !creds.Equal(l.creds), len(l.unanswered) != 0 && !creds.Equal(l.unanswered[0]):
		return fmt.Errorf("%w: the connection has another account's login", errWebsocketAuthentication)
	case l.waiting:
		return fmt.Errorf("%w: another login is in progress", errWebsocketAuthentication)
	}
	l.unanswered, l.waiting = append(l.unanswered, creds), true
	return nil
}

// end records that the caller of a connection's last login has stopped waiting, and drops the login if it was never sent,
// as no reply to it will come
func (l *accountLogin) end(conn websocket.Connection, sent bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != conn {
		return
	}
	l.waiting = false
	if last := len(l.unanswered) - 1; !sent && last >= 0 {
		l.unanswered = l.unanswered[:last]
	}
}

// finish records Bitfinex's reply to a connection's oldest unanswered login. A connection already logged in keeps its
// first login's credentials, as its balances are stored under them when those configured are not for its account
func (l *accountLogin) finish(conn websocket.Connection, accepted bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != conn || len(l.unanswered) == 0 {
		return
	}
	if accepted && l.creds == nil {
		l.creds = l.unanswered[0]
	}
	l.unanswered = l.unanswered[1:]
}

// open reports whether the account connection is open and logged in, as any account
func (l *accountLogin) open() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.creds != nil && !isConnectionClosed(l.conn)
}

// credentials returns the account a connection is logged in as, or nil when it is not, or once a newer connection has
// started a login
func (l *accountLogin) credentials(conn websocket.Connection) *accounts.Credentials {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != conn {
		return nil
	}
	return l.creds
}

// connection returns the account connection, if it is open and logged in as the account of creds
func (l *accountLogin) connection(creds *accounts.Credentials) (websocket.Connection, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil || isConnectionClosed(l.conn) {
		return nil, fmt.Errorf("account %w", websocket.ErrNotConnected)
	}
	if !creds.Equal(l.creds) {
		return nil, fmt.Errorf("%w as the call's account", errWebsocketNotAuthenticated)
	}
	return l.conn, nil
}

// wsHandleAccountEvent handles an event on the account channel, which an authenticated connection receives its
// account's events on: [0, TYPE, DATA]
func (e *Exchange) wsHandleAccountEvent(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	data := wsFrameData(respRaw)
	if len(data) == 0 || data[0] != '"' {
		return fmt.Errorf("%w: %.256s", errWebsocketMalformedFrame, respRaw)
	}
	eventType, _, _, err := jsonparser.Get(data)
	if err != nil {
		return fmt.Errorf("%w: %w: %.256s", errWebsocketMalformedFrame, err, respRaw)
	}
	switch string(eventType) {
	case "hb":
		return nil
	case "n":
		return e.wsHandleNotification(ctx, conn, respRaw)
	case "os":
		return e.wsHandleOrders(ctx, respRaw)
	case "on", "ou", "oc":
		return e.wsHandleOrder(ctx, string(eventType) == "oc", respRaw)
	case "ps":
		return wsRelayAccountSnapshot[PositionResponse](ctx, e, respRaw)
	case "pn", "pu", "pc":
		return wsRelayAccountUpdate[PositionResponse](ctx, e, respRaw)
	case "te", "tu":
		return e.wsHandleAccountTrade(ctx, string(eventType), respRaw)
	case "fos":
		return wsRelayAccountSnapshot[FundingOfferResponse](ctx, e, respRaw)
	case "fon", "fou", "foc":
		return wsRelayAccountUpdate[FundingOfferResponse](ctx, e, respRaw)
	case "fcs", "fls":
		return wsRelayAccountSnapshot[FundingCreditResponse](ctx, e, respRaw)
	case "fcn", "fcu", "fcc", "fln", "flu", "flc":
		return wsRelayAccountUpdate[FundingCreditResponse](ctx, e, respRaw)
	case "fte", "ftu":
		return wsRelayAccountUpdate[AccountFundingTradeResponse](ctx, e, respRaw)
	case "ws", "wu":
		login := e.wsLogin.credentials(conn)
		if login == nil {
			return fmt.Errorf("%w: %s event on a connection without a login", errWebsocketNotAuthenticated, eventType)
		}
		// The balances are those of the account logged in, whatever the context or the exchange holds by now. Credentials
		// configured for that account are used as they are, as REST balances are stored under them and the store keeps an
		// unnamed sub account apart from one named main. The choice goes in the context, as another account can be
		// configured before the store looks it up again
		creds := e.GetDefaultCredentials()
		if !creds.Equal(login) {
			creds = login
		}
		ctx = accounts.DeployCredentialsToContext(ctx, creds)
		if string(eventType) == "ws" {
			return e.wsHandleWallets(ctx, conn, respRaw)
		}
		return e.wsHandleWalletUpdate(ctx, conn, respRaw)
	case "bu":
		return wsRelayAccountUpdate[BalanceInfo](ctx, e, respRaw)
	case "miu":
		return e.wsHandleMarginInfo(ctx, respRaw)
	case "fiu":
		return wsRelayAccountUpdate[FundingInfoResponse](ctx, e, respRaw)
	}
	return e.Websocket.DataHandler.Send(ctx, websocket.UnhandledMessageWarning{Message: e.Name + websocket.UnhandledMessage + string(respRaw)})
}

// wsRelayAccountSnapshot relays a snapshot of the account's records, such as its positions
func wsRelayAccountSnapshot[T any](ctx context.Context, e *Exchange, respRaw []byte) error {
	var f wsTypedFrame[[]T]
	if err := f.UnmarshalJSON(respRaw); err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, f.Data)
}

// wsRelayAccountUpdate relays an update of one of the account's records
func wsRelayAccountUpdate[T any](ctx context.Context, e *Exchange, respRaw []byte) error {
	var f wsTypedFrame[T]
	if err := f.UnmarshalJSON(respRaw); err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, &f.Data)
}

// wsHandleOrders relays the snapshot of the account's open orders
func (e *Exchange) wsHandleOrders(ctx context.Context, respRaw []byte) error {
	var f wsTypedFrame[[]OrderResponse]
	if err := f.UnmarshalJSON(respRaw); err != nil {
		return err
	}
	details := make([]order.Detail, 0, len(f.Data))
	var errs error
	for i := range f.Data {
		d, err := e.orderDetail(&f.Data[i])
		if err != nil {
			errs = common.AppendError(errs, fmt.Errorf("order %d: %w", f.Data[i].ID, err))
			continue
		}
		details = append(details, *d)
	}
	if len(details) > 0 {
		if err := e.Websocket.DataHandler.Send(ctx, details); err != nil {
			errs = common.AppendError(errs, err)
		}
	}
	return errs
}

// wsHandleOrder relays an order placed, updated, or closed by being cancelled or filled
func (e *Exchange) wsHandleOrder(ctx context.Context, closed bool, respRaw []byte) error {
	var f wsTypedFrame[OrderResponse]
	if err := f.UnmarshalJSON(respRaw); err != nil {
		return err
	}
	d, err := e.orderDetail(&f.Data)
	if err != nil {
		return fmt.Errorf("order %d: %w", f.Data.ID, err)
	}
	if closed {
		d.Status = closedOrderStatus(d.Status)
	}
	return e.Websocket.DataHandler.Send(ctx, d)
}

// wsHandleAccountTrade relays a trade one of the account's orders made. Its execution update, which follows with the
// fee, is also relayed as a fill, when the fills feed is on
func (e *Exchange) wsHandleAccountTrade(ctx context.Context, eventType string, respRaw []byte) error {
	var f wsTypedFrame[AccountTradeResponse]
	if err := f.UnmarshalJSON(respRaw); err != nil {
		return err
	}
	// A copy is relayed, as its receiver may change it before the fill is built
	if err := e.Websocket.DataHandler.Send(ctx, new(f.Data)); err != nil {
		return err
	}
	if eventType != "tu" || !e.IsFillsFeedEnabled() {
		return nil
	}
	t := &f.Data
	pair, err := pairFromSymbol(t.Symbol)
	if err != nil {
		return err
	}
	side, err := orderSideFromAmount(t.ExecutedAmount)
	if err != nil {
		return err
	}
	tradeID := strconv.FormatUint(t.ID, 10)
	fd := fill.Data{
		ID:           tradeID,
		Timestamp:    t.ExecutedAt.Time(),
		Exchange:     e.Name,
		AssetType:    orderAsset(t.OrderType, pair),
		CurrencyPair: pair,
		Side:         side,
		OrderID:      strconv.FormatUint(t.OrderID, 10),
		TradeID:      tradeID,
		Price:        t.ExecutedPrice,
		Amount:       math.Abs(t.ExecutedAmount),
	}
	if t.ClientOrderID != 0 {
		fd.ClientOrderID = strconv.FormatUint(t.ClientOrderID, 10)
	}
	return e.Websocket.Fills.Update(fd)
}

// walletAssets are the assets the account's wallets fund, all of which a snapshot of its wallets covers
var walletAssets = []asset.Item{asset.Spot, asset.Margin, asset.MarginFunding, asset.USDTMarginedFutures, asset.CoinMarginedFutures}

// wsHandleWallets stores and relays the snapshot of the account's wallets
func (e *Exchange) wsHandleWallets(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	// A frame without its list of wallets, which decodes as an empty list, cannot show that the account has none
	if _, dataType, _, err := jsonparser.Get(respRaw, "[2]"); err != nil || dataType == jsonparser.Null {
		return fmt.Errorf("%w: %.256s", errWebsocketMalformedFrame, respRaw)
	}
	var f wsTypedFrame[[]WalletResponse]
	if err := f.UnmarshalJSON(respRaw); err != nil {
		return err
	}
	return e.wsStoreWalletSnapshot(ctx, conn, f.Data)
}

// wsStoreWalletSnapshot stores a snapshot of the account's wallets in one save, so that no other save of its balances
// falls between its wallets, and relays it. A snapshot lists every wallet, so the balances stored for wallets it leaves
// out are removed, unless it holds a wallet it cannot read, of an unknown type or without a currency, as it then cannot
// be taken to list every wallet
func (e *Exchange) wsStoreWalletSnapshot(ctx context.Context, conn websocket.Connection, wallets []WalletResponse) error {
	snapshot := make(accounts.SubAccounts, len(walletAssets))
	for i, a := range walletAssets {
		snapshot[i] = accounts.NewSubAccount(a, "")
	}
	calcs := make([]string, 0, len(wallets))
	var errs error
	for i := range wallets {
		w := &wallets[i]
		a, err := walletAsset(w.Type, w.Currency)
		if err != nil {
			errs = common.AppendError(errs, err)
			continue
		}
		if w.Currency.IsEmpty() {
			errs = common.AppendError(errs, fmt.Errorf("%w: %s wallet", currency.ErrCurrencyCodeEmpty, w.Type))
			continue
		}
		calcs = e.wsWalletCalc(w, calcs)
		snapshot[slices.Index(walletAssets, a)].Balances.Set(w.Currency, walletBalance(w))
	}
	if err := e.Accounts.Save(ctx, snapshot, errs == nil); err != nil {
		errs = common.AppendError(errs, err)
	} else if listed := slices.DeleteFunc(snapshot, func(s *accounts.SubAccount) bool { return len(s.Balances) == 0 }); len(listed) > 0 {
		if err := e.Websocket.DataHandler.Send(ctx, listed); err != nil {
			errs = common.AppendError(errs, err)
		}
	}
	return common.AppendError(errs, e.wsRequestWalletCalcs(ctx, conn, calcs))
}

// wsHandleWalletUpdate stores and relays an update of one of the account's wallets
func (e *Exchange) wsHandleWalletUpdate(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	var f wsTypedFrame[WalletResponse]
	if err := f.UnmarshalJSON(respRaw); err != nil {
		return err
	}
	return e.wsStoreWallets(ctx, conn, []WalletResponse{f.Data})
}

// wsStoreWallets stores the balances of wallets, each under the asset its balance funds, and relays them. Bitfinex
// sends no available balance until it has calculated it, so until then none of the wallet is free, and Bitfinex is
// asked to calculate it
func (e *Exchange) wsStoreWallets(ctx context.Context, conn websocket.Connection, wallets []WalletResponse) error {
	subAccts := make(accounts.SubAccounts, 0, len(wallets))
	calcs := make([]string, 0, len(wallets))
	var errs error
	for i := range wallets {
		w := &wallets[i]
		a, err := walletAsset(w.Type, w.Currency)
		if err != nil {
			errs = common.AppendError(errs, err)
			continue
		}
		calcs = e.wsWalletCalc(w, calcs)
		balance, err := e.Accounts.UpdateBalance(ctx, "", a, w.Currency, func(b *accounts.Balance) {
			updated := walletBalance(w)
			b.Total, b.Free, b.Hold = updated.Total, updated.Free, updated.Hold
		})
		if err != nil {
			errs = common.AppendError(errs, err)
			continue
		}
		subAcct := accounts.NewSubAccount(a, "")
		subAcct.Balances.Set(w.Currency, balance)
		subAccts = subAccts.Merge(subAcct)
	}
	if len(subAccts) > 0 {
		if err := e.Websocket.DataHandler.Send(ctx, subAccts); err != nil {
			errs = common.AppendError(errs, err)
		}
	}
	return common.AppendError(errs, e.wsRequestWalletCalcs(ctx, conn, calcs))
}

// wsWalletCalc returns the calc requests with a wallet's added when Bitfinex has yet to calculate its available balance,
// and otherwise forgets any asked for it, as it has arrived
func (e *Exchange) wsWalletCalc(w *WalletResponse, calcs []string) []string {
	calc := "wallet_" + w.Type + "_" + w.Currency.String()
	if w.AvailableBalance == nil {
		return append(calcs, calc)
	}
	e.wsWalletCalcs.done(calc)
	return calcs
}

// wsRequestWalletCalcs asks Bitfinex to calculate the available balances of wallets it has yet to, once each until it
// sends one or the request has gone unanswered for wsWalletCalcWait
func (e *Exchange) wsRequestWalletCalcs(ctx context.Context, conn websocket.Connection, calcs []string) error {
	calcs = e.wsWalletCalcs.request(calcs)
	var errs error
	for batch := range slices.Chunk(calcs, wsMaxCalcRequests) {
		requests := make([][1]string, len(batch))
		for i := range batch {
			requests[i] = [1]string{batch[i]}
		}
		if err := conn.SendJSONMessage(ctx, request.Unset, &wsInput{Type: wsCalc, Data: requests}); err != nil {
			e.wsWalletCalcs.done(batch...)
			errs = common.AppendError(errs, err)
		}
	}
	return errs
}

// wsHandleMarginInfo relays the account's margin summary, or its buying power on a trading pair
func (e *Exchange) wsHandleMarginInfo(ctx context.Context, respRaw []byte) error {
	data, _, _, err := jsonparser.Get(respRaw, "[2]", "[0]")
	if err != nil {
		return fmt.Errorf("%w: %w: %.256s", errWebsocketMalformedFrame, err, respRaw)
	}
	switch string(data) {
	case marginInfoKeyBase:
		return wsRelayAccountUpdate[MarginInfoBaseResponse](ctx, e, respRaw)
	case marginInfoKeySymbol:
		return wsRelayAccountUpdate[MarginInfoSymbolResponse](ctx, e, respRaw)
	}
	return fmt.Errorf("%w: margin info %q: %.256s", errWebsocketMalformedFrame, data, respRaw)
}

// wsHandleNotification passes a notification answering an input request to the request, and relays any other, such as
// a price alert or the notification of a request another client sent
func (e *Exchange) wsHandleNotification(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	var f wsTypedFrame[Notification[json.RawMessage]]
	if err := f.UnmarshalJSON(respRaw); err != nil {
		return err
	}
	if signature := wsNotificationSignature(&f.Data); signature != "" && conn.IncomingWithData(signature, respRaw) {
		return nil
	}
	return e.Websocket.DataHandler.Send(ctx, &f.Data)
}
