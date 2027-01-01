package engine

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/stats"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/log"
)

type syncItemType int

// const holds the sync item types
const (
	SyncItemTicker syncItemType = iota
	SyncItemOrderbook
	SyncItemTrade
	SyncManagerName = "exchange_syncer"
	minSyncInterval = time.Second
)

var (
	createdCounter         atomic.Int64
	removedCounter         atomic.Int64
	errNoSyncItemsEnabled  = errors.New("no sync items enabled")
	errUnknownSyncItem     = errors.New("unknown sync item")
	errCouldNotSyncNewData = errors.New("could not sync new data")
)

// SetupSyncManager creates a new CurrencyPairSyncer
func SetupSyncManager(c *config.SyncManagerConfig, exchangeManager iExchangeManager, remoteConfig *config.RemoteControlConfig, websocketRoutineManagerEnabled bool) (*SyncManager, error) {
	if c == nil {
		return nil, fmt.Errorf("%T %w", c, common.ErrNilPointer)
	}

	if !c.SynchronizeOrderbook && !c.SynchronizeTicker && !c.SynchronizeTrades {
		return nil, errNoSyncItemsEnabled
	}
	if exchangeManager == nil {
		return nil, errNilExchangeManager
	}
	if remoteConfig == nil {
		return nil, errNilConfig
	}

	if c.NumWorkers <= 0 {
		c.NumWorkers = config.DefaultSyncerWorkers
	}

	if c.TimeoutREST <= time.Duration(0) {
		c.TimeoutREST = config.DefaultSyncerTimeoutREST
	}

	if c.TimeoutWebsocket <= time.Duration(0) {
		c.TimeoutWebsocket = config.DefaultSyncerTimeoutWebsocket
	}

	if c.FiatDisplayCurrency.IsEmpty() {
		return nil, fmt.Errorf("FiatDisplayCurrency %w", currency.ErrCurrencyCodeEmpty)
	}

	if !c.FiatDisplayCurrency.IsFiatCurrency() {
		return nil, fmt.Errorf("%s %w", c.FiatDisplayCurrency, currency.ErrFiatDisplayCurrencyIsNotFiat)
	}

	if c.PairFormatDisplay == nil {
		return nil, fmt.Errorf("%T %w", c.PairFormatDisplay, common.ErrNilPointer)
	}

	s := &SyncManager{
		config:                         *c,
		remoteConfig:                   remoteConfig,
		exchangeManager:                exchangeManager,
		websocketRoutineManagerEnabled: websocketRoutineManagerEnabled,
		fiatDisplayCurrency:            c.FiatDisplayCurrency,
		format:                         *c.PairFormatDisplay,
		tickerBatchRefreshGuards:       make(map[key.ExchangeAsset]*tickerBatchRefreshGuard),
		restInFlight:                   make(map[string]*atomic.Int64),
		currencyPairs:                  make(map[key.ExchangeAssetPair]*currencyPairSyncAgent),
	}

	log.Debugf(log.SyncMgr,
		"Exchange currency pair syncer config: continuous: %v ticker: %v"+
			" orderbook: %v trades: %v workers: %v verbose: %v timeout REST: %v"+
			" timeout Websocket: %v",
		s.config.SynchronizeContinuously, s.config.SynchronizeTicker, s.config.SynchronizeOrderbook,
		s.config.SynchronizeTrades, s.config.NumWorkers, s.config.Verbose, s.config.TimeoutREST,
		s.config.TimeoutWebsocket)
	s.inService.Add(1)
	return s, nil
}

// IsRunning safely checks whether the subsystem is running
func (m *SyncManager) IsRunning() bool {
	return m != nil && m.started.Load()
}

