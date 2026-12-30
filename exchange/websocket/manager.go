package websocket

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket/orderbookmanager"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// Public websocket errors
var (
	ErrWebsocketNotEnabled     = errors.New("websocket not enabled")
	ErrAlreadyDisabled         = errors.New("websocket already disabled")
	ErrWebsocketAlreadyEnabled = errors.New("websocket already enabled")
	ErrNotConnected            = errors.New("websocket is not connected")
	ErrSignatureTimeout        = errors.New("websocket timeout waiting for response with signature")
	ErrRequestRouteNotFound    = errors.New("request route not found")
	ErrSignatureNotSet         = errors.New("signature not set")
)

// Private websocket errors
var (
	errWebsocketAlreadyInitialised          = errors.New("websocket already initialised")
	errDefaultURLIsEmpty                    = errors.New("default url is empty")
	errRunningURLIsEmpty                    = errors.New("running url cannot be empty")
	errInvalidWebsocketURL                  = errors.New("invalid websocket url")
	errExchangeConfigNameEmpty              = errors.New("exchange config name empty")
	errInvalidTrafficTimeout                = errors.New("invalid traffic timeout")
	errTrafficAlertNil                      = errors.New("traffic alert is nil")
	errWebsocketSubscriberUnset             = errors.New("websocket subscriber function needs to be set")
	errWebsocketUnsubscriberUnset           = errors.New("websocket unsubscriber functionality allowed but unsubscriber function not set")
	errWebsocketConnectorUnset              = errors.New("websocket connector function not set")
	errWebsocketDataHandlerUnset            = errors.New("websocket data handler not set")
	errReadMessageErrorsNil                 = errors.New("read message errors is nil")
	errWebsocketSubscriptionsGeneratorUnset = errors.New("websocket subscriptions generator function needs to be set")
	errInvalidMaxSubscriptions              = errors.New("max subscriptions cannot be less than 0")
	errMaxSubscriptionsNeedsMultiConnection = errors.New("connection max subscriptions requires multi-connection management")
	errSameProxyAddress                     = errors.New("cannot set proxy address to the same address")
	errInvalidProxyAddress                  = fmt.Errorf("cannot set proxy address: %w", common.ErrInvalidURL)
	errNoConnectFunc                        = errors.New("websocket connect func not set")
	errAlreadyConnected                     = errors.New("websocket already connected")
	errCannotShutdown                       = errors.New("websocket cannot shutdown")
	errAlreadyReconnecting                  = errors.New("websocket in the process of reconnection")
	errConnSetup                            = errors.New("error in connection setup")
	errNoPendingConnections                 = errors.New("no pending connections, call SetupNewConnection first")
	errDuplicateConnectionSetup             = errors.New("duplicate connection setup")
	errCannotChangeConnectionURL            = errors.New("cannot change connection URL when using multi connection management")
	errExchangeConfigEmpty                  = errors.New("exchange config is empty")
	errCannotObtainOutboundConnection       = errors.New("cannot obtain outbound connection")
	errMessageFilterNotComparable           = errors.New("message filter is not comparable")
	errFailedToAuthenticate                 = errors.New("failed to authenticate")
	errTrafficTimeout                       = errors.New("traffic timeout")
)

// Websocket functionality list and state consts
const (
	UnhandledMessage = " - Unhandled websocket message: "
	jobBuffer        = 5000
)

const (
	uninitialisedState uint32 = iota
	disconnectedState
	connectingState
	connectedState
)

// Manager provides connection and subscription management and routing
type Manager struct {
	enabled                       atomic.Bool
	state                         atomic.Uint32
	verbose                       bool
	canUseAuthenticatedEndpoints  atomic.Bool
	connectionMonitorRunning      atomic.Bool
	detachReaders                 bool // guarded by m, set while opening connections that outlive the caller's context
	trafficTimeout                time.Duration
	connectionMonitorDelay        time.Duration
	proxyAddr                     string
	defaultURL                    string
	defaultURLAuth                string
	runningURL                    string
	runningURLAuth                string
	exchangeName                  string
	features                      *protocol.Features
	m                             sync.Mutex
	connectionManagerMu           sync.RWMutex
	downSince                     time.Time
	connections                   map[Connection]*websocket
	subscriptions                 *subscription.Store
	connector                     func() error
	preConnect                    func(context.Context)
	rateLimitDefinitions          request.RateLimitDefinitions // rate limiters shared between Websocket and REST connections
	Subscriber                    func(subscription.List) error
	Unsubscriber                  func(subscription.List) error
	GenerateSubs                  func(context.Context) (subscription.List, error)
	useMultiConnectionManagement  bool
	orderbookChannels             map[string]asset.Items
	DataHandler                   *stream.Relay
	Match                         *Match
	ShutdownC                     chan struct{}
	Wg                            sync.WaitGroup
	Orderbook                     orderbookmanager.Orderbook
	Trade                         trade.Trade   // Trade is a notifier for trades
	Fills                         fill.Fills    // Fills is a notifier for fills
	TrafficAlert                  chan struct{} // Shared inbound activity for legacy connectors.
	ReadMessageErrors             chan error
	Conn                          Connection // Public connection
	AuthConn                      Connection // Authenticated Private connection
	ExchangeLevelReporter         Reporter   // Latency reporter
	MaxSubscriptionsPerConnection int
	// invalidateOrderbooksOnShutdown invalidates the orderbooks the websocket loaded when it shuts down
	invalidateOrderbooksOnShutdown bool

	// connectionManager stores all *potential* connections for the exchange, organised within websocket structs.
	// For example, separate connections can be used for Spot, Margin, and Futures trading. This structure is especially useful
	// for exchanges that differentiate between trading pairs by using different connection endpoints or protocols for various asset classes.
	// If an exchange does not require such differentiation, all connections may be managed under a single websocket.
	connectionManager []*websocket
}

// ManagerSetup defines variables for setting up a websocket manager
type ManagerSetup struct {
	ExchangeConfig *config.Exchange
	DefaultURL     string
	RunningURL     string
	RunningURLAuth string
	Connector      func() error
	// PreConnect performs context-aware preparation before the manager lock is acquired.
	PreConnect            func(context.Context)
	Subscriber            func(subscription.List) error
	Unsubscriber          func(subscription.List) error
	GenerateSubscriptions func(context.Context) (subscription.List, error)
	Features              *protocol.Features
	// UseMultiConnectionManagement allows the connections to be managed by the
	// connection manager. If false, this will default to the global fields
	// provided in this struct.
	UseMultiConnectionManagement bool
	// OrderbookChannels names additional subscription channels that publish depth. A channel can list
	// assets sharing the same feed (e.g. spot and margin). The standard orderbook channel is implicit.
	OrderbookChannels map[string]asset.Items

	TradeFeed bool
	FillsFeed bool

	MaxWebsocketSubscriptionsPerConnection int

	// InvalidateOrderbooksOnShutdown invalidates the orderbooks the websocket loaded when its connections shut down, for
	// an exchange whose REST orderbook snapshots defer to them (orderbook.Book.DeferToWebsocketWithin), so REST snapshots
	// replace them once the websocket no longer maintains them
	InvalidateOrderbooksOnShutdown bool

	// RateLimitDefinitions contains the rate limiters shared between WebSocket and REST connections for all endpoints.
	// These rate limits take precedence over any rate limits specified in individual connection configurations.
	// If no connection-specific rate limit is provided and the endpoint does not match any of these definitions,
	// an error will be returned. However, if a connection configuration includes its own rate limit,
	// it will fall back to that configuration’s rate limit without raising an error.
	RateLimitDefinitions request.RateLimitDefinitions
}

// websocket contains the connection setup details to be used when attempting a new connection. Its subscription store
// knows of all subscriptions for each connection. Each connection will have its own subscription
// store to track subscriptions made on that specific connection.
type websocket struct {
	setup                   *ConnectionSetup
	subscriptions           *subscription.Store
	subscribing             map[*subscription.Store]Connection // Outstanding batches, protected by Manager.connectionManagerMu.
	unrecordedSubscribing   map[*subscription.Store]Connection // Raw subscription acknowledgements leave the connection store unchanged.
	unrecordedUnsubscribing map[*subscription.Store]Connection // Raw unsubscribe acknowledgements retain the connection slot.
	resubscribing           map[*subscription.Store]Connection // Repair reservations span the unsubscribe and subscribe calls.
	connections             []Connection
	downSince               time.Time
	lostSubscriptions       *subscription.Store // Records only the subscriptions on sockets reported lost. Protected by Manager.m.
	repackPending           bool                // A static refresh released a slot and is waiting for its replacement. Protected by Manager.m.
	retry                   bool                // A transport or setup failure left some connections to establish. Protected by Manager.m.
	retryDelay              time.Duration       // Back off repeated subscription refusals for this setup only.
	retryAt                 time.Time
}

