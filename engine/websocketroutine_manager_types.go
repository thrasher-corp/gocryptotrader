package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thrasher-corp/gocryptotrader/currency"
)

var (
	errNilCurrencyPairSyncer           = errors.New("nil currency pair syncer received")
	errNilCurrencyConfig               = errors.New("nil currency config received")
	errNilCurrencyPairFormat           = errors.New("nil currency pair format received")
	errNilWebsocketDataHandlerFunction = errors.New("websocket data handler function is nil")
	errNilWebsocket                    = errors.New("websocket is nil")
	errRoutineManagerNotStarted        = errors.New("websocket routine manager not started")
	errUseAPointer                     = errors.New("could not process, pass to websocket routine manager as a pointer")
)

const (
	stoppedState int32 = iota
	startingState
	readyState
)

// dataReceiverWaitLimit caps how long an exchange's new data receiver waits for the one it replaces, whose data handler
// may never return, or may itself be waiting for the new receiver's updates.
const dataReceiverWaitLimit = 10 * time.Second

// WebsocketRoutineManager is used to process websocket updates from a unified location
type WebsocketRoutineManager struct {
	state            atomic.Int32
	verbose          bool
	exchangeManager  iExchangeManager
	orderManager     iOrderManager
	syncer           iCurrencyPairSyncer
	currencyConfig   *currency.Config
	connectionCancel context.CancelFunc
	dataHandlers     []WebsocketDataHandler
	dataReceivers    map[string]context.CancelFunc
	// dataReceiverDone holds a channel per exchange that closes once its latest data receiver has ended. It outlives the
	// dataReceivers entry, as a receiver goes on delivering what was queued after its exchange is unloaded.
	dataReceiverDone map[string]chan struct{}
	// receiversMu guards dataReceivers and dataReceiverDone registration and
	// cancellation without waiting on mu, which each receiver holds while
	// running data handlers.
	receiversMu sync.Mutex
	wg          sync.WaitGroup
	mu          sync.RWMutex
}

// WebsocketDataHandler defines a function signature for a function that handles
// data coming from websocket connections.
type WebsocketDataHandler func(service string, incoming any) error