// Start runs the subsystem
func (m *SyncManager) Start(ctx context.Context) error {
	if m == nil {
		return fmt.Errorf("exchange CurrencyPairSyncer %w", ErrNilSubsystem)
	}
	if !m.started.CompareAndSwap(false, true) {
		return ErrSubSystemAlreadyStarted
	}
	if !m.config.SynchronizeTicker &&
		!m.config.SynchronizeOrderbook &&
		!m.config.SynchronizeTrades {
		return errNoSyncItemsEnabled
	}
	m.shutdown = make(chan bool)
	m.initSyncWG.Add(1)
	m.inService.Done()
	log.Debugln(log.SyncMgr, "Exchange CurrencyPairSyncer started.")
	exchanges, err := m.exchangeManager.GetExchanges()
	if err != nil {
		return err
	}
	m.exchangeCount.Store(int64(len(exchanges)))
	for x := range exchanges {
		exchangeName := exchanges[x].GetName()
		supportsWebsocket := exchanges[x].SupportsWebsocket()
		supportsREST := exchanges[x].SupportsREST()

		if !supportsREST && !supportsWebsocket {
			log.Warnf(log.SyncMgr,
				"Loaded exchange %s does not support REST or Websocket.",
				exchangeName)
			continue
		}

		var usingWebsocket bool
		var usingREST bool
		if m.websocketRoutineManagerEnabled &&
			supportsWebsocket &&
			exchanges[x].IsWebsocketEnabled() {
			usingWebsocket = true
		} else if supportsREST {
			usingREST = true
		}

		assetTypes := exchanges[x].GetAssetTypes(false)
		for y := range assetTypes {
			if exchanges[x].GetBase().CurrencyPairs.IsAssetEnabled(assetTypes[y]) != nil {
				log.Warnf(log.SyncMgr,
					"%s asset type %s is disabled, fetching enabled pairs is paused",
					exchangeName,
					assetTypes[y])
				continue
			}

			wsAssetSupported := exchanges[x].IsAssetWebsocketSupported(assetTypes[y])
			if !wsAssetSupported {
				log.Warnf(log.SyncMgr,
					"%s asset type %s websocket functionality is unsupported, REST fetching only.",
					exchangeName,
					assetTypes[y])
			}
			enabledPairs, err := exchanges[x].GetEnabledPairs(assetTypes[y])
			if err != nil {
				log.Errorf(log.SyncMgr,
					"%s failed to get enabled pairs. Err: %s",
					exchangeName,
					err)
				continue
			}
			for i := range enabledPairs {
				k := key.NewExchangeAssetPair(exchangeName, assetTypes[y], enabledPairs[i])
				if e := m.get(k); e != nil {
					continue
				}

				sBase := syncBase{
					IsUsingREST:      usingREST || !wsAssetSupported,
					IsUsingWebsocket: usingWebsocket && wsAssetSupported,
				}

				m.add(k, sBase)
			}
		}
	}

	if m.initSyncStarted.CompareAndSwap(false, true) {
		if m.config.LogInitialSyncEvents {
			log.Debugf(log.SyncMgr,
				"Exchange CurrencyPairSyncer initial sync started. %d items to process.",
				createdCounter.Load())
		}
		m.initSyncStartTime = time.Now()
	}

	go func() {
		m.initSyncWG.Wait()
		if m.initSyncCompleted.CompareAndSwap(false, true) {
			if m.config.LogInitialSyncEvents {
				log.Debugf(log.SyncMgr, "Exchange CurrencyPairSyncer initial sync is complete.")
				log.Debugf(log.SyncMgr, "Exchange CurrencyPairSyncer initial sync took %v [%v sync items].",
					time.Since(m.initSyncStartTime), createdCounter.Load())
			}

			if !m.config.SynchronizeContinuously {
				log.Debugln(log.SyncMgr, "Exchange CurrencyPairSyncer stopping.")
				err := m.Stop()
				if err != nil {
					log.Errorln(log.SyncMgr, err)
				}
				return
			}
		}
	}()

	if m.initSyncCompleted.Load() && !m.config.SynchronizeContinuously {
		return nil
	}

	for range m.config.NumWorkers {
		go m.worker(ctx)
	}
	m.initSyncWG.Done()
	return nil
}

// Stop shuts down the exchange currency pair syncer
func (m *SyncManager) Stop() error {
	if m == nil {
		return fmt.Errorf("exchange CurrencyPairSyncer %w", ErrNilSubsystem)
	}
	if !m.started.CompareAndSwap(true, false) {
		return fmt.Errorf("exchange CurrencyPairSyncer %w", ErrSubSystemNotStarted)
	}
	close(m.shutdown)
	m.inService.Add(1)
	log.Debugln(log.SyncMgr, "Exchange CurrencyPairSyncer stopped.")
	return nil
}

func (m *SyncManager) get(k key.ExchangeAssetPair) *currencyPairSyncAgent {
	m.mux.Lock()
	defer m.mux.Unlock()

	return m.currencyPairs[k]
}