var globalReporter Reporter

// SetupGlobalReporter sets a reporter interface to be used
// for all exchange requests
func SetupGlobalReporter(r Reporter) {
	globalReporter = r
}

// ManagerOption configures a Manager that NewManager creates
type ManagerOption func(*Manager)

// WithDataHandlerCapacity gives the new Manager a DataHandler of the capacity given in place of the default one, so a
// caller wanting another capacity does not allocate and discard the default; zero keeps the default
func WithDataHandlerCapacity(capacity uint) ManagerOption {
	return func(m *Manager) {
		if capacity > 0 {
			m.DataHandler = stream.NewRelay(capacity)
		}
	}
}

// NewManager initialises the websocket struct
func NewManager(opts ...ManagerOption) *Manager {
	m := &Manager{
		ShutdownC:    make(chan struct{}),
		TrafficAlert: make(chan struct{}, 1),
		// ReadMessageErrors is buffered for an edge case when `Connect` fails
		// after subscriptions are made but before the connectionMonitor has
		// started. This allows the error to be read and handled in the
		// connectionMonitor and start a connection cycle again.
		ReadMessageErrors: make(chan error, 1),
		Match:             NewMatch(),
		subscriptions:     subscription.NewStore(),
		features:          &protocol.Features{},
		Orderbook:         orderbookmanager.Orderbook{},
		connections:       make(map[Connection]*websocket),
	}
	for _, opt := range opts {
		opt(m)
	}
	if m.DataHandler == nil {
		m.DataHandler = stream.NewRelay(jobBuffer)
	}
	return m
}

// Setup sets main variables for websocket connection
func (m *Manager) Setup(s *ManagerSetup) error {
	if err := common.NilGuard(m, s); err != nil {
		return err
	}
	if s.ExchangeConfig == nil {
		return fmt.Errorf("%w: ManagerSetup.ExchangeConfig", common.ErrNilPointer)
	}
	if s.ExchangeConfig.Features == nil {
		return fmt.Errorf("%w: ManagerSetup.ExchangeConfig.Features", common.ErrNilPointer)
	}
	if s.Features == nil {
		return fmt.Errorf("%w: ManagerSetup.Features", common.ErrNilPointer)
	}

	m.m.Lock()
	defer m.m.Unlock()

	if m.IsInitialised() {
		return fmt.Errorf("%s %w", m.exchangeName, errWebsocketAlreadyInitialised)
	}

	if s.ExchangeConfig.Name == "" {
		return errExchangeConfigNameEmpty
	}
	m.exchangeName = s.ExchangeConfig.Name
	m.verbose = s.ExchangeConfig.Verbose

	m.features = s.Features

	m.setEnabled(s.ExchangeConfig.Features.Enabled.Websocket)

	m.connectionManagerMu.Lock()
	m.useMultiConnectionManagement = s.UseMultiConnectionManagement
	if s.UseMultiConnectionManagement {
		m.orderbookChannels = make(map[string]asset.Items, len(s.OrderbookChannels))
		for channel, shared := range s.OrderbookChannels {
			m.orderbookChannels[channel] = slices.Clone(shared)
		}
	}
	m.connectionManagerMu.Unlock()
	m.preConnect = s.PreConnect

	if !m.useMultiConnectionManagement {
		// TODO: Remove this block when all exchanges are updated and backwards
		// compatibility is no longer required.
		if s.Connector == nil {
			return fmt.Errorf("%w: %w", errConnSetup, errWebsocketConnectorUnset)
		}
		if s.Subscriber == nil {
			return fmt.Errorf("%w: %w", errConnSetup, errWebsocketSubscriberUnset)
		}
		if s.Unsubscriber == nil && m.features.Unsubscribe {
			return fmt.Errorf("%w: %w", errConnSetup, errWebsocketUnsubscriberUnset)
		}
		if s.GenerateSubscriptions == nil {
			return fmt.Errorf("%w: %w", errConnSetup, errWebsocketSubscriptionsGeneratorUnset)
		}
		if s.DefaultURL == "" {
			return fmt.Errorf("%s websocket %w", m.exchangeName, errDefaultURLIsEmpty)
		}
		m.defaultURL = s.DefaultURL
		if s.RunningURL == "" {
			return fmt.Errorf("%s websocket %w", m.exchangeName, errRunningURLIsEmpty)
		}

		m.connector = s.Connector
		m.Subscriber = s.Subscriber
		m.Unsubscriber = s.Unsubscriber
		m.GenerateSubs = s.GenerateSubscriptions

		err := m.SetWebsocketURL(s.RunningURL, false, false)
		if err != nil {
			return fmt.Errorf("%s %w", m.exchangeName, err)
		}

		if s.RunningURLAuth != "" {
			err = m.SetWebsocketURL(s.RunningURLAuth, true, false)
			if err != nil {
				return fmt.Errorf("%s %w", m.exchangeName, err)
			}
		}
	}

	m.connectionMonitorDelay = s.ExchangeConfig.ConnectionMonitorDelay
	if m.connectionMonitorDelay <= 0 {
		m.connectionMonitorDelay = config.DefaultConnectionMonitorDelay
	}

	if s.ExchangeConfig.WebsocketTrafficTimeout < time.Second {
		return fmt.Errorf("%s %w cannot be less than %s",
			m.exchangeName,
			errInvalidTrafficTimeout,
			time.Second)
	}
	m.trafficTimeout = s.ExchangeConfig.WebsocketTrafficTimeout

	m.SetCanUseAuthenticatedEndpoints(s.ExchangeConfig.API.AuthenticatedWebsocketSupport)

	if err := m.Orderbook.Setup(s.ExchangeConfig.Name, m.DataHandler, s.ExchangeConfig.Verbose); err != nil {
		return err
	}

	m.Trade.Setup(s.TradeFeed, m.DataHandler)
	m.Fills.Setup(s.FillsFeed, m.DataHandler)

	if s.MaxWebsocketSubscriptionsPerConnection < 0 {
		return fmt.Errorf("%s %w", m.exchangeName, errInvalidMaxSubscriptions)
	}
	m.MaxSubscriptionsPerConnection = s.MaxWebsocketSubscriptionsPerConnection
	m.invalidateOrderbooksOnShutdown = s.InvalidateOrderbooksOnShutdown
	m.setState(disconnectedState)

	m.rateLimitDefinitions = s.RateLimitDefinitions
	return nil
}

