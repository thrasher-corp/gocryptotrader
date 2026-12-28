package engine

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
)

// OrderManagerName is an exported subsystem name
const OrderManagerName = "orders"

// Public Errors
var (
	ErrOrdersAlreadyExists  = errors.New("order already exists")
	ErrOrderIDCannotBeEmpty = errors.New("orderID cannot be empty")
	ErrOrderNotFound        = errors.New("order does not exist")
)

var (
	errNilCommunicationsManager     = errors.New("cannot start with nil communications manager")
	errNilOrder                     = errors.New("nil order received")
	errOrderNotModifiable           = errors.New("order cannot be modified")
	errFuturesTrackingDisabled      = errors.New("tracking futures positions disabled. enable it via config under orderManager activelyTrackFuturesPositions")
	orderManagerInterval            = time.Second * 10
	orderManagerGracefulStopTimeout = time.Minute

	errInvalidFuturesTrackingSeekDuration = errors.New("invalid config value for futuresTrackingSeekDuration")
)

type orderManagerConfig struct {
	EnforceLimitConfig     bool
	AllowMarketOrders      bool
	CancelOrdersOnShutdown bool
	LimitAmount            float64
	AllowedPairs           currency.Pairs
	AllowedExchanges       []string
	OrderSubmissionRetries int64
}

// OrderManager processes and stores orders across enabled exchanges
type OrderManager struct {
	started                       atomic.Bool
	processingOrders              atomic.Bool
	shutdown                      chan struct{}
	orderStore                    store
	cfg                           orderManagerConfig
	verbose                       bool
	activelyTrackFuturesPositions bool
	futuresPositionSeekDuration   time.Duration
	respectOrderHistoryLimits     bool
}

// store holds all orders by exchange
type store struct {
	m      sync.RWMutex
	Orders map[string][]*order.Detail
	// replaced holds the orders a modification replaced with an order of a new order ID
	replaced                  map[replacedOrder]bool
	commsManager              iCommsManager
	exchangeManager           iExchangeManager
	wg                        *sync.WaitGroup
	futuresPositionController futures.PositionController
}

// replacedOrder identifies an order a modification replaced by its exchange's
// lower case name, as the store holds its orders, and its order ID
type replacedOrder struct {
	exchange string
	orderID  string
}

// OrderSubmitResponse contains the order response along with an internal order ID
type OrderSubmitResponse struct {
	*order.Detail
	InternalOrderID string
}

// OrderUpsertResponse contains a copy of the resulting order details and a bool
// indicating if the order details were inserted (true) or updated (false)
type OrderUpsertResponse struct {
	OrderDetails order.Detail
	IsNewOrder   bool
}