func (m *SyncManager) getTickerBatchRefreshGuard(k key.ExchangeAsset) *tickerBatchRefreshGuard {
	m.mux.Lock()
	defer m.mux.Unlock()

	guard, ok := m.tickerBatchRefreshGuards[k]
	if !ok {
		guard = new(tickerBatchRefreshGuard)
		m.tickerBatchRefreshGuards[k] = guard
	}
	return guard
}

func newCurrencyPairSyncAgent(k key.ExchangeAssetPair) *currencyPairSyncAgent {
	return &currencyPairSyncAgent{
		Key:      k,
		Pair:     currency.NewPair(k.Base.Currency(), k.Quote.Currency()),
		Created:  time.Now(),
		locks:    make([]sync.Mutex, SyncItemTrade+1),
		polls:    make([]sync.Mutex, SyncItemTrade+1),
		trackers: make([]*syncBase, SyncItemTrade+1),
	}
}

func (m *SyncManager) add(k key.ExchangeAssetPair, s syncBase) *currencyPairSyncAgent {
	m.mux.Lock()
	defer m.mux.Unlock()

	c := newCurrencyPairSyncAgent(k)

	if m.config.SynchronizeTicker {
		s := s
		c.trackers[SyncItemTicker] = &s
	}

	if m.config.SynchronizeOrderbook {
		s := s
		c.trackers[SyncItemOrderbook] = &s
	}

	if m.config.SynchronizeTrades {
		s := s
		c.trackers[SyncItemTrade] = &s
	}

	if m.config.SynchronizeTicker {
		if m.config.Verbose {
			log.Debugf(log.SyncMgr,
				"%s: Added ticker sync item %v: using websocket: %v using REST: %v",
				c.Key.Exchange,
				m.FormatCurrency(c.Pair),
				c.trackers[SyncItemTicker].IsUsingWebsocket,
				c.trackers[SyncItemTicker].IsUsingREST)
		}
		if !m.initSyncCompleted.Load() {
			m.initSyncWG.Add(1)
			createdCounter.Add(1)
		}
	}

	if m.config.SynchronizeOrderbook {
		if m.config.Verbose {
			log.Debugf(log.SyncMgr,
				"%s: Added orderbook sync item %v: using websocket: %v using REST: %v",
				k.Exchange,
				m.FormatCurrency(c.Pair),
				c.trackers[SyncItemOrderbook].IsUsingWebsocket,
				c.trackers[SyncItemOrderbook].IsUsingREST)
		}
		if !m.initSyncCompleted.Load() {
			m.initSyncWG.Add(1)
			createdCounter.Add(1)
		}
	}

	if m.config.SynchronizeTrades {
		if m.config.Verbose {
			log.Debugf(log.SyncMgr,
				"%s: Added trade sync item %v: using websocket: %v using REST: %v",
				k.Exchange,
				m.FormatCurrency(c.Pair),
				c.trackers[SyncItemTrade].IsUsingWebsocket,
				c.trackers[SyncItemTrade].IsUsingREST)
		}
		if !m.initSyncCompleted.Load() {
			m.initSyncWG.Add(1)
			createdCounter.Add(1)
		}
	}

	if m.currencyPairs == nil {
		m.currencyPairs = make(map[key.ExchangeAssetPair]*currencyPairSyncAgent)
	}

	m.currencyPairs[k] = c

	return c
}

// WebsocketUpdate notifies the SyncManager to change the last updated time for a exchange asset pair
// And set IsUsingWebsocket to true. It should be used externally only from websocket updaters
func (m *SyncManager) WebsocketUpdate(exchangeName string, p currency.Pair, a asset.Item, syncType syncItemType, err error) error {
	if m == nil {
		return fmt.Errorf("exchange CurrencyPairSyncer %w", ErrNilSubsystem)
	}
	if !m.started.Load() {
		return fmt.Errorf("exchange CurrencyPairSyncer %w", ErrSubSystemNotStarted)
	}
	if !m.initSyncStarted.Load() {
		return nil
	}

	switch syncType {
	case SyncItemOrderbook:
		if !m.config.SynchronizeOrderbook {
			return nil
		}
	case SyncItemTicker:
		if !m.config.SynchronizeTicker {
			return nil
		}
	case SyncItemTrade:
		if !m.config.SynchronizeTrades {
			return nil
		}
	default:
		return fmt.Errorf("%v %w", syncType, errUnknownSyncItem)
	}

	k := key.NewExchangeAssetPair(exchangeName, a, p)
	c := m.get(k)
	if c == nil {
		return fmt.Errorf("%w for %q %q %q %q %q",
			errCouldNotSyncNewData,
			k.Exchange,
			k.Base,
			k.Quote,
			k.Asset,
			syncType)
	}

	c.locks[syncType].Lock()
	defer c.locks[syncType].Unlock()

	if c.trackers[syncType] == nil {
		c.trackers[syncType] = &syncBase{}
	}
	s := c.trackers[syncType]

	if !s.IsUsingWebsocket {
		s.IsUsingWebsocket = true
		s.IsUsingREST = false
		if m.config.LogSwitchProtocolEvents {
			log.Warnf(log.SyncMgr,
				"%s %s %s: %s Websocket re-enabled, switching from rest to websocket",
				k.Exchange,
				m.FormatCurrency(c.Pair),
				strings.ToUpper(k.Asset.String()),
				syncType,
			)
		}
	}

	return m.update(c, syncType, err)
}