// SetupNewConnection sets up an auth or unauth streaming connection
func (m *Manager) SetupNewConnection(c *ConnectionSetup) error {
	if err := common.NilGuard(m, c); err != nil {
		return err
	}

	m.m.Lock()
	defer m.m.Unlock()

	if c.ResponseCheckTimeout == 0 && c.ResponseMaxLimit == 0 && c.RateLimit == nil && c.URL == "" && c.ConnectionLevelReporter == nil {
		return fmt.Errorf("%w: %w", errConnSetup, errExchangeConfigEmpty)
	}

	if m.exchangeName == "" {
		return fmt.Errorf("%w: %w", errConnSetup, errExchangeConfigNameEmpty)
	}
	if !m.useMultiConnectionManagement && m.TrafficAlert == nil {
		return fmt.Errorf("%w: %w", errConnSetup, errTrafficAlertNil)
	}
	if m.ReadMessageErrors == nil {
		return fmt.Errorf("%w: %w", errConnSetup, errReadMessageErrorsNil)
	}
	if c.ConnectionLevelReporter == nil {
		c.ConnectionLevelReporter = m.ExchangeLevelReporter
	}
	if c.ConnectionLevelReporter == nil {
		c.ConnectionLevelReporter = globalReporter
	}
	if c.MaxSubscriptions < 0 {
		return fmt.Errorf("%w: %w", errConnSetup, errInvalidMaxSubscriptions)
	}

	if m.useMultiConnectionManagement {
		// The connection and supporting functions are defined per connection and the connection websocket is stored in
		// the connection manager.
		if c.URL == "" {
			return fmt.Errorf("%w: %w", errConnSetup, errDefaultURLIsEmpty)
		}
		if c.Connector == nil {
			return fmt.Errorf("%w: %w", errConnSetup, errWebsocketConnectorUnset)
		}
		if c.GenerateSubscriptions == nil && !c.SubscriptionsNotRequired {
			return fmt.Errorf("%w: %w", errConnSetup, errWebsocketSubscriptionsGeneratorUnset)
		}
		if c.Subscriber == nil && !c.SubscriptionsNotRequired {
			return fmt.Errorf("%w: %w", errConnSetup, errWebsocketSubscriberUnset)
		}
		if c.Unsubscriber == nil && m.features.Unsubscribe && !c.SubscriptionsNotRequired {
			return fmt.Errorf("%w: %w", errConnSetup, errWebsocketUnsubscriberUnset)
		}
		if c.Handler == nil {
			return fmt.Errorf("%w: %w", errConnSetup, errWebsocketDataHandlerUnset)
		}

		if c.MessageFilter != nil && !reflect.TypeOf(c.MessageFilter).Comparable() {
			return errMessageFilterNotComparable
		}
		m.connectionManagerMu.Lock()
		defer m.connectionManagerMu.Unlock()
		for x := range m.connectionManager {
			// Below allows for multiple connections to the same URL with different outbound request signatures. This
			// allows for easier determination of inbound and outbound messages. e.g. MEXC's public and private spot
			// connections.
			if m.connectionManager[x].setup.URL == c.URL && c.MessageFilter == m.connectionManager[x].setup.MessageFilter {
				return fmt.Errorf("%w: %w", errConnSetup, errDuplicateConnectionSetup)
			}
		}
		m.connectionManager = append(m.connectionManager, &websocket{setup: c, subscriptions: subscription.NewStore()})
		return nil
	}

	if c.MaxSubscriptions > 0 {
		return fmt.Errorf("%w: %w", errConnSetup, errMaxSubscriptionsNeedsMultiConnection)
	}

	if c.Authenticated {
		m.AuthConn = m.createConnectionFromSetup(c)
	} else {
		m.Conn = m.createConnectionFromSetup(c)
	}

	return nil
}

// createConnectionFromSetup returns a websocket connection from a setup
// configuration. This is used for setting up new connections on the fly.
func (m *Manager) createConnectionFromSetup(c *ConnectionSetup) *connection {
	connectionURL := m.GetWebsocketURL()
	if c.URL != "" {
		connectionURL = c.URL
	}
	match := m.Match
	traffic := m.TrafficAlert
	if m.useMultiConnectionManagement {
		// If we are using multi connection management, we can decouple
		// the match from the global match and have a match per connection.
		match = NewMatch()
		traffic = make(chan struct{}, 1)
	}
	rateLimit := c.RateLimit
	if c.ConnectionRateLimiter != nil {
		rateLimit = c.ConnectionRateLimiter()
	}
	return &connection{
		ExchangeName:         m.exchangeName,
		URL:                  connectionURL,
		ProxyURL:             m.GetProxyAddress(),
		Verbose:              m.verbose,
		ResponseMaxLimit:     c.ResponseMaxLimit,
		Traffic:              traffic,
		readMessageErrors:    m.ReadMessageErrors,
		shutdown:             m.ShutdownC,
		Wg:                   &m.Wg,
		Match:                match,
		RateLimit:            rateLimit,
		Reporter:             c.ConnectionLevelReporter,
		RateLimitDefinitions: m.rateLimitDefinitions,
		subscriptions:        subscription.NewStore(),
	}
}

func (m *Manager) snapshotConnectionManager() []*websocket {
	m.connectionManagerMu.RLock()
	defer m.connectionManagerMu.RUnlock()
	return slices.Clone(m.connectionManager)
}

func (m *Manager) snapshotManagedConnections(ws *websocket) []Connection {
	if ws == nil {
		return nil
	}
	m.connectionManagerMu.RLock()
	defer m.connectionManagerMu.RUnlock()
	return slices.Clone(ws.connections)
}

func (m *Manager) trackConnection(conn Connection, ws *websocket) {
	m.connectionManagerMu.Lock()
	defer m.connectionManagerMu.Unlock()
	if m.connections == nil {
		m.connections = make(map[Connection]*websocket)
	}
	if existing, ok := m.connections[conn]; ok {
		if existing == ws {
			return
		}
		panic("trackConnection called with connection already associated with a different websocket")
	}
	m.connections[conn] = ws
	if !slices.Contains(ws.connections, conn) {
		ws.connections = append(ws.connections, conn)
	}
}

// Connect initiates a websocket connection by using a package defined connection
// function. Once running, the connection monitor retries a disconnected websocket while it is enabled, so callers
// should not retry it themselves. It is not started when there is nothing to connect (no connector in single
// connection mode, no connection setups in multi connection mode) or when a multi connection attempt leaves the
// websocket disconnected after ctx has ended. The monitor reuses the ctx of the attempt that started it for every
// retry and reconnection, even after it ends, so pass a ctx that stays live for as long as the websocket is wanted.
// In multi connection mode Connect can return an error while other routes remain usable. The monitor retries
// failed connection setups and restores lost sockets using the currently configured subscriptions.
func (m *Manager) Connect(ctx context.Context) error {
	if m.IsEnabled() && !m.IsConnecting() && !m.IsConnected() && m.preConnect != nil {
		m.preConnect(ctx)
	}
	m.m.Lock()
	defer m.m.Unlock()
	return m.connect(ctx)
}

func (m *Manager) connect(ctx context.Context) error {
	if !m.IsEnabled() {
		return ErrWebsocketNotEnabled
	}
	if m.IsConnecting() {
		return fmt.Errorf("%v %w", m.exchangeName, errAlreadyReconnecting)
	}
	if m.IsConnected() {
		return fmt.Errorf("%v %w", m.exchangeName, errAlreadyConnected)
	}

	if m.subscriptions == nil {
		return fmt.Errorf("%w: subscriptions", common.ErrNilPointer)
	}
	m.subscriptions.Clear()

	m.setState(connectingState)

	if !m.useMultiConnectionManagement {
		if m.connector == nil {
			return fmt.Errorf("%v %w", m.exchangeName, errNoConnectFunc)
		}

		// Started once this attempt has finished, whatever its outcome, so that a failed initial connection is retried
		// without the monitor acting on a connection that is still being set up.
		defer func() {
			if m.connectionMonitorRunning.CompareAndSwap(false, true) {
				// This oversees all connections and does not need to be part of wait group management.
				go m.monitorFrame(ctx, nil, m.monitorConnection)
			}
		}()

		err := m.connector()
		if err != nil {
			// The connector may have dialled and started readers before failing. Release them so the next attempt does
			// not stack another socket and reader on top. Close errors are expected here for sockets closed by an
			// earlier shutdown, so only teardown failures are reported.
			if _, teardownErr := m.teardown(); teardownErr != nil {
				err = common.AppendError(err, teardownErr)
			}
			return fmt.Errorf("%v Error connecting %w", m.exchangeName, err)
		}
		m.setState(connectedState)
		defer func() {
			// Must reportConnectionRestored before starting monitorTraffic to avoid a new connection loss race
			m.reportConnectionRestored(ctx)
			m.Wg.Add(1)
			go m.monitorFrame(ctx, &m.Wg, m.monitorTraffic)
		}()

		subs, err := m.GenerateSubs(ctx) // regenerate state on new connection
		if err != nil {
			return fmt.Errorf("%s websocket: %w", m.exchangeName, common.AppendError(ErrSubscriptionFailure, err))
		}
		if len(subs) != 0 {
			if err := m.SubscribeToChannels(ctx, nil, subs); err != nil {
				return err
			}

			if missing := m.subscriptions.Missing(subs); len(missing) > 0 {
				return fmt.Errorf("%v %w %q", m.exchangeName, ErrSubscriptionsNotAdded, missing)
			}
		}
		return nil
	}

	connectionManager := m.snapshotConnectionManager()
	if len(connectionManager) == 0 {
		m.setState(disconnectedState)
		return fmt.Errorf("cannot connect: %w", errNoPendingConnections)
	}

	// Started once this attempt has finished, so that a failed initial connection is retried without the monitor acting
	// on connections that are still being set up, unless the attempt failed after its context ended: every retry would
	// dial with that context.
	defer func() {
		if (m.IsConnected() || ctx.Err() == nil) && m.connectionMonitorRunning.CompareAndSwap(false, true) {
			// This oversees all connections and does not need to be part of wait group management.
			go m.monitorFrame(ctx, nil, m.monitorConnection)
		}
	}()

	var errs error
	for _, ws := range connectionManager {
		if err := m.connectSetup(ctx, ws); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("%s websocket [%s, filter %v]: %w", m.exchangeName, ws.setup.URL, ws.setup.MessageFilter, err))
		}
	}
	m.connectionManagerMu.RLock()
	empty := len(m.connections) == 0
	m.connectionManagerMu.RUnlock()
	// A cancelled setup attempt cannot recover the remaining sockets with its expired context.
	if errs != nil && (empty || ctx.Err() != nil) {
		closeErr, err := m.teardown()
		if closeErr != nil {
			log.Errorln(log.WebsocketMgr, closeErr)
		}
		return common.AppendError(errs, err)
	}

	m.setState(connectedState)
	return errs
}

