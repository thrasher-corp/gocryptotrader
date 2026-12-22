package websocket

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket/orderbookmanager"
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
	errAuthenticatedEndpointsUnavailable    = errors.New("authenticated endpoints cannot be used")
	errTrafficTimeout                       = errors.New("traffic timeout")
	errOptionalConnectionSubscriptions      = errors.New("an optional connection cannot take subscriptions")
	errOptionalConnectionUnsupported        = errors.New("optional connections need multi-connection management")
)

// An optional connection that is not up is dialled again this long after its last attempt started. Each of its dials is
// bounded, so that Connect does not wait out a handshake timeout
const (
	optionalConnectionRetryDelay  = 30 * time.Second
	optionalConnectionDialTimeout = 10 * time.Second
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
	DataHandler                   *stream.Relay
	Match                         *Match
	ShutdownC                     chan struct{}
	Wg                            sync.WaitGroup
	Orderbook                     orderbookmanager.Orderbook
	Trade                         trade.Trade // Trade is a notifier for trades
	Fills                         fill.Fills  // Fills is a notifier for fills
	TrafficAlert                  chan struct{}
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
	setup         *ConnectionSetup
	subscriptions *subscription.Store
	connections   []Connection
	downSince     time.Time
	// optionalRetryAt is the earliest time an optional connection that is not up is dialled again, a retry delay after its
	// last attempt started, so that one failing or lost soon after it connects is dialled at most once per delay. It and
	// the other optional fields are guarded by the manager's m
	optionalRetryAt time.Time
	// optionalAttempt is the connection an attempt is establishing, nil while none runs and once a shutdown has ended it
	optionalAttempt *connection
	// optionalReaderDone is closed once the last attempt's connection is no longer read
	optionalReaderDone chan struct{}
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

	m.useMultiConnectionManagement = s.UseMultiConnectionManagement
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
	if m.TrafficAlert == nil {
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
		if c.Optional && !c.SubscriptionsNotRequired {
			return fmt.Errorf("%w: %w", errConnSetup, errOptionalConnectionSubscriptions)
		}

		if c.MessageFilter != nil && !reflect.TypeOf(c.MessageFilter).Comparable() {
			return errMessageFilterNotComparable
		}
		if c.MaxSubscriptions < 0 {
			return fmt.Errorf("%w: %w", errConnSetup, errInvalidMaxSubscriptions)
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

	if c.Optional {
		return fmt.Errorf("%w: %w", errConnSetup, errOptionalConnectionUnsupported)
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

// createConnection dials a new connection for the websocket, then tracks it, reads its messages and authenticates it.
// The caller must hold m.m
func (m *Manager) createConnection(ctx context.Context, ws *websocket) (Connection, error) {
	conn := m.createConnectionFromSetup(ws.setup)
	authenticate, err := m.dialConnection(ctx, conn, ws.setup)
	if err != nil {
		return nil, err
	}

	m.trackConnection(conn, ws)

	m.Wg.Add(1)
	go m.Reader(ctx, conn, ws.setup.Handler)

	if authenticate {
		if err := authenticateConnection(ctx, conn, ws.setup); err != nil {
			// Released so a later flush or request cannot reuse the connection without a login
			m.connectionManagerMu.Lock()
			defer m.connectionManagerMu.Unlock()
			delete(m.connections, conn)
			ws.connections = slices.DeleteFunc(ws.connections, func(c Connection) bool { return c == conn })
			return nil, err
		}
	}
	return conn, nil
}

// dialConnection runs the setup's connector on conn and reports whether conn is to be authenticated. It closes conn
// when it returns an error, which is errAuthenticatedEndpointsUnavailable when authenticated endpoints stopped being
// usable during the dial of a setup needing them, for the caller to leave the setup unconnected as it would have before
// the dial
func (m *Manager) dialConnection(ctx context.Context, conn *connection, setup *ConnectionSetup) (authenticate bool, err error) {
	// The connection is only tracked once connected, so a rollback cannot reach it; close it here in case the
	// connector dialled before failing.
	if err := setup.Connector(ctx, conn); err != nil {
		return false, fmt.Errorf("%w: %w", common.ErrFatal, common.AppendError(err, conn.Shutdown()))
	}

	if !conn.IsConnected() {
		return false, fmt.Errorf("%w: %w", common.ErrFatal, common.AppendError(ErrNotConnected, conn.Shutdown()))
	}

	// Read once, so that a connection needing a login is never kept without one
	canAuthenticate := m.CanUseAuthenticatedEndpoints()
	if setup.AuthenticatedOnly && !canAuthenticate {
		if err := conn.Shutdown(); err != nil {
			log.Warnf(log.WebsocketMgr, "%s websocket: [URL:%s] failed to close a connection that cannot be authenticated: %v", m.exchangeName, setup.URL, err)
		}
		return false, errAuthenticatedEndpointsUnavailable
	}
	return setup.Authenticate != nil && canAuthenticate, nil
}

// authenticateConnection runs the setup's login on conn, closing conn when it fails
func authenticateConnection(ctx context.Context, conn *connection, setup *ConnectionSetup) error {
	err := setup.Authenticate(ctx, conn)
	if err == nil {
		return nil
	}
	// A connection already closed, by its handler for example, is no failure to close it, as when an optional
	// connection is dropped
	err = common.AppendError(err, common.ExcludeError(conn.Shutdown(), net.ErrClosed))
	return fmt.Errorf("%w %w: %w", common.ErrFatal, errFailedToAuthenticate, err)
}

// createConnectionFromSetup returns a websocket connection from a setup
// configuration. This is used for setting up new connections on the fly.
func (m *Manager) createConnectionFromSetup(c *ConnectionSetup) *connection {
	connectionURL := m.GetWebsocketURL()
	if c.URL != "" {
		connectionURL = c.URL
	}
	match := m.Match
	if m.useMultiConnectionManagement {
		// If we are using multi connection management, we can decouple
		// the match from the global match and have a match per connection.
		match = NewMatch()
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
		Traffic:              m.TrafficAlert,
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
// Optional connections are connected once the others are up and the websocket counts as connected. Connect waits for
// them and returns an error from one with the others left up. Shutting the websocket down meanwhile ends their attempts.
func (m *Manager) Connect(ctx context.Context) error {
	var optional common.ErrorCollector
	err := m.start(ctx, &optional)
	return common.AppendError(err, optional.Collect())
}

// start connects the websocket and starts connecting its optional connections, whose failures optional collects
func (m *Manager) start(ctx context.Context, optional *common.ErrorCollector) error {
	if m.IsEnabled() && !m.IsConnecting() && !m.IsConnected() && m.preConnect != nil {
		m.preConnect(ctx)
	}
	m.m.Lock()
	defer m.m.Unlock()
	err := m.connect(ctx)
	if !errors.Is(err, errAlreadyConnected) {
		m.connectOptional(ctx, optional)
	}
	return err
}

// reconnect connects a websocket the connection monitor found disconnected, without waiting for its optional
// connections, which leaves the monitor free to handle the next fault
func (m *Manager) reconnect(ctx context.Context) {
	var optional common.ErrorCollector
	if err := m.start(ctx, &optional); err != nil {
		log.Errorln(log.WebsocketMgr, err)
	}
	go logOptionalFailures(&optional)
}

// restart shuts the websocket down and connects it again, without waiting for its optional connections, whose attempts
// outlive ctx
// assumes m.m is held
func (m *Manager) restart(ctx context.Context) error {
	if err := m.shutdown(); err != nil {
		return err
	}
	err := m.connect(ctx)
	var optional common.ErrorCollector
	m.connectOptional(context.WithoutCancel(ctx), &optional)
	go logOptionalFailures(&optional)
	return err
}

// logOptionalFailures waits for the attempts at optional connections and logs those that failed
func logOptionalFailures(optional *common.ErrorCollector) {
	if err := optional.Collect(); err != nil {
		log.Errorln(log.WebsocketMgr, err)
	}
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

	// multiConnectFatalError is a fatal error that will cause all connections to
	// be shutdown and the websocket to be disconnected.
	var multiConnectFatalError error

	// subscriptionError is a non-fatal error that does not shutdown connections
	var subscriptionError error

	// TODO: Implement concurrency below.
	for i, ws := range connectionManager {
		ws.optionalRetryAt = time.Time{}
		if ws.setup.AuthenticatedOnly && !m.CanUseAuthenticatedEndpoints() {
			continue
		}
		var subs subscription.List
		if !ws.setup.SubscriptionsNotRequired {
			if ws.setup.GenerateSubscriptions == nil {
				multiConnectFatalError = fmt.Errorf("cannot connect to [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, errWebsocketSubscriptionsGeneratorUnset)
				break
			}

			var err error
			subs, err = ws.setup.GenerateSubscriptions(ctx) // regenerate state on new connection
			var generationError error
			if err != nil {
				generationError = fmt.Errorf("subscription error on [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, err)
			}
			var fatalErr error
			subscriptionError, fatalErr = collectSubscriptionGenerationError(subscriptionError, generationError)
			if fatalErr != nil {
				multiConnectFatalError = fmt.Errorf("%s websocket: %w", m.exchangeName, common.AppendError(ErrSubscriptionFailure, err))
				break
			}

			if len(subs) == 0 {
				// If no subscriptions are generated, we skip this connection.
				if m.verbose {
					log.Debugf(log.WebsocketMgr, "%s websocket: no subscriptions generated for [conn:%d] [URL:%s], skipping", m.exchangeName, i+1, ws.setup.URL)
				}
				continue
			}
		}

		if ws.setup.Connector == nil {
			multiConnectFatalError = fmt.Errorf("cannot connect to [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, errNoConnectFunc)
			break
		}
		if ws.setup.Handler == nil {
			multiConnectFatalError = fmt.Errorf("cannot connect to [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, errWebsocketDataHandlerUnset)
			break
		}
		if ws.setup.Optional {
			continue // Connected once the others are up
		}
		if ws.setup.Subscriber == nil && !ws.setup.SubscriptionsNotRequired {
			multiConnectFatalError = fmt.Errorf("cannot connect to [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, errWebsocketSubscriberUnset)
			break
		}

		if ws.setup.SubscriptionsNotRequired && len(subs) == 0 {
			if err := m.createConnectAndSubscribe(ctx, ws, nil); err != nil {
				if errors.Is(err, errAuthenticatedEndpointsUnavailable) {
					continue
				}
				multiConnectFatalError = fmt.Errorf("cannot connect to [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, err)
				break
			}
			if m.verbose {
				log.Debugf(log.WebsocketMgr, "%s websocket: [URL:%s] connected", m.exchangeName, ws.setup.URL)
			}
			continue
		}

		// Pre-pass: absorb trackable logical subscriptions onto already-managed connections before batching/capacity routing to avoid misplacement.
		remainingSubs, err := m.absorbTrackableSubscriptionsAndValidate(ctx, ws, subs)
		if err != nil {
			subscriptionError = common.AppendError(subscriptionError, fmt.Errorf("subscription error on [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, err))
			continue
		}
		if len(remainingSubs) == 0 {
			if m.verbose {
				log.Debugf(log.WebsocketMgr, "%s websocket: [URL:%s] tracked logical subscriptions on existing connection. [Total Subs: %d] [Tracked: %d]", m.exchangeName, ws.setup.URL, len(subs), len(subs))
			}
			continue
		}

		for _, batchCandidates := range common.Batch(remainingSubs, m.maxSubscriptions(ws)) {
			batchRemainingSubs, err := m.absorbTrackableSubscriptionsAndValidate(ctx, ws, batchCandidates)
			if err != nil {
				subscriptionError = common.AppendError(subscriptionError, fmt.Errorf("subscription error on [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, err))
				continue
			}
			if len(batchRemainingSubs) == 0 {
				if m.verbose {
					log.Debugf(log.WebsocketMgr, "%s websocket: [URL:%s] tracked logical subscriptions on existing connection. [Total Subs: %d] [Tracked: %d]", m.exchangeName, ws.setup.URL, len(subs), len(batchCandidates))
				}
				continue
			}
			if err := m.createConnectAndSubscribe(ctx, ws, batchRemainingSubs); err != nil {
				if errors.Is(err, errAuthenticatedEndpointsUnavailable) {
					break
				}
				if errors.Is(err, common.ErrFatal) {
					multiConnectFatalError = fmt.Errorf("cannot connect to [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, err)
					break
				}
				subscriptionError = common.AppendError(subscriptionError, fmt.Errorf("subscription error on [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, err))
				continue
			}
			if m.verbose {
				log.Debugf(log.WebsocketMgr, "%s websocket: [URL:%s] connected. [Total Subs: %d] [Subscribed: %d]", m.exchangeName, ws.setup.URL, len(subs), len(batchRemainingSubs))
			}
		}

		if multiConnectFatalError != nil {
			break
		}
	}

	if multiConnectFatalError != nil {
		// Roll back any successful connections, as a failed single connection is, so their readers have stopped and any
		// orderbooks they loaded are invalidated before the next attempt
		nonFatalCloseConnectionErrors, err := m.teardown()
		if nonFatalCloseConnectionErrors != nil {
			log.Errorln(log.WebsocketMgr, nonFatalCloseConnectionErrors)
		}
		return common.AppendError(multiConnectFatalError, err)
	}

	// Assume connected state here. All connections have been established.
	// All subscriptions have been sent and stored. All data received is being
	// handled by the appropriate data handler.
	m.setState(connectedState)

	m.Wg.Add(1)
	go m.monitorFrame(ctx, &m.Wg, m.monitorTraffic)

	m.reportConnectionsRestored(ctx)

	return subscriptionError
}

// dropOptionalConnection releases an optional connection that was lost, returning err with any error releasing it other
// than closing a socket already closed
// assumes m.m is held
func (m *Manager) dropOptionalConnection(ws *websocket, err error) error {
	m.connectionManagerMu.Lock()
	defer m.connectionManagerMu.Unlock()
	for _, conn := range ws.connections {
		err = common.AppendError(err, common.ExcludeError(conn.Shutdown(), net.ErrClosed))
		conn.Subscriptions().Clear()
		delete(m.connections, conn)
	}
	ws.connections = nil
	ws.subscriptions.Clear()
	return err
}

// retryOptional starts connecting the optional connections that are down and due another attempt, once the lock is free.
// It returns without taking the lock for a websocket that has none
func (m *Manager) retryOptional(ctx context.Context) {
	if !slices.ContainsFunc(m.snapshotConnectionManager(), func(ws *websocket) bool { return ws.setup.Optional }) {
		return
	}
	m.m.Lock()
	defer m.m.Unlock()
	var optional common.ErrorCollector
	m.connectOptional(ctx, &optional)
	if m.verbose {
		go func() {
			if err := optional.Collect(); err != nil {
				log.Debugf(log.WebsocketMgr, "%s websocket: %v, retrying in %s", m.exchangeName, err, optionalConnectionRetryDelay)
			}
		}()
	}
}

// connectOptional releases the optional connections that were lost and starts an attempt at each optional setup that is
// down and due one, all while the websocket is connected. The attempts run at the same time, and optional collects their
// failures. Each setup has one attempt at a time, and none before its last connection's handler has returned, as a
// connector may reset what that handler is using
// assumes m.m is held
func (m *Manager) connectOptional(ctx context.Context, optional *common.ErrorCollector) {
	if !m.IsEnabled() || !m.IsConnected() {
		return
	}
	for i, ws := range m.snapshotConnectionManager() {
		if !ws.setup.Optional || ws.optionalAttempt != nil || !ws.optionalReaderReturned() {
			continue
		}
		m.releaseLostOptional(ctx, ws)
		if ws.setup.AuthenticatedOnly && !m.CanUseAuthenticatedEndpoints() {
			continue
		}
		if time.Now().Before(ws.optionalRetryAt) {
			continue
		}
		attempt := m.startOptional(ctx, ws)
		optional.Go(func() error {
			if err := attempt(); err != nil {
				return fmt.Errorf("cannot connect to optional [conn:%d] [URL:%s]: %w", i+1, ws.setup.URL, err)
			}
			return nil
		})
	}
}

// releaseLostOptional releases an optional setup's connection, if it has one, once its reader has returned. One a fault
// dropped is reported lost, while one that was shut down is not, as a websocket shut down is not
// assumes m.m is held
func (m *Manager) releaseLostOptional(ctx context.Context, ws *websocket) {
	conns := m.snapshotManagedConnections(ws)
	if len(conns) == 0 {
		return
	}
	var fault error
	if conn, ok := conns[0].(*connection); ok {
		select {
		case fault = <-conn.readMessageErrors:
			m.reportOptionalConnectionLost(ctx, ws, fault)
		default:
		}
	}
	if err := m.dropOptionalConnection(ws, fault); err != nil {
		log.Warnf(log.WebsocketMgr, "%s websocket: [URL:%s] optional connection lost: %v", m.exchangeName, ws.setup.URL, err)
	} else {
		log.Warnf(log.WebsocketMgr, "%s websocket: [URL:%s] optional connection lost", m.exchangeName, ws.setup.URL)
	}
}

// startOptional starts an attempt at an optional setup's connection and returns the function that makes it, which has to
// run without m.m held. Shutting the websocket down ends the attempt and waits for its dial, login and reader
// assumes m.m is held
func (m *Manager) startOptional(ctx context.Context, ws *websocket) (attempt func() error) {
	ws.optionalRetryAt = time.Now().Add(optionalConnectionRetryDelay)
	// The connection is released on its own while the others stay up, so the connection monitor finds its faults
	// instead of reconnecting the websocket, and shutting it down stops its routines and ends its context
	ctx, cancel := context.WithCancel(ctx)
	stop, readerDone := make(chan struct{}), make(chan struct{})
	conn := m.createConnectionFromSetup(ws.setup)
	conn.readMessageErrors, conn.shutdown = make(chan error, 1), stop
	conn.stopRoutines = sync.OnceFunc(func() {
		close(stop)
		cancel()
	})
	ws.optionalAttempt, ws.optionalReaderDone = conn, readerDone
	m.Wg.Add(1)
	return func() error {
		keep, err := m.loginOptional(ctx, conn, ws.setup, readerDone)
		m.Wg.Done()
		return m.settleOptional(ctx, ws, conn, keep, err)
	}
}

// loginOptional dials an optional setup's connection, reads its messages and logs in to it. The connection is closed if
// that fails or, once its connector has returned, if ctx ends before keep is called, which then returns false. Only the
// dial is bounded: the login waits on its requests' own response limits, so that a slow server is not cut off partway
// through
func (m *Manager) loginOptional(ctx context.Context, conn *connection, setup *ConnectionSetup, readerDone chan<- struct{}) (keep func() bool, err error) {
	dialCtx, cancel := context.WithTimeout(ctx, optionalConnectionDialTimeout)
	defer cancel()
	authenticate, err := m.dialConnection(dialCtx, conn, setup)
	if err != nil {
		close(readerDone)
		return nil, err
	}
	keep = context.AfterFunc(ctx, func() { _ = conn.Shutdown() })
	// A connector can keep the connection it dialled for requests, so its reader starts before the login. The reader's
	// own count in m.Wg ends before readerDone is closed, so another has a shutdown wait until then
	m.Wg.Add(1)
	m.Wg.Go(func() {
		defer close(readerDone)
		m.Reader(ctx, conn, setup.Handler)
	})
	if authenticate {
		err = authenticateConnection(ctx, conn, setup)
	}
	return keep, err
}

// settleOptional ends an attempt at an optional setup, keeping the connection it established. Neither an attempt that
// shutting the websocket down ended nor one that found authenticated endpoints unusable is a failure
func (m *Manager) settleOptional(ctx context.Context, ws *websocket, conn *connection, keep func() bool, err error) error {
	m.m.Lock()
	defer m.m.Unlock()
	if ws.optionalAttempt != conn {
		return nil // A shutdown ended the attempt
	}
	ws.optionalAttempt = nil
	if errors.Is(err, errAuthenticatedEndpointsUnavailable) {
		return nil
	}
	if err != nil {
		return err
	}
	if !keep() {
		return ErrNotConnected
	}
	m.trackConnection(conn, ws)
	log.Infof(log.WebsocketMgr, "%s websocket: [URL:%s] optional connection established", m.exchangeName, ws.setup.URL)
	// A setup lost, alone or with the websocket, is restored here
	m.reportConnectionsRestored(ctx)
	return nil
}

// optionalReaderReturned reports whether the last attempt's connection is no longer read, true before the first attempt;
// the caller holds the manager's m
func (ws *websocket) optionalReaderReturned() bool {
	if ws.optionalReaderDone == nil {
		return true
	}
	select {
	case <-ws.optionalReaderDone:
		return true
	default:
		return false
	}
}

// reportOptionalConnectionLost marks an optional connection's setup down when a fault drops the connection while the
// websocket stays connected.
// Informs DataHandler consumers of the outage.
func (m *Manager) reportOptionalConnectionLost(ctx context.Context, ws *websocket, reason error) {
	m.connectionManagerMu.Lock()
	if len(ws.connections) == 0 || !ws.downSince.IsZero() {
		m.connectionManagerMu.Unlock()
		return
	}
	ws.downSince = time.Now()
	report := ConnectionLost{
		URL:           ws.setup.URL,
		MessageFilter: ws.setup.MessageFilter,
		Subscriptions: ws.subscriptions.List(),
		Err:           reason,
	}
	m.connectionManagerMu.Unlock()
	if err := m.DataHandler.Send(ctx, report); err != nil {
		log.Errorf(log.WebsocketMgr, "%v websocket: reporting connection down: %s", m.exchangeName, err)
	}
}

// reportConnectionsLost marks every setup that has connections down.
// Informs DataHandler consumers of the outage.
func (m *Manager) reportConnectionsLost(ctx context.Context, reason error) {
	var reports []ConnectionLost
	now := time.Now()
	m.connectionManagerMu.Lock()
	if m.useMultiConnectionManagement {
		for _, ws := range m.connectionManager {
			if ws == nil || ws.setup == nil || len(ws.connections) == 0 || !ws.downSince.IsZero() {
				continue
			}
			ws.downSince = now
			reports = append(reports, ConnectionLost{
				URL:           ws.setup.URL,
				MessageFilter: ws.setup.MessageFilter,
				Subscriptions: ws.subscriptions.List(),
				Err:           reason,
			})
		}
	} else if m.downSince.IsZero() {
		m.downSince = now
		reports = append(reports, ConnectionLost{
			URL:           m.defaultURL,
			Subscriptions: m.subscriptions.List(),
			Err:           reason,
		})
	}
	m.connectionManagerMu.Unlock()

	for _, report := range reports {
		if err := m.DataHandler.Send(ctx, report); err != nil {
			log.Errorf(log.WebsocketMgr, "%v websocket: reporting connection down: %s", m.exchangeName, err)
		}
	}
}

// reportConnectionsRestored reports every lost setup that has connections again.
// Informs DataHandler consumers of the restoration.
func (m *Manager) reportConnectionsRestored(ctx context.Context) {
	now := time.Now()
	var reports []ConnectionRestored
	m.connectionManagerMu.Lock()
	for _, ws := range m.connectionManager {
		if ws == nil || ws.setup == nil || ws.downSince.IsZero() || len(ws.connections) == 0 {
			continue
		}
		reports = append(reports, ConnectionRestored{
			URL:           ws.setup.URL,
			MessageFilter: ws.setup.MessageFilter,
			Subscriptions: ws.subscriptions.List(),
			Downtime:      now.Sub(ws.downSince),
		})
		ws.downSince = time.Time{}
	}
	m.connectionManagerMu.Unlock()
	for _, report := range reports {
		if err := m.DataHandler.Send(ctx, report); err != nil {
			log.Errorf(log.WebsocketMgr, "%v websocket: reporting connection up: %s", m.exchangeName, err)
		}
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
func (m *Manager) createConnectAndSubscribe(ctx context.Context, ws *websocket, subs subscription.List) error {
	if maxSubs := m.maxSubscriptions(ws); maxSubs > 0 && len(subs) > maxSubs {
		return fmt.Errorf("%w %w: max subs allowed %d, requested %d", common.ErrFatal, errSubscriptionsExceedsLimit, maxSubs, len(subs))
	}

	conn, err := m.createConnection(ctx, ws)
	if err != nil {
		return err
	}

	if ws.setup.SubscriptionsNotRequired {
		if len(subs) != 0 {
			return fmt.Errorf("%w %w: subscriptions were provided but not required", common.ErrFatal, ErrSubscriptionFailure)
		}
		return nil
	}

	if err := ws.setup.Subscriber(ctx, conn, subs); err != nil {
		return common.AppendError(fmt.Errorf("%w: %w", ErrSubscriptionFailure, err), recordConnectionSubscriptions(conn.Subscriptions(), ws.subscriptions, subs))
	}
	if missing := ws.subscriptions.Missing(subs); len(missing) > 0 {
		return common.AppendError(fmt.Errorf("%w: %w %q", ErrSubscriptionFailure, ErrSubscriptionsNotAdded, missing), recordConnectionSubscriptions(conn.Subscriptions(), ws.subscriptions, subs))
	}

	connSubsStore := conn.Subscriptions()
	for _, sub := range ws.subscriptions.Contained(subs) {
		// Store subscription against this specific connection for tracking
		if err := connSubsStore.Add(sub); err != nil {
			return fmt.Errorf("%w: adding subscriptions to the specific connection subscription store: %w", ErrSubscriptionFailure, err)
		}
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

// Enable enables the exchange websocket protocol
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
// sockets and readers behind. Close errors are returned separately as they are non-fatal, apart from those of optional
// connections still being established, which are dropped with their attempts. The caller must hold m.m.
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
		if ws.optionalAttempt != nil {
			ws.optionalAttempt.stopRoutines() // Its context ends its dial and login, and closes its connection
			ws.optionalAttempt = nil
		}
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
		if _, err := url.ParseRequestURI(proxyAddr); err != nil {
			return fmt.Errorf("%v websocket: cannot set proxy address: %w", m.exchangeName, err)
		}

		if m.proxyAddr == proxyAddr {
			return fmt.Errorf("%v websocket: %w '%v'", m.exchangeName, errSameProxyAddress, m.proxyAddr)
		}

		log.Debugf(log.ExchangeSys, "%s websocket: setting websocket proxy: %s", m.exchangeName, proxyAddr)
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
	return m.restart(ctx)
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
			log.Warnf(log.WebsocketMgr, "%v websocket has been disconnected. Reason: %v", m.exchangeName, err)
			if m.IsConnected() {
				if shutdownErr := m.shutdownLost(ctx, err); shutdownErr != nil {
					log.Errorf(log.WebsocketMgr, "%v websocket: connectionMonitor shutdown err: %s", m.exchangeName, shutdownErr)
				}
			} else {
				m.state.CompareAndSwap(connectingState, disconnectedState)
			}
		}
		// Speedier reconnection, instead of waiting for the next cycle.
		if m.IsEnabled() && (!m.IsConnected() && !m.IsConnecting()) {
			m.reconnect(ctx)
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
			m.reconnect(ctx)
		} else if m.IsConnected() {
			m.retryOptional(ctx)
		}
		t.Reset(m.connectionMonitorDelay)
	}
	return false
}

// monitorTraffic monitors to see if there has been traffic within the trafficTimeout time window. If there is no traffic
// the connection is shutdown and will be reconnected by the connectionMonitor routine.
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

	m.m.Lock()
	defer m.m.Unlock()

	if !m.useMultiConnectionManagement {
		return nil, fmt.Errorf("%s: multi connection management not enabled %w please use exported Conn and AuthConn fields", m.exchangeName, errCannotObtainOutboundConnection)
	}

	if !m.IsConnected() {
		return nil, ErrNotConnected
	}

	m.connectionManagerMu.RLock()
	defer m.connectionManagerMu.RUnlock()
	for _, ws := range m.connectionManager {
		if ws.setup.MessageFilter != messageFilter {
			continue
		}
		if len(ws.connections) == 0 {
			return nil, fmt.Errorf("%s: %s %w associated with message filter: '%v'", m.exchangeName, ws.setup.URL, ErrNotConnected, messageFilter)
		}
		return ws.connections[0], nil
	}

	return nil, fmt.Errorf("%s: %w associated with message filter: '%v'", m.exchangeName, ErrRequestRouteNotFound, messageFilter)
}