// update notifies the SyncManager to change the last updated time for a exchange asset pair
func (m *SyncManager) update(c *currencyPairSyncAgent, syncType syncItemType, err error) error {
	if syncType < SyncItemTicker || syncType > SyncItemTrade {
		return fmt.Errorf("%v %w", syncType, errUnknownSyncItem)
	}

	s := c.trackers[syncType]

	origHadData := s.HaveData
	s.LastUpdated = time.Now()
	if err != nil {
		s.NumErrors++
	}
	s.HaveData = true
	if !m.initSyncCompleted.Load() && !origHadData {
		removedCount := removedCounter.Add(1)
		if m.config.LogInitialSyncEvents {
			log.Debugf(log.SyncMgr, "%s %s sync complete %v [%d/%d].",
				c.Key.Exchange,
				syncType,
				m.FormatCurrency(c.Pair),
				removedCount,
				createdCounter.Load())
		}
		m.initSyncWG.Done()
	}

	return nil
}

func (m *SyncManager) worker(ctx context.Context) {
	cleanup := func() {
		log.Debugln(log.SyncMgr,
			"Exchange CurrencyPairSyncer worker shutting down.")
	}
	defer cleanup()

	interval := min(greatestCommonDivisor(m.config.TimeoutWebsocket, m.config.TimeoutREST), minSyncInterval)
	t := time.NewTicker(interval)

	for {
		select {
		case <-m.shutdown:
			return
		case <-t.C:
			exchanges, err := m.exchangeManager.GetExchanges()
			if err != nil {
				log.Errorf(log.SyncMgr, "Sync manager cannot get exchanges: %v", err)
				continue
			}
			m.exchangeCount.Store(int64(len(exchanges)))
			for _, e := range exchanges {
				exchangeName := e.GetName()
				supportsREST := e.SupportsREST()
				// TODO: These vars are only used for enabling new pairs, deriving them every cycle is sub-optimal
				var usingREST bool
				var usingWebsocket bool
				if e.SupportsWebsocket() && e.IsWebsocketEnabled() {
					ws, err := e.GetWebsocket()
					if err != nil {
						log.Errorf(log.SyncMgr,
							"%s unable to get websocket pointer. Err: %s",
							exchangeName,
							err)
						usingREST = true
					}

					if ws.IsConnected() {
						usingWebsocket = true
					} else {
						usingREST = true
					}
				} else if supportsREST {
					usingREST = true
				}

				assetTypes := e.GetAssetTypes(true)
				for y := range assetTypes {
					wsAssetSupported := e.IsAssetWebsocketSupported(assetTypes[y])
					enabledPairs, err := e.GetEnabledPairs(assetTypes[y])
					if err != nil {
						log.Errorf(log.SyncMgr,
							"%s failed to get enabled pairs. Err: %s",
							e.GetName(),
							err)
						continue
					}
					for i := range enabledPairs {
						if !m.started.Load() {
							return
						}

						k := key.NewExchangeAssetPair(exchangeName, assetTypes[y], enabledPairs[i])
						c := m.get(k)
						if c == nil {
							c = m.add(k, syncBase{
								IsUsingREST:      usingREST || !wsAssetSupported,
								IsUsingWebsocket: usingWebsocket && wsAssetSupported,
							})
						}

						if m.config.SynchronizeTicker {
							m.syncTicker(ctx, c, e)
						}
						if m.config.SynchronizeOrderbook {
							m.syncOrderbook(ctx, c, e)
						}
						if m.config.SynchronizeTrades {
							m.syncTrades(c)
						}
					}
				}
			}
		}
	}
}