// connectSetup opens the missing batches for one endpoint. Regenerating subscriptions on retry
// honours configuration changes while the endpoint was down and preserves live sibling batches.
func (m *Manager) connectSetup(ctx context.Context, ws *websocket) error {
	if ws.setup.AuthenticatedOnly && !m.CanUseAuthenticatedEndpoints() {
		return nil
	}
	recovering := ws.retry
	ws.retry = true
	var subs subscription.List
	var errs error
	var awaiting bool
	if !ws.setup.SubscriptionsNotRequired {
		if ws.setup.GenerateSubscriptions == nil {
			return errWebsocketSubscriptionsGeneratorUnset
		}
		var err error
		subs, err = ws.setup.GenerateSubscriptions(ctx)
		if err != nil {
			if !errors.Is(err, ErrSubscriptionPartial) {
				return fmt.Errorf("%w: %w", ErrSubscriptionFailure, err)
			}
			errs = err
		}
		if recovering && err == nil {
			_, obsolete := ws.subscriptions.Diff(subs)
			if len(obsolete) > 0 || ws.repackPending {
				if err := m.refreshManagedSubscriptions(ctx, ws, subs, false); err != nil {
					return err
				}
				ws.retry = false
				return nil
			}
		}
		defer m.reportConnectionsRestored(ctx, ws, ws.matchLostSubscriptions(subs), err != nil)
		m.connectionManagerMu.RLock()
		subs = ws.subscriptions.Missing(subs)
		// A surviving socket can be waiting for a resubscription acknowledgement.
		// Restore unrelated feeds now and recheck these on the next monitor pass.
		missing := len(subs)
		for batch, owner := range ws.subscribing {
			if m.connections[owner] == ws {
				subs = batch.Missing(subs)
			}
		}
		for batch, owner := range ws.resubscribing {
			if m.connections[owner] == ws {
				subs = batch.Missing(subs)
			}
		}
		awaiting = len(subs) != missing
		// A refused raw resubscribe can retain its slot without a manager entry.
		// Retry the original instance there instead of dialling a duplicate feed.
		type retainedBatch struct {
			conn Connection
			subs subscription.List
		}
		var retained []retainedBatch
		for _, conn := range ws.connections {
			store := conn.Subscriptions()
			if store == nil {
				continue
			}
			if held := store.Contained(subs); len(held) != 0 {
				retained = append(retained, retainedBatch{conn: conn, subs: held})
				subs = store.Missing(subs)
			}
		}
		m.connectionManagerMu.RUnlock()
		for _, batch := range retained {
			if err := m.SubscribeToChannels(ctx, batch.conn, batch.subs); err != nil {
				awaiting = true
				errs = common.AppendError(errs, fmt.Errorf("%w: %w", ErrSubscriptionFailure, err))
			}
		}
		if len(subs) == 0 {
			ws.retry = awaiting || errors.Is(errs, ErrSubscriptionDeferred)
			return errs
		}
	}
	switch {
	case ws.setup.Connector == nil:
		return errNoConnectFunc
	case ws.setup.Handler == nil:
		return errWebsocketDataHandlerUnset
	case ws.setup.SubscriptionsNotRequired:
		if len(m.snapshotManagedConnections(ws)) == 0 {
			if err := m.createConnectAndSubscribe(ctx, ws, nil, true); err != nil {
				return err
			}
		}
		ws.retry = false
		m.reportConnectionsRestored(ctx, ws, nil, false)
		return nil
	case ws.setup.Subscriber == nil:
		return errWebsocketSubscriberUnset
	}

	ws.retry = awaiting || errors.Is(errs, ErrSubscriptionDeferred)
	remaining, err := m.absorbTrackableSubscriptionsAndValidate(ctx, ws, subs)
	if err != nil {
		return common.AppendError(errs, err)
	}
	for _, batch := range common.Batch(remaining, m.maxSubscriptions(ws)) {
		pending, err := m.absorbTrackableSubscriptionsAndValidate(ctx, ws, batch)
		if err == nil && len(pending) != 0 {
			// A surviving sibling already serves requests while we retry a lost feed.
			keepEmpty := ws.lostSubscriptions.Len() == 0 || ws.subscriptions.Len() == 0
			err = m.createConnectAndSubscribe(ctx, ws, pending, keepEmpty)
		}
		if err != nil {
			ws.retry = ws.retry || errors.Is(err, common.ErrFatal) || errors.Is(err, errSubscriptionInProgress)
			errs = common.AppendError(errs, err)
		}
	}
	return errs
}

// discardEmptyConnection retires a newly dialled socket whose subscriber failed before its route was published.
// A setup can keep its first empty socket available for requests. Later attempts leave that socket and its pending replies alone.
func (m *Manager) discardEmptyConnection(ws *websocket, conn *connection, keepFirstEmpty bool) error {
	m.connectionManagerMu.Lock()
	if conn.subscriptions.Len() != 0 || (keepFirstEmpty && !slices.ContainsFunc(ws.connections, func(peer Connection) bool {
		c, ok := peer.(*connection)
		return ok && c != conn && c.IsConnected() && c.subscriptions.Len() == 0
	})) {
		m.connectionManagerMu.Unlock()
		return nil
	}
	// Remove under the acknowledgement lock so a late acknowledgement cannot claim the discarded socket.
	delete(m.connections, conn)
	ws.connections = slices.DeleteFunc(ws.connections, func(c Connection) bool { return c == conn })
	m.connectionManagerMu.Unlock()
	return conn.Shutdown()
}

// retireConnection releases one socket and returns the subscriptions it held when it was retired.
func (m *Manager) retireConnection(ws *websocket, conn Connection) (subscription.List, error) {
	err := conn.Shutdown()
	store := conn.Subscriptions()
	m.connectionManagerMu.Lock()
	defer m.connectionManagerMu.Unlock()
	held := store.List()
	for _, sub := range held {
		if ws.subscriptions.Get(sub) == sub {
			err = common.AppendError(err, ws.subscriptions.Remove(sub))
			if sub.State() != subscription.InactiveState {
				err = common.AppendError(err, sub.SetState(subscription.InactiveState))
			}
		}
	}
	store.Clear()
	delete(m.connections, conn)
	ws.connections = slices.DeleteFunc(ws.connections, func(c Connection) bool { return c == conn })
	return held, err
}

