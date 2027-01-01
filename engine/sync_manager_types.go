package engine

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
)

// syncBase stores information
type syncBase struct {
	IsUsingWebsocket bool
	IsUsingREST      bool
	LastUpdated      time.Time
	HaveData         bool
	NumErrors        int
}

// currencyPairSyncAgent stores the sync agent info
type currencyPairSyncAgent struct {
	Key      key.ExchangeAssetPair
	Pair     currency.Pair
	Created  time.Time
	trackers []*syncBase
	// locks guard the trackers. None is held for a REST request, as the exchange's websocket data would wait for it
	locks []sync.Mutex
	// polls let one worker at a time sync an item
	polls []sync.Mutex
}

// tickerBatchRefreshGuard serialises batch ticker refreshes per exchange and asset.
type tickerBatchRefreshGuard struct {
	mux           sync.Mutex
	lastRequested time.Time
}

// SyncManager stores the exchange currency pair syncer object
type SyncManager struct {
	initSyncCompleted              atomic.Bool
	initSyncStarted                atomic.Bool
	started                        atomic.Bool
	shutdown                       chan bool
	format                         currency.PairFormat
	initSyncStartTime              time.Time
	fiatDisplayCurrency            currency.Code
	websocketRoutineManagerEnabled bool
	mux                            sync.Mutex
	initSyncWG                     sync.WaitGroup
	inService                      sync.WaitGroup

	currencyPairs            map[key.ExchangeAssetPair]*currencyPairSyncAgent
	tickerBatchRefreshGuards map[key.ExchangeAsset]*tickerBatchRefreshGuard
	restInFlight             map[string]*atomic.Int64
	restInFlightMu           sync.Mutex
	exchangeCount            atomic.Int64

	remoteConfig    *config.RemoteControlConfig
	config          config.SyncManagerConfig
	exchangeManager iExchangeManager
}