// downgradeToREST switches a pair's item from the websocket to REST once channel has not updated it for the websocket
// timeout, or for REST's where that is shorter and the websocket lacks the channel's subscription
// assumes the item's lock is held
func (m *SyncManager) downgradeToREST(c *currencyPairSyncAgent, e exchange.IBotExchange, item syncItemType, channel string) {
	s := c.trackers[item]
	if !s.IsUsingWebsocket || !e.SupportsREST() {
		return
	}
	timeout := m.config.TimeoutWebsocket
	if w, err := e.GetWebsocket(); err == nil {
		if w.MissingSubscription(channel, c.Key.Asset, c.Pair) {
			timeout = min(timeout, m.config.TimeoutREST)
		} else if item == SyncItemOrderbook && w.IsConnected() {
			// With an active websocket connection, we can assume the orderbook
			// is being updated via the websocket connection, It could be very
			// illiquid. There is no need to fall over to rest.
			return
		}
	}
	if time.Since(s.LastUpdated) <= timeout || time.Since(c.Created) <= timeout {
		return
	}
	s.IsUsingWebsocket = false
	s.IsUsingREST = true
	if m.config.LogSwitchProtocolEvents {
		log.Warnf(log.SyncMgr,
			"%s %s %s: No %s update after %s, switching from websocket to rest",
			c.Key.Exchange,
			m.FormatCurrency(c.Pair),
			strings.ToUpper(c.Key.Asset.String()),
			channel,
			timeout,
		)
	}
}

// pollDue reports whether a pair's item is due a REST request, switching it to REST first if its stream has stopped
func (m *SyncManager) pollDue(c *currencyPairSyncAgent, e exchange.IBotExchange, item syncItemType, channel string) bool {
	c.locks[item].Lock()
	defer c.locks[item].Unlock()
	m.downgradeToREST(c, e, item, channel)
	s := c.trackers[item]
	return s.IsUsingREST && time.Since(s.LastUpdated) > m.config.TimeoutREST
}

func (m *SyncManager) syncTicker(ctx context.Context, c *currencyPairSyncAgent, e exchange.IBotExchange) {
	if !c.polls[SyncItemTicker].TryLock() {
		return
	}
	defer c.polls[SyncItemTicker].Unlock()

	exchangeName := e.GetName()

	if m.pollDue(c, e, SyncItemTicker, subscription.TickerChannel) {
		restCounter, admitted := m.tryAcquireExchangeREST(exchangeName)
		if restCounter != nil {
			defer restCounter.Add(-1)
		}

		var result *ticker.Price
		var err error

		if e.SupportsRESTTickerBatchUpdates() {
			guard := m.getTickerBatchRefreshGuard(key.ExchangeAsset{
				Exchange: c.Key.Exchange,
				Asset:    c.Key.Asset,
			})
			if admitted {
				guard.mux.Lock()
			} else if !guard.mux.TryLock() {
				return
			}
			if guard.lastRequested.IsZero() || time.Since(guard.lastRequested) > m.config.TimeoutREST {
				if !admitted {
					guard.mux.Unlock()
					return
				}
				if m.config.Verbose {
					log.Debugf(log.SyncMgr, "Initialising %s REST ticker batching", exchangeName)
				}
				err = e.UpdateTickers(ctx, c.Key.Asset)
				if err == nil {
					result, err = e.GetCachedTicker(c.Pair, c.Key.Asset)
				}
				guard.lastRequested = time.Now()
				guard.mux.Unlock()
			} else {
				guard.mux.Unlock()
				if m.config.Verbose {
					log.Debugf(log.SyncMgr, "%s Using recent batching cache", exchangeName)
				}
				result, err = e.GetCachedTicker(c.Pair, c.Key.Asset)
			}
		} else {
			if !admitted {
				return
			}
			result, err = e.UpdateTicker(ctx,
				c.Pair,
				c.Key.Asset)
		}
		m.PrintTickerSummary(result, "REST", err)
		c.locks[SyncItemTicker].Lock()
		updateErr := m.update(c, SyncItemTicker, err)
		c.locks[SyncItemTicker].Unlock()
		if updateErr != nil {
			log.Errorln(log.SyncMgr, updateErr)
		}
	}
}