// repairManagedConnections scans the current sockets because simultaneous read errors can coalesce
// in ReadMessageErrors. A late notification from a retired socket cannot affect its replacement.
func (m *Manager) repairManagedConnections(ctx context.Context, retryPending bool) error {
	m.m.Lock()
	defer m.m.Unlock()
	if !m.IsConnected() || !m.IsEnabled() {
		return nil
	}
	var errs error
	setups := m.snapshotConnectionManager()
	pending := make(map[*websocket]bool)
	scan := func() {
		for _, ws := range setups {
			repair := ws.retry && retryPending && !time.Now().Before(ws.retryAt)
			var lost ConnectionLost
			for _, conn := range m.snapshotManagedConnections(ws) {
				c, ok := conn.(*connection)
				if !ok || c.IsConnected() {
					continue
				}
				if cause := c.fault.Load(); cause != nil {
					lost.Err = common.AppendError(lost.Err, *cause)
				} else {
					lost.Err = common.AppendError(lost.Err, errConnectionFault)
				}
				held, err := m.retireConnection(ws, conn)
				lost.Subscriptions = append(lost.Subscriptions, held...)
				errs = common.AppendError(errs, err)
				repair = true
			}
			if lost.Err != nil {
				ws.retryDelay, ws.retryAt = 0, time.Time{}
				errs = common.AppendError(errs, m.reportManagedConnectionLost(ctx, ws, lost))
			}
			if repair {
				pending[ws] = true
			}
		}
	}
	scan()
	if len(pending) == 0 {
		return nil
	}
	if m.preConnect != nil {
		// A credential lookup may block. A shutdown and a fresh Connect can both run in the meantime.
		session := m.ShutdownC
		m.m.Unlock()
		m.preConnect(ctx)
		m.m.Lock()
		if session != m.ShutdownC || !m.IsEnabled() || !m.IsConnected() {
			return errs
		}
		scan() // Include faults that arrived while preparing the connections.
	}
	for _, ws := range setups {
		if !pending[ws] {
			continue
		}
		if err := m.connectSetup(ctx, ws); err != nil {
			if ws.retry && ws.lostSubscriptions.Len() != 0 && errors.Is(err, ErrSubscriptionFailure) {
				ws.retryDelay = min(time.Minute, max(m.connectionMonitorDelay, 2*ws.retryDelay))
				ws.retryAt = time.Now().Add(ws.retryDelay)
			}
			errs = common.AppendError(errs, fmt.Errorf("%s websocket [%s, filter %v]: %w", m.exchangeName, ws.setup.URL, ws.setup.MessageFilter, err))
		}
	}
	if errs != nil {
		m.connectionManagerMu.RLock()
		empty := len(m.connections) == 0
		m.connectionManagerMu.RUnlock()
		if empty {
			return common.AppendError(errs, m.shutdown())
		}
	}
	return errs
}

// reportManagedConnectionLost records the feeds to recover after a socket fails or cannot be replaced.
func (m *Manager) reportManagedConnectionLost(ctx context.Context, ws *websocket, lost ConnectionLost) error {
	ws.retry = true
	var errs error
	if ws.downSince.IsZero() {
		ws.downSince = time.Now()
		ws.lostSubscriptions = subscription.NewStore()
	}
	for _, sub := range ws.lostSubscriptions.Missing(lost.Subscriptions) {
		errs = common.AppendError(errs, ws.lostSubscriptions.Add(sub))
	}
	lost.URL, lost.MessageFilter = ws.setup.URL, ws.setup.MessageFilter
	if err := m.DataHandler.Send(ctx, lost); err != nil {
		log.Errorf(log.WebsocketMgr, "%s websocket: reporting connection down: %s", m.exchangeName, err)
	}
	return errs
}

// reportConnectionsLost reports the single-connection websocket down once per outage.
func (m *Manager) reportConnectionsLost(ctx context.Context, reason error) {
	m.connectionManagerMu.Lock()
	if !m.downSince.IsZero() {
		m.connectionManagerMu.Unlock()
		return
	}
	m.downSince = time.Now()
	report := ConnectionLost{
		URL:           m.defaultURL,
		Subscriptions: m.subscriptions.List(),
		Err:           reason,
	}
	m.connectionManagerMu.Unlock()
	if err := m.DataHandler.Send(ctx, report); err != nil {
		log.Errorf(log.WebsocketMgr, "%v websocket: reporting connection down: %s", m.exchangeName, err)
	}
}

// matchLostSubscriptions pairs lost subscriptions with their replacements before subscribing.
// Some exchanges replace the generated key with one that identifies the new socket.
func (ws *websocket) matchLostSubscriptions(desired subscription.List) map[*subscription.Subscription]*subscription.Subscription {
	if ws.lostSubscriptions.Len() == 0 {
		return nil
	}
	matched := make(map[*subscription.Subscription]*subscription.Subscription)
	for _, sub := range desired {
		if lost := ws.lostSubscriptions.Get(sub); lost != nil {
			matched[lost] = sub
		}
	}
	return matched
}

// reportConnectionsRestored pairs a managed setup's loss with the subscriptions that actually returned.
// A partial generator cannot tell us which of the lost subscriptions the operator has disabled.
func (m *Manager) reportConnectionsRestored(ctx context.Context, ws *websocket, desired map[*subscription.Subscription]*subscription.Subscription, partial bool) {
	if ws.downSince.IsZero() {
		return
	}
	// Retiring every lost feed ends the outage without a restoration, even if no socket remains.
	if !partial && len(desired) == 0 && ws.lostSubscriptions.Len() != 0 {
		ws.downSince, ws.lostSubscriptions = time.Time{}, nil
		ws.retryDelay, ws.retryAt = 0, time.Time{}
		return
	}
	conns := m.snapshotManagedConnections(ws)
	if len(conns) == 0 || slices.ContainsFunc(conns, func(conn Connection) bool {
		c, ok := conn.(*connection)
		return ok && !c.IsConnected()
	}) {
		return
	}
	var restored, missing subscription.List
	for _, lost := range ws.lostSubscriptions.List() {
		replacement := desired[lost]
		if replacement == nil {
			if partial {
				missing = append(missing, lost)
			}
			continue
		}
		if sub := ws.subscriptions.Get(replacement); sub != nil {
			restored = append(restored, sub)
		} else {
			ws.retry = true
			missing = append(missing, lost)
		}
	}
	if len(restored) == 0 && len(missing) != 0 {
		return
	}
	report := ConnectionRestored{
		URL:           ws.setup.URL,
		MessageFilter: ws.setup.MessageFilter,
		Subscriptions: restored,
		Downtime:      time.Since(ws.downSince),
	}
	if len(missing) == 0 {
		ws.downSince = time.Time{}
		ws.lostSubscriptions = nil
		ws.retryDelay, ws.retryAt = 0, time.Time{}
	} else {
		remaining, err := subscription.NewStoreFromList(missing)
		if err != nil {
			log.Errorf(log.WebsocketMgr, "%s websocket: recording outstanding subscriptions: %s", m.exchangeName, err)
			return
		}
		ws.lostSubscriptions = remaining
	}
	if err := m.DataHandler.Send(ctx, report); err != nil {
		log.Errorf(log.WebsocketMgr, "%v websocket: reporting connection up: %s", m.exchangeName, err)
	}
}

// reportConnectionRestored reports the single-connection websocket restored.
// Informs DataHandler consumers of the restoration.
func (m *Manager) reportConnectionRestored(ctx context.Context) {
	m.connectionManagerMu.Lock()
	if m.downSince.IsZero() {
		m.connectionManagerMu.Unlock()
		return
	}
	downSince := m.downSince
	m.downSince = time.Time{}
	m.connectionManagerMu.Unlock()
	report := ConnectionRestored{
		URL:           m.defaultURL,
		Subscriptions: m.subscriptions.List(),
		Downtime:      time.Since(downSince),
	}
	if err := m.DataHandler.Send(ctx, report); err != nil {
		log.Errorf(log.WebsocketMgr, "%v websocket: reporting connection up: %s", m.exchangeName, err)
	}
}

