package gate

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/log"
)

type futuresAccountKey struct {
	apiKey string
	settle currency.Code
}

type futuresUserIDEntry struct {
	id         string
	fetching   bool
	retryAt    time.Time
	retryDelay time.Duration
}

const (
	initialFuturesAccountRetry = 2 * time.Second
	maxFuturesAccountRetry     = time.Minute
)

var (
	errFuturesUserIDPending      = errors.New("futures account user ID pending")
	errFuturesAccountUnavailable = errors.New("futures account unavailable")
)

// A separate filter keeps outbound API requests on the existing asset connection.
type futuresAccountFilter asset.Item

func (e *Exchange) setupFuturesConnections(cfg *config.Exchange, a asset.Item, endpoint exchange.URL) error {
	wsURL, err := e.API.Endpoints.GetURL(endpoint)
	if err != nil {
		return err
	}
	settle, err := getSettlementCurrency(currency.EMPTYPAIR, a)
	if err != nil {
		return err
	}
	market := websocket.ConnectionSetup{
		URL:                  wsURL,
		ResponseCheckTimeout: cfg.WebsocketResponseCheckTimeout,
		ResponseMaxLimit:     cfg.WebsocketResponseMaxLimit,
		Handler: func(ctx context.Context, conn websocket.Connection, data []byte) error {
			return e.WebsocketHandleFuturesData(ctx, conn, data, a)
		},
		Subscriber:   e.FuturesSubscribe,
		Unsubscriber: e.FuturesUnsubscribe,
		GenerateSubscriptions: func(ctx context.Context) (subscription.List, error) {
			return e.generateFuturesSubscriptions(ctx, a, marketFuturesSubscriptions)
		},
		Connector: func(ctx context.Context, conn websocket.Connection) error {
			return e.WebsocketFuturesConnect(ctx, conn, a)
		},
		MessageFilter: a,
	}

	// Account subscriptions are individually signed. Only the existing USDT API
	// socket sends futures.login. The BTC socket has no API login.
	account := market
	account.MessageFilter = futuresAccountFilter(a)
	account.Authenticated = true
	account.GenerateSubscriptions = func(ctx context.Context) (subscription.List, error) {
		subs, err := e.generateFuturesSubscriptions(ctx, a, accountFuturesSubscriptions)
		if err != nil || len(subs) == 0 {
			return subs, err
		}
		if err := e.cacheFuturesUserID(ctx, settle, fetchInBackground); err != nil {
			if errors.Is(err, errFuturesUserIDPending) {
				err = fmt.Errorf("%w: %w", websocket.ErrSubscriptionDeferred, err)
			}
			return nil, err
		}
		return subs, nil
	}
	if a == asset.USDTMarginedFutures {
		market.Authenticate = e.authenticateFutures
	}
	if err := e.Websocket.SetupNewConnection(&market); err != nil {
		return err
	}
	return e.Websocket.SetupNewConnection(&account)
}

// Bootstrap and PreConnect can warm the cache outside the manager lock.
func (e *Exchange) prepareFuturesUserIDs(ctx context.Context) {
	if !e.Websocket.IsEnabled() || !e.Websocket.CanAttemptAuthentication() {
		return
	}
	if _, err := e.GetCredentials(ctx); err != nil {
		e.Websocket.SetCanUseAuthenticatedEndpoints(false)
		return
	}
	for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
		pairs, err := e.GetEnabledPairs(a)
		if err != nil || len(pairs) == 0 {
			continue
		}
		settle, err := getSettlementCurrency(currency.EMPTYPAIR, a)
		if err != nil {
			continue
		}
		if err := e.cacheFuturesUserID(ctx, settle, fetchBeforeConnect); err != nil && !errors.Is(err, errFuturesUserIDPending) && !errors.Is(err, errFuturesAccountUnavailable) {
			log.Errorf(log.ExchangeSys, "%s: preparing %s futures account user ID: %v", e.Name, settle, err)
		}
	}
}

func (e *Exchange) getFuturesUserID(apiKey string, settle currency.Code) string {
	e.futuresUserIDMu.RLock()
	defer e.futuresUserIDMu.RUnlock()
	return e.futuresUserIDs[futuresAccountKey{apiKey, settle.Upper()}].id
}

type futuresUserIDFetchMode uint8

const (
	fetchBeforeConnect futuresUserIDFetchMode = iota
	fetchInBackground
)

// cacheFuturesUserID lets bootstrap, reconnect and subscription generation share one
// lookup per credential and settlement. Generation runs under the manager lock.
func (e *Exchange) cacheFuturesUserID(ctx context.Context, settle currency.Code, mode futuresUserIDFetchMode) error {
	if settle.IsEmpty() {
		return currency.ErrCurrencyCodeEmpty
	}
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return err
	}
	key := futuresAccountKey{creds.Key, settle.Upper()}
	e.futuresUserIDMu.Lock()
	entry := e.futuresUserIDs[key]
	switch {
	case entry.id != "":
		e.futuresUserIDMu.Unlock()
		return nil
	case entry.fetching || time.Now().Before(entry.retryAt):
		e.futuresUserIDMu.Unlock()
		return fmt.Errorf("%w: %s", errFuturesUserIDPending, settle)
	}
	entry.fetching = true
	if e.futuresUserIDs == nil {
		e.futuresUserIDs = make(map[futuresAccountKey]futuresUserIDEntry)
	}
	e.futuresUserIDs[key] = entry
	e.futuresUserIDMu.Unlock()

	// A credential rotation during the lookup must not put the new key's ID under the old key.
	ctx = accounts.DeployCredentialsToContext(ctx, creds)
	if mode == fetchBeforeConnect {
		return e.fetchFuturesUserID(ctx, key)
	}
	e.Websocket.Wg.Go(func() {
		// Bound the worker even when the connection monitor uses a long-lived context.
		fetchCtx, cancel := context.WithTimeout(ctx, exchange.DefaultHTTPTimeout)
		defer cancel()
		if err := e.fetchFuturesUserID(fetchCtx, key); err != nil && !errors.Is(err, errFuturesAccountUnavailable) {
			log.Errorf(log.ExchangeSys, "%s: fetching %s futures account user ID: %v", e.Name, settle, err)
		}
	})
	return fmt.Errorf("%w: %s", errFuturesUserIDPending, settle)
}

func (e *Exchange) fetchFuturesUserID(ctx context.Context, key futuresAccountKey) error {
	account, err := e.QueryFuturesAccount(ctx, key.settle)
	if err == nil && (account == nil || account.User == 0) {
		err = fmt.Errorf("futures account user ID missing for %s: %w", key.settle, errUserIDRequired)
	}
	e.futuresUserIDMu.Lock()
	defer e.futuresUserIDMu.Unlock()
	if err == nil {
		e.futuresUserIDs[key] = futuresUserIDEntry{id: strconv.FormatUint(account.User, 10)}
		return nil
	}
	entry := e.futuresUserIDs[key]
	entry.fetching = false
	entry.retryDelay = min(maxFuturesAccountRetry, max(initialFuturesAccountRetry, 2*entry.retryDelay))
	entry.retryAt = time.Now().Add(entry.retryDelay)
	e.futuresUserIDs[key] = entry
	return err
}