func (m *SyncManager) syncOrderbook(ctx context.Context, c *currencyPairSyncAgent, e exchange.IBotExchange) {
	if !c.polls[SyncItemOrderbook].TryLock() {
		return
	}
	defer c.polls[SyncItemOrderbook].Unlock()

	if m.pollDue(c, e, SyncItemOrderbook, subscription.OrderbookChannel) {
		restCounter, ok := m.tryAcquireExchangeREST(e.GetName())
		if !ok {
			return
		}
		if restCounter != nil {
			defer restCounter.Add(-1)
		}

		result, err := e.UpdateOrderbook(ctx,
			c.Pair,
			c.Key.Asset)
		m.PrintOrderbookSummary(result, "REST", err)
		c.locks[SyncItemOrderbook].Lock()
		updateErr := m.update(c, SyncItemOrderbook, err)
		c.locks[SyncItemOrderbook].Unlock()
		if updateErr != nil {
			log.Errorln(log.SyncMgr, updateErr)
		}
	}
}

func (m *SyncManager) getExchangeRESTCounter(exchangeName string) *atomic.Int64 {
	m.restInFlightMu.Lock()
	defer m.restInFlightMu.Unlock()
	if m.restInFlight == nil {
		m.restInFlight = make(map[string]*atomic.Int64)
	}
	counter, ok := m.restInFlight[exchangeName]
	if !ok {
		counter = &atomic.Int64{}
		m.restInFlight[exchangeName] = counter
	}
	return counter
}

func (m *SyncManager) tryAcquireExchangeREST(exchangeName string) (*atomic.Int64, bool) {
	if m.config.NumWorkers <= 1 {
		return nil, true
	}
	numExchanges := max(1, int(m.exchangeCount.Load()))
	// Allow at least a sixth of the workers, rounded down: the share alone drops to one call once many exchanges are
	// loaded.
	limit := int64(max(1, m.config.NumWorkers/6, m.config.NumWorkers/numExchanges))
	counter := m.getExchangeRESTCounter(exchangeName)
	for {
		cur := counter.Load()
		if cur >= limit {
			return nil, false
		}
		if counter.CompareAndSwap(cur, cur+1) {
			return counter, true
		}
	}
}

func (m *SyncManager) syncTrades(c *currencyPairSyncAgent) {
	if !c.locks[SyncItemTrade].TryLock() {
		return
	}
	defer c.locks[SyncItemTrade].Unlock()

	if time.Since(c.trackers[SyncItemTrade].LastUpdated) > m.config.TimeoutREST {
		err := m.update(c, SyncItemTrade, nil)
		if err != nil {
			log.Errorln(log.SyncMgr, err)
		}
	}
}

func printCurrencyFormat(price float64, displayCurrency currency.Code) string {
	displaySymbol, err := currency.GetSymbolByCurrencyName(displayCurrency)
	if err != nil {
		log.Errorf(log.SyncMgr, "Failed to get display symbol: %s", err)
	}

	return fmt.Sprintf("%s%.8f", displaySymbol, price)
}

func printConvertCurrencyFormat(origPrice float64, origCurrency, displayCurrency currency.Code) string {
	var conv string
	if origPrice > 0 {
		if convFloat, err := currency.ConvertFiat(origPrice, origCurrency, displayCurrency); err != nil {
			conv = "?.??"
		} else {
			conv = fmt.Sprintf("%.2f", convFloat)
		}
	} else {
		conv = "0.00"
	}

	displaySymbol, err := currency.GetSymbolByCurrencyName(displayCurrency)
	if err != nil {
		log.Errorf(log.SyncMgr, "Failed to get display symbol: %s", err)
	}

	origSymbol, err := currency.GetSymbolByCurrencyName(origCurrency)
	if err != nil {
		log.Errorf(log.SyncMgr, "Failed to get original currency symbol for %s: %s",
			origCurrency,
			err)
	}

	return fmt.Sprintf("%s%s %s (%s%.2f %s)",
		displaySymbol,
		conv,
		displayCurrency,
		origSymbol,
		origPrice,
		origCurrency,
	)
}