// createConnectAndSubscribe creates a new connection for the websocket and subscribes to subs on it
// The connection's store also records subscriptions accepted before the subscriber fails, because flushing uses it to decide whether the connection is still in use
func (m *Manager) createConnectAndSubscribe(ctx context.Context, ws *websocket, subs subscription.List, keepFirstEmpty bool, replace ...Connection) error {
	if maxSubs := m.maxSubscriptions(ws); maxSubs > 0 && len(subs) > maxSubs {
		return fmt.Errorf("%w %w: max subs allowed %d, requested %d", common.ErrFatal, errSubscriptionsExceedsLimit, maxSubs, len(subs))
	}

	if ws.setup.SubscriptionsNotRequired && len(subs) != 0 {
		return fmt.Errorf("%w %w: subscriptions were provided but not required", common.ErrFatal, ErrSubscriptionFailure)
	}

	conn := m.createConnectionFromSetup(ws.setup)
	ctx, cancel := context.WithCancel(ctx)
	readerCtx := ctx
	var stopReader context.CancelFunc
	if m.detachReaders {
		readerCtx, stopReader = context.WithCancel(context.WithoutCancel(ctx))
	}
	conn.shutdown = make(chan struct{})
	conn.readerStopped = make(chan struct{})
	var invalidateBooks func()
	if m.invalidateOrderbooksOnShutdown {
		invalidateBooks = m.Orderbook.TrackConnection(readerCtx)
	}
	conn.cancel = sync.OnceFunc(func() {
		if stopReader != nil {
			stopReader()
		}
		cancel()
		if invalidateBooks != nil {
			invalidateBooks()
		}
		close(conn.shutdown)
	})
	// Track the socket for inbound authentication and subscription bookkeeping before publishing its route.
	conn.establishing.Store(true)
	defer conn.establishing.Store(false)

	// A connector can dial and start workers before returning an error.
	if err := ws.setup.Connector(ctx, conn); err != nil {
		close(conn.readerStopped) // No reader will start for this connection.
		return fmt.Errorf("%w: %w", common.ErrFatal, common.AppendError(err, conn.Shutdown()))
	}

	if !conn.IsConnected() {
		close(conn.readerStopped)
		return fmt.Errorf("%w: %w", common.ErrFatal, common.AppendError(ErrNotConnected, conn.Shutdown()))
	}

	if timeout := conn.trafficCheckInterval(ws.setup, m.trafficTimeout); timeout > 0 {
		// Gorilla consumes control frames inside ReadMessage. Preserve the connector's handlers
		// and count the peer's ping or pong even when there is no application data.
		conn.Connection.SetPingHandler(conn.observeControlTraffic(conn.Connection.PingHandler()))
		conn.Connection.SetPongHandler(conn.observeControlTraffic(conn.Connection.PongHandler()))
		defer func() {
			// Allow the full idle window after login and subscription setup, including partial successes.
			if conn.IsConnected() {
				signalReceived(conn.Traffic) // Discard activity from the completed setup.
				m.Wg.Go(func() { conn.monitorTraffic(timeout) })
			}
		}()
	}

	m.trackConnection(conn, ws)

	m.Wg.Add(1)
	go func() {
		defer close(conn.readerStopped)
		m.Reader(readerCtx, conn, ws.setup.Handler)
	}()

	if ws.setup.Authenticate != nil && m.CanUseAuthenticatedEndpoints() {
		if err := ws.setup.Authenticate(ctx, conn); err != nil {
			_, retireErr := m.retireConnection(ws, conn)
			return fmt.Errorf("%w %w: %w", common.ErrFatal, errFailedToAuthenticate, common.AppendError(err, retireErr))
		}
	}

	// During static repacking, keep peers live through dial and login, then release
	// their subscription ownership before registering the replacement's acknowledgements.
	for _, peer := range replace {
		if _, err := m.retireConnection(ws, peer); err != nil {
			log.Warnf(log.WebsocketMgr, "%s websocket: closing repacked connection: %v", m.exchangeName, err)
		}
	}

	if !ws.setup.SubscriptionsNotRequired {
		release, err := m.reserveSubscriptions(ws, conn, subs)
		if err != nil {
			// A sibling may have claimed a feed during dial or authentication.
			return common.AppendError(fmt.Errorf("%w: %w", ErrSubscriptionFailure, err), m.discardEmptyConnection(ws, conn, keepFirstEmpty))
		}
		defer release()
		subscribeErr := ws.setup.Subscriber(ctx, conn, subs)
		connStore := conn.Subscriptions()
		unrecorded := connStore.Missing(subs)
		if subscribeErr == nil {
			if missing := ws.subscriptions.Missing(subs); len(missing) > 0 {
				subscribeErr = fmt.Errorf("%w %q", ErrSubscriptionsNotAdded, missing)
			}
		}
		if subscribeErr != nil {
			err := common.AppendError(fmt.Errorf("%w: %w", ErrSubscriptionFailure, subscribeErr), recordConnectionSubscriptions(connStore, ws.subscriptions, unrecorded))
			return common.AppendError(err, m.discardEmptyConnection(ws, conn, keepFirstEmpty))
		}

		if err := recordConnectionSubscriptions(connStore, ws.subscriptions, unrecorded); err != nil {
			return err
		}
	}
	if m.verbose {
		log.Debugf(log.WebsocketMgr, "%s websocket [%s, filter %v] connected with %d subscriptions", m.exchangeName, ws.setup.URL, ws.setup.MessageFilter, len(subs))
	}
	return nil
}

// maxSubscriptions returns the subscription limit for each connection made from ws, falling back to the manager's limit
func (m *Manager) maxSubscriptions(ws *websocket) int {
	if ws != nil && ws.setup != nil && ws.setup.MaxSubscriptions > 0 {
		return ws.setup.MaxSubscriptions
	}
	return m.MaxSubscriptionsPerConnection
}

// Disable disables the exchange websocket protocol
// Note that connectionMonitor will be responsible for shutting down the websocket after disabling
func (m *Manager) Disable() error {
	if !m.IsEnabled() {
		return fmt.Errorf("%s %w", m.exchangeName, ErrAlreadyDisabled)
	}

	m.setEnabled(false)
	return nil
}

// Enable enables the exchange websocket protocol and calls Connect. Keep ctx live for the lifetime of the websocket.
func (m *Manager) Enable(ctx context.Context) error {
	if m.IsConnected() || m.IsEnabled() {
		return fmt.Errorf("%s %w", m.exchangeName, ErrWebsocketAlreadyEnabled)
	}

	m.setEnabled(true)
	return m.Connect(ctx)
}

// Shutdown attempts to shut down a websocket connection and associated routines
// by using a package defined shutdown function
func (m *Manager) Shutdown() error {
	m.m.Lock()
	defer m.m.Unlock()
	return m.shutdown()
}

// shutdownLost reports the connections lost and shuts them down under one hold of m.m, so a Connect cannot report them
// restored in between
func (m *Manager) shutdownLost(ctx context.Context, reason error) error {
	m.m.Lock()
	defer m.m.Unlock()
	if m.IsConnected() {
		m.reportConnectionsLost(ctx, reason)
	}
	return m.shutdown()
}

func (m *Manager) shutdown() error {
	if m.IsConnecting() {
		return fmt.Errorf("%v %w: %w ", m.exchangeName, errCannotShutdown, errAlreadyReconnecting)
	}

	if !m.IsConnected() {
		return fmt.Errorf("%v %w: %w", m.exchangeName, errCannotShutdown, ErrNotConnected)
	}

	if m.verbose {
		log.Debugf(log.WebsocketMgr, "%v websocket: shutting down websocket", m.exchangeName)
	}

	nonFatalCloseConnectionErrors, err := m.teardown()
	if err != nil {
		return err
	}

	if m.verbose {
		log.Debugf(log.WebsocketMgr, "%v websocket: completed websocket shutdown", m.exchangeName)
	}

	if nonFatalCloseConnectionErrors != nil {
		log.Warnf(log.WebsocketMgr, "%v websocket: shutdown error: %v", m.exchangeName, nonFatalCloseConnectionErrors)
	}

	return nil
}

// teardown closes every connection, waits for the routines tracked by Wg and renews ShutdownC, leaving the manager
// disconnected and ready for a fresh connection attempt. It is shared by shutdown and a failed connect, which can leave
// sockets and readers behind. Close errors are returned separately as they are non-fatal. The caller must hold m.m.
func (m *Manager) teardown() (nonFatalCloseConnectionErrors, err error) {
	// During the shutdown process, all errors are treated as non-fatal to avoid issues when the connection has already
	// been closed. In such cases, attempting to close the connection may result in a
	// "failed to send closeNotify alert (but connection was closed anyway)" error. Treating these errors as non-fatal
	// prevents the shutdown process from being interrupted, which could otherwise trigger a continuous traffic monitor
	// cycle and potentially block the initiation of a new connection.
	//
	// Shutdown managed connections
	m.connectionManagerMu.Lock()
	for _, ws := range m.connectionManager {
		ws.repackPending = false
		for _, conn := range ws.connections {
			if err := conn.Shutdown(); err != nil {
				nonFatalCloseConnectionErrors = common.AppendError(nonFatalCloseConnectionErrors, err)
			}
			conn.Subscriptions().Clear()
		}
		ws.connections = nil
		// Flush any subscriptions from last connection across any managed connections
		ws.subscriptions.Clear()
	}
	// Clean map of old connections
	clear(m.connections)
	m.connectionManagerMu.Unlock()

	if m.Conn != nil {
		if err := m.Conn.Shutdown(); err != nil {
			nonFatalCloseConnectionErrors = common.AppendError(nonFatalCloseConnectionErrors, err)
		}
	}
	if m.AuthConn != nil {
		if err := m.AuthConn.Shutdown(); err != nil {
			nonFatalCloseConnectionErrors = common.AppendError(nonFatalCloseConnectionErrors, err)
		}
	}
	// flush any subscriptions from last connection if needed
	m.subscriptions.Clear()

	close(m.ShutdownC)
	m.setState(disconnectedState)
	m.Wg.Wait()
	m.ShutdownC = make(chan struct{})
	if m.invalidateOrderbooksOnShutdown {
		// The readers have stopped, so no snapshot the websocket loads can follow the invalidation
		m.Orderbook.InvalidateWebsocketOrderbooks()
	}

	for _, conn := range []Connection{m.Conn, m.AuthConn} {
		if conn == nil {
			continue
		}
		conn, ok := conn.(*connection)
		if !ok {
			return nonFatalCloseConnectionErrors, fmt.Errorf("%s websocket: %w", m.exchangeName, common.GetTypeAssertError("*connection", conn))
		}
		conn.shutdown = m.ShutdownC
	}

	// Drain residual error in the single buffered channel, this mitigates
	// the cycle when `Connect` is called again and the connectionMonitor
	// starts but there is an old error in the channel.
	drain(m.ReadMessageErrors)

	return nonFatalCloseConnectionErrors, nil
}

func (m *Manager) setState(s uint32) {
	m.state.Store(s)
}

// IsInitialised returns whether the websocket has been Setup() already
func (m *Manager) IsInitialised() bool {
	return m.state.Load() != uninitialisedState
}

// IsConnected returns whether the websocket is connected
func (m *Manager) IsConnected() bool {
	return m.state.Load() == connectedState
}

// IsOrderbookConnected reports whether a connected socket holds an acknowledged depth subscription
// for the pair and asset. Legacy connectors share one lifecycle and expose only the manager state.
func (m *Manager) IsOrderbookConnected(p currency.Pair, a asset.Item) bool {
	if !m.IsConnected() {
		return false
	}
	m.connectionManagerMu.RLock()
	defer m.connectionManagerMu.RUnlock()
	if !m.useMultiConnectionManagement {
		return true
	}
	for conn := range m.connections {
		c, ok := conn.(*connection)
		if !ok || !c.IsConnected() || c.establishing.Load() {
			continue
		}
		for _, sub := range c.subscriptions.List() {
			shared, depth := m.orderbookChannels[sub.Channel]
			if !depth && sub.Channel != subscription.OrderbookChannel {
				continue
			}
			if sub.Asset != a && (!shared.Contains(sub.Asset) || !shared.Contains(a)) {
				continue
			}
			if sub.Pairs.Contains(p, true) && sub.State() == subscription.SubscribedState {
				return true
			}
		}
	}
	return false
}

// IsConnecting returns whether the websocket is connecting
func (m *Manager) IsConnecting() bool {
	return m.state.Load() == connectingState
}

func (m *Manager) setEnabled(b bool) {
	m.enabled.Store(b)
}

// IsEnabled returns whether the websocket is enabled
func (m *Manager) IsEnabled() bool {
	return m.enabled.Load()
}

// CanUseAuthenticatedWebsocketForWrapper Handles a common check to
// verify whether a wrapper can use an authenticated websocket endpoint
func (m *Manager) CanUseAuthenticatedWebsocketForWrapper() bool {
	if m.IsConnected() {
		if m.CanUseAuthenticatedEndpoints() {
			return true
		}
		log.Infof(log.WebsocketMgr, "%v - Websocket not authenticated, using REST\n", m.exchangeName)
	}
	return false
}

// CanUseAuthenticatedRoute reports whether authenticated websocket requests are enabled and the
// requested managed route is available. Wrappers use this before choosing their REST fallback.
func (m *Manager) CanUseAuthenticatedRoute(messageFilter any) bool {
	if !m.CanUseAuthenticatedEndpoints() {
		return false
	}
	_, err := m.GetConnection(messageFilter)
	return err == nil
}

// SetWebsocketURL sets websocket URL and can refresh underlying connections
func (m *Manager) SetWebsocketURL(u string, auth, reconnect bool) error {
	if m.useMultiConnectionManagement {
		// TODO: Add functionality for multi-connection management to change URL
		return fmt.Errorf("%s: %w", m.exchangeName, errCannotChangeConnectionURL)
	}
	defaultVals := u == "" || u == config.WebsocketURLNonDefaultMessage
	if auth {
		if defaultVals {
			u = m.defaultURLAuth
		}

		err := checkWebsocketURL(u)
		if err != nil {
			return err
		}
		m.runningURLAuth = u

		if m.verbose {
			log.Debugf(log.WebsocketMgr, "%s websocket: setting authenticated websocket URL: %s\n", m.exchangeName, u)
		}

		if m.AuthConn != nil {
			m.AuthConn.SetURL(u)
		}
	} else {
		if defaultVals {
			u = m.defaultURL
		}
		err := checkWebsocketURL(u)
		if err != nil {
			return err
		}
		m.runningURL = u

		if m.verbose {
			log.Debugf(log.WebsocketMgr, "%s websocket: setting unauthenticated websocket URL: %s\n", m.exchangeName, u)
		}

		if m.Conn != nil {
			m.Conn.SetURL(u)
		}
	}

	if m.IsConnected() && reconnect {
		log.Debugf(log.WebsocketMgr, "%s websocket: flushing websocket connection to %s\n", m.exchangeName, u)
		return m.Shutdown()
	}
	return nil
}

// GetWebsocketURL returns the running websocket URL
func (m *Manager) GetWebsocketURL() string {
	return m.runningURL
}

// GetConfiguredWebsocketURLs returns known websocket connection URLs.
func (m *Manager) GetConfiguredWebsocketURLs() ([]string, error) {
	if err := common.NilGuard(m); err != nil {
		return nil, err
	}

	m.m.Lock()
	defer m.m.Unlock()

	if m.useMultiConnectionManagement {
		m.connectionManagerMu.RLock()
		defer m.connectionManagerMu.RUnlock()
		urls := make([]string, 0, len(m.connectionManager))
		seen := make(common.Seen[string], len(m.connectionManager))
		for _, ws := range m.connectionManager {
			if ws == nil || ws.setup.URL == "" {
				continue
			}
			if seen.CheckAndRecord(ws.setup.URL) {
				continue
			}
			urls = append(urls, ws.setup.URL)
		}
		return urls, nil
	}

	if m.runningURL != "" {
		return []string{m.runningURL}, nil
	}
	if m.defaultURL != "" {
		return []string{m.defaultURL}, nil
	}
	return nil, nil
}

// SetProxyAddress sets websocket proxy address
func (m *Manager) SetProxyAddress(ctx context.Context, proxyAddr string) error {
	m.m.Lock()
	defer m.m.Unlock()
	if proxyAddr != "" {
		origin := common.URLOrigin(proxyAddr)
		if origin == common.InvalidURL {
			return fmt.Errorf("%v websocket: %w", m.exchangeName, errInvalidProxyAddress)
		}

		if m.proxyAddr == proxyAddr {
			return fmt.Errorf("%v websocket: %w '%v'", m.exchangeName, errSameProxyAddress, origin)
		}

		log.Debugf(log.ExchangeSys, "%s websocket: setting websocket proxy: %s", m.exchangeName, origin)
	} else {
		log.Debugf(log.ExchangeSys, "%s websocket: removing websocket proxy", m.exchangeName)
	}

	m.connectionManagerMu.RLock()
	for _, ws := range m.connectionManager {
		for _, conn := range ws.connections {
			conn.SetProxy(proxyAddr)
		}
	}
	m.connectionManagerMu.RUnlock()
	if m.Conn != nil {
		m.Conn.SetProxy(proxyAddr)
	}
	if m.AuthConn != nil {
		m.AuthConn.SetProxy(proxyAddr)
	}

	m.proxyAddr = proxyAddr

	if !m.IsConnected() {
		return nil
	}
	if err := m.shutdown(); err != nil {
		return err
	}
	m.detachReaders = true
	defer func() { m.detachReaders = false }()
	return m.connect(ctx)
}