// PrintTickerSummary outputs the ticker results
func (m *SyncManager) PrintTickerSummary(result *ticker.Price, protocol string, err error) {
	if m == nil || !m.started.Load() {
		return
	}
	if !m.config.SynchronizeTicker {
		return
	}
	if err != nil {
		if err == common.ErrNotYetImplemented {
			log.Warnf(log.SyncMgr, "Failed to get %s ticker. Error: %s",
				protocol,
				err)
			return
		}
		log.Errorf(log.SyncMgr, "Failed to get %s ticker. Error: %s",
			protocol,
			err)
		return
	}

	// ignoring error as not all tickers have volume populated and error is not actionable
	_ = stats.Add(result.ExchangeName, result.Pair, result.AssetType, result.Last, result.BaseVolume)
	if !m.config.LogSyncUpdateEvents {
		return
	}

	if currency.ForexEnabled() &&
		result.Pair.Quote.IsFiatCurrency() &&
		!result.Pair.Quote.Equal(m.fiatDisplayCurrency) &&
		!m.fiatDisplayCurrency.IsEmpty() {
		origCurrency := result.Pair.Quote.Upper()
		log.Infof(log.SyncMgr, "%s %s %s %s TICKER: Last %s Ask %s Bid %s High %s Low %s Volume %.8f",
			result.ExchangeName,
			protocol,
			m.FormatCurrency(result.Pair),
			strings.ToUpper(result.AssetType.String()),
			printConvertCurrencyFormat(result.Last, origCurrency, m.fiatDisplayCurrency),
			printConvertCurrencyFormat(result.Ask, origCurrency, m.fiatDisplayCurrency),
			printConvertCurrencyFormat(result.Bid, origCurrency, m.fiatDisplayCurrency),
			printConvertCurrencyFormat(result.High, origCurrency, m.fiatDisplayCurrency),
			printConvertCurrencyFormat(result.Low, origCurrency, m.fiatDisplayCurrency),
			result.BaseVolume)
	} else {
		if result.Pair.Quote.IsFiatCurrency() &&
			result.Pair.Quote.Equal(m.fiatDisplayCurrency) &&
			!m.fiatDisplayCurrency.IsEmpty() {
			log.Infof(log.SyncMgr, "%s %s %s %s TICKER: Last %s Ask %s Bid %s High %s Low %s Volume %.8f",
				result.ExchangeName,
				protocol,
				m.FormatCurrency(result.Pair),
				strings.ToUpper(result.AssetType.String()),
				printCurrencyFormat(result.Last, m.fiatDisplayCurrency),
				printCurrencyFormat(result.Ask, m.fiatDisplayCurrency),
				printCurrencyFormat(result.Bid, m.fiatDisplayCurrency),
				printCurrencyFormat(result.High, m.fiatDisplayCurrency),
				printCurrencyFormat(result.Low, m.fiatDisplayCurrency),
				result.BaseVolume)
		} else {
			log.Infof(log.SyncMgr, "%s %s %s %s TICKER: Last %.8f Ask %.8f Bid %.8f High %.8f Low %.8f Volume %.8f",
				result.ExchangeName,
				protocol,
				m.FormatCurrency(result.Pair),
				strings.ToUpper(result.AssetType.String()),
				result.Last,
				result.Ask,
				result.Bid,
				result.High,
				result.Low,
				result.BaseVolume)
		}
	}
}

// FormatCurrency is a method that formats and returns a currency pair
// based on the user currency display preferences
func (m *SyncManager) FormatCurrency(cp currency.Pair) string {
	if m == nil || !m.started.Load() {
		return ""
	}
	return m.format.Format(cp)
}

const (
	book = "%s %s %s %s ORDERBOOK: Bids len: %d Amount: %f %s. Total value: %s Asks len: %d Amount: %f %s. Total value: %s"
)

// handleWebsocketDepth records a websocket orderbook update and logs its summary when sync update events are logged,
// reading the book once without copying its levels, and summing its totals only to log them
func (m *SyncManager) handleWebsocketDepth(exchangeName string, d *orderbook.Depth) error {
	logged := m.IsRunning() && m.config.SynchronizeOrderbook && m.config.LogSyncUpdateEvents
	summary, err := d.Summary(logged)
	if err != nil {
		return err
	}
	if m.IsRunning() {
		if err := m.WebsocketUpdate(exchangeName, summary.Pair, summary.Asset, SyncItemOrderbook, nil); err != nil {
			return err
		}
	}
	if logged {
		m.logOrderbookSummary(&summary, "websocket")
	}
	return nil
}