// GetProxyAddress returns the current websocket proxy
func (m *Manager) GetProxyAddress() string {
	return m.proxyAddr
}

// GetName returns exchange name
func (m *Manager) GetName() string {
	return m.exchangeName
}

// SetCanUseAuthenticatedEndpoints sets canUseAuthenticatedEndpoints val in a thread safe manner
func (m *Manager) SetCanUseAuthenticatedEndpoints(b bool) {
	m.canUseAuthenticatedEndpoints.Store(b)
}

// CanUseAuthenticatedEndpoints gets canUseAuthenticatedEndpoints val in a thread safe manner
func (m *Manager) CanUseAuthenticatedEndpoints() bool {
	return m.canUseAuthenticatedEndpoints.Load()
}

// checkWebsocketURL checks for a valid websocket url
func checkWebsocketURL(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		return fmt.Errorf("cannot set %w %s", errInvalidWebsocketURL, s)
	}
	return nil
}

// Reader reads and handles data from a specific connection
func (m *Manager) Reader(ctx context.Context, conn Connection, handler func(ctx context.Context, conn Connection, message []byte) error) {
	defer m.Wg.Done()
	for {
		resp := conn.ReadMessage()
		if resp.Raw == nil {
			return // Connection has been closed
		}
		if err := handler(ctx, conn, resp.Raw); err != nil {
			err = fmt.Errorf("connection URL:[%v] error: %w", conn.GetURL(), err)
			if errSend := m.DataHandler.Send(ctx, err); errSend != nil {
				log.Errorf(log.WebsocketMgr, "%s: %s %s", m.exchangeName, errSend, err)
			}
		}
	}
}

func drain(ch <-chan error) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// ClosureFrame is a closure function that wraps monitoring variables with observer, if the return is true the frame will exit
type ClosureFrame func(ctx context.Context) func() bool

// monitorFrame monitors a specific websocket component or critical system. It will exit if the observer returns true
// This is used for monitoring data throughput, connection status and other critical websocket components. The waitgroup
// is optional and is used to signal when the monitor has finished.
func (m *Manager) monitorFrame(ctx context.Context, wg *sync.WaitGroup, fn ClosureFrame) {
	if wg != nil {
		defer wg.Done()
	}
	observe := fn(ctx)
	for {
		if observe() {
			return
		}
	}
}

// monitorConnection monitors the connection and attempts to reconnect if the connection is lost
func (m *Manager) monitorConnection(ctx context.Context) func() bool {
	timer := time.NewTimer(m.connectionMonitorDelay)
	return func() bool { return m.observeConnection(ctx, timer) }
}

// observeConnection observes the connection and attempts to reconnect if the connection is lost
func (m *Manager) observeConnection(ctx context.Context, t *time.Timer) (exit bool) {
	select {
	case err := <-m.ReadMessageErrors:
		if errors.Is(err, errConnectionFault) {
			log.Warnf(log.WebsocketMgr, "%v websocket connection lost: %v", m.exchangeName, err)
			switch {
			case m.useMultiConnectionManagement:
				if repairErr := m.repairManagedConnections(ctx, false); repairErr != nil {
					log.Errorln(log.WebsocketMgr, repairErr)
				}
			case m.IsConnected():
				if shutdownErr := m.shutdownLost(ctx, err); shutdownErr != nil {
					log.Errorf(log.WebsocketMgr, "%v websocket: connectionMonitor shutdown err: %s", m.exchangeName, shutdownErr)
				}
			default:
				m.state.CompareAndSwap(connectingState, disconnectedState)
			}
		}
		// Speedier reconnection, instead of waiting for the next cycle.
		if !m.useMultiConnectionManagement && m.IsEnabled() && !m.IsConnected() && !m.IsConnecting() {
			if connectErr := m.Connect(ctx); connectErr != nil {
				log.Errorln(log.WebsocketMgr, connectErr)
			}
		}
		if !errors.Is(err, errConnectionFault) {
			if err := m.DataHandler.Send(ctx, err); err != nil {
				log.Errorf(log.WebsocketMgr, "%v websocket: connectionMonitor data handler err: %s", m.exchangeName, err)
			}
		}
	case <-t.C:
		if m.verbose {
			log.Debugf(log.WebsocketMgr, "%v websocket: running connection monitor cycle", m.exchangeName)
		}
		if !m.IsEnabled() {
			if m.verbose {
				log.Debugf(log.WebsocketMgr, "%v websocket: connectionMonitor - websocket disabled, shutting down", m.exchangeName)
			}
			if m.IsConnected() {
				if err := m.Shutdown(); err != nil {
					log.Errorln(log.WebsocketMgr, err)
				}
			}
			if m.verbose {
				log.Debugf(log.WebsocketMgr, "%v websocket: connection monitor exiting", m.exchangeName)
			}
			t.Stop()
			m.connectionMonitorRunning.Store(false)
			return true
		}
		if !m.IsConnecting() && !m.IsConnected() {
			err := m.Connect(ctx)
			if err != nil {
				log.Errorln(log.WebsocketMgr, err)
			}
		} else if m.useMultiConnectionManagement && m.IsConnected() {
			if err := m.repairManagedConnections(ctx, true); err != nil {
				log.Errorln(log.WebsocketMgr, err)
			}
		}
		t.Reset(m.connectionMonitorDelay)
	}
	return false
}

// monitorTraffic checks the shared traffic signal for legacy connectors, whose sockets share one lifecycle.
func (m *Manager) monitorTraffic(ctx context.Context) func() bool {
	return func() bool {
		return m.observeTraffic(time.After(m.trafficTimeout), func() {
			go func() {
				if err := m.shutdownLost(ctx, errTrafficTimeout); err != nil {
					log.Errorf(log.WebsocketMgr, "%v websocket: trafficMonitor shutdown err: %s", m.exchangeName, err)
				}
			}()
		})
	}
}

func (m *Manager) observeTraffic(timeout <-chan time.Time, onTimeout func()) bool {
	select {
	case <-m.ShutdownC:
		if m.verbose {
			log.Debugf(log.WebsocketMgr, "%v websocket: trafficMonitor shutdown message received", m.exchangeName)
		}
	case <-timeout:
		if m.IsConnecting() || signalReceived(m.TrafficAlert) {
			return false
		}
		if m.verbose {
			log.Warnf(log.WebsocketMgr, "%v websocket: has not received a traffic alert in %v. Reconnecting", m.exchangeName, m.trafficTimeout)
		}
		if m.IsConnected() && onTimeout != nil {
			onTimeout()
		}
	}
	return true
}

// signalReceived checks if a signal has been received, this also clears the signal.
func signalReceived(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// GetConnection returns the first available connection for a websocket by message filter (defined in exchange package _wrapper.go websocket connection)
// for request and response handling in a multi connection context.
func (m *Manager) GetConnection(messageFilter any) (Connection, error) {
	if err := common.NilGuard(m); err != nil {
		return nil, err
	}
	if messageFilter == nil {
		return nil, fmt.Errorf("%w: messageFilter", common.ErrNilPointer)
	}

	m.connectionManagerMu.RLock()
	defer m.connectionManagerMu.RUnlock()

	if !m.useMultiConnectionManagement {
		return nil, fmt.Errorf("%s: multi connection management not enabled %w please use exported Conn and AuthConn fields", m.exchangeName, errCannotObtainOutboundConnection)
	}

	if !m.IsConnected() {
		return nil, ErrNotConnected
	}

	var matched bool
	for _, ws := range m.connectionManager {
		if ws.setup.MessageFilter != messageFilter {
			continue
		}
		matched = true
		for _, conn := range ws.connections {
			if c, ok := conn.(*connection); ok && (c.establishing.Load() || !c.IsConnected()) {
				continue
			}
			return conn, nil
		}
	}
	if matched {
		return nil, fmt.Errorf("%s: %w associated with message filter: '%v'", m.exchangeName, ErrNotConnected, messageFilter)
	}

	return nil, fmt.Errorf("%s: %w associated with message filter: '%v'", m.exchangeName, ErrRequestRouteNotFound, messageFilter)
}