// logOrderbookSummary logs a book's level counts and totals, valuing the totals in the display currency where it can
func (m *SyncManager) logOrderbookSummary(summary *orderbook.DepthSummary, protocol string) {
	var bidValueResult, askValueResult string
	switch {
	case currency.ForexEnabled() && summary.Pair.Quote.IsFiatCurrency() && !summary.Pair.Quote.Equal(m.fiatDisplayCurrency) && !m.fiatDisplayCurrency.IsEmpty():
		origCurrency := summary.Pair.Quote.Upper()
		if summary.BidsValue > 0 {
			bidValueResult = printConvertCurrencyFormat(summary.BidsValue, origCurrency, m.fiatDisplayCurrency)
		}
		if summary.AsksValue > 0 {
			askValueResult = printConvertCurrencyFormat(summary.AsksValue, origCurrency, m.fiatDisplayCurrency)
		}
	case summary.Pair.Quote.IsFiatCurrency() && summary.Pair.Quote.Equal(m.fiatDisplayCurrency) && !m.fiatDisplayCurrency.IsEmpty():
		bidValueResult = printCurrencyFormat(summary.BidsValue, m.fiatDisplayCurrency)
		askValueResult = printCurrencyFormat(summary.AsksValue, m.fiatDisplayCurrency)
	default:
		bidValueResult = strconv.FormatFloat(summary.BidsValue, 'f', -1, 64)
		askValueResult = strconv.FormatFloat(summary.AsksValue, 'f', -1, 64)
	}

	log.Infof(log.SyncMgr, book,
		summary.Exchange,
		protocol,
		m.FormatCurrency(summary.Pair),
		strings.ToUpper(summary.Asset.String()),
		summary.BidCount,
		summary.BidsAmount,
		summary.Pair.Base,
		bidValueResult,
		summary.AskCount,
		summary.AsksAmount,
		summary.Pair.Base,
		askValueResult,
	)
}

// PrintOrderbookSummary outputs orderbook results
func (m *SyncManager) PrintOrderbookSummary(result *orderbook.Book, protocol string, err error) {
	if m == nil || !m.started.Load() {
		return
	}
	if !m.config.SynchronizeOrderbook {
		return
	}
	if err != nil {
		if result == nil {
			log.Errorf(log.OrderBook, "Failed to get %s orderbook. Error: %s",
				protocol,
				err)
			return
		}
		if err == common.ErrNotYetImplemented {
			log.Warnf(log.OrderBook, "Failed to get %s orderbook for %s %s %s. Error: %s",
				protocol,
				result.Exchange,
				result.Pair,
				result.Asset,
				err)
			return
		}
		log.Errorf(log.OrderBook, "Failed to get %s orderbook for %s %s %s. Error: %s",
			protocol,
			result.Exchange,
			result.Pair,
			result.Asset,
			err)
		return
	}
	if !m.config.LogSyncUpdateEvents {
		return
	}
	bidsAmount, bidsValue := result.TotalBidsAmount()
	asksAmount, asksValue := result.TotalAsksAmount()
	m.logOrderbookSummary(&orderbook.DepthSummary{
		Exchange:   result.Exchange,
		Pair:       result.Pair,
		Asset:      result.Asset,
		BidCount:   len(result.Bids),
		AskCount:   len(result.Asks),
		BidsAmount: bidsAmount,
		BidsValue:  bidsValue,
		AsksAmount: asksAmount,
		AsksValue:  asksValue,
	}, protocol)
}

// WaitForInitialSync allows for a routine to wait for an initial sync to be
// completed without exposing the underlying type. This needs to be called in a
// separate routine.
func (m *SyncManager) WaitForInitialSync() error {
	if m == nil {
		return fmt.Errorf("sync manager %w", ErrNilSubsystem)
	}

	m.inService.Wait()
	if !m.started.Load() {
		return fmt.Errorf("sync manager %w", ErrSubSystemNotStarted)
	}

	m.initSyncWG.Wait()
	return nil
}

func greatestCommonDivisor(a, b time.Duration) time.Duration {
	for b != 0 {
		t := b
		b = a % b
		a = t
	}
	return a
}

func (s syncItemType) String() string {
	switch s {
	case SyncItemTicker:
		return "Ticker"
	case SyncItemOrderbook:
		return "Orderbook"
	case SyncItemTrade:
		return "Trade"
	default:
		return fmt.Sprintf("Invalid syncItemType: %d", s)
	}
}
