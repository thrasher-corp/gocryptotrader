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
	errAuthenticatedEndpointsUnavailable    = errors.New("authenticated endpoints cannot be used")
	errTrafficTimeout                       = errors.New("traffic timeout")
	errOptionalConnectionUnsupported        = errors.New("optional connections need multi-connection management")
)

// While the websocket is connected, its monitor dials an optional setup that is down again this long after its last attempt
// started, and a flush of the setup's subscriptions does so sooner. Each dial is bounded, so that Connect does not wait out
// a handshake timeout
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
	// missing is what an optional setup would stream but does not, as it is down or was refused it, as of its last attempt,
	// loss or flush. It is written with the manager's m and connectionManagerMu held, and read with either
	missing subscription.List
	// readers counts the connections still being read, those no longer in connections included
	readers atomic.Int32
	// optionalRetryAt is the earliest time a connected websocket's monitor dials an optional setup that is down again, a
	// retry delay after its last attempt started, so that it dials one failing or lost soon after it connects at most once
	// per delay. It and optionalAttempt are guarded by the manager's m
	optionalRetryAt time.Time
	// optionalAttempt is the attempt being made at the setup's connections, nil while none is and once one has been ended
	optionalAttempt *optionalAttempt
}

type optionalAttempt struct {
	// cancel ends the attempt, closing the connection it is making
	cancel context.CancelFunc
	// done is closed once the attempt dials, logs in and subscribes no more
	done chan struct{}
	// err is why the attempt failed, set before done is closed
	err error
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

// createConnection dials a new connection for the websocket, then tracks it, reads its messages and authenticates it. An
// optional setup's connection is given end, which ends ctx, and any other nil. The caller must hold m.m unless it is
// making an attempt at an optional setup
func (m *Manager) createConnection(ctx context.Context, end context.CancelFunc, ws *websocket) (Connection, error) {
	conn := m.createConnectionFromSetup(ws.setup)
	dialCtx := ctx
	if end != nil {
		// The connection is released while other setups' stay up, so the connection monitor finds its faults instead of
		// reconnecting the websocket, and shutting it down stops its routines
		stop := make(chan struct{})
		conn.readMessageErrors, conn.shutdown = make(chan error, 1), stop
		conn.stopRoutines = sync.OnceFunc(func() {
			close(stop)
			end()
		})
		// Only the dial is bounded: the login waits on its requests' own response limits, so that a slow server is not cut
		// off partway through
		var cancel context.CancelFunc
		dialCtx, cancel = context.WithTimeout(ctx, optionalConnectionDialTimeout)
		defer cancel()
	}
	authenticate, err := m.dialConnection(dialCtx, conn, ws.setup)
	if err != nil {
		return nil, err
	}
	if end != nil {
		context.AfterFunc(ctx, func() { _ = conn.Shutdown() })
	}

	m.trackConnection(conn, ws)

	// A connector can keep the connection it dialled for requests, so its reader starts before the login. The reader's own
	// count in m.Wg ends before it is recorded as returned, so another has a shutdown wait until then
	ws.readers.Add(1)
	m.Wg.Add(1)
	m.Wg.Go(func() {
		m.Reader(ctx, conn, ws.setup.Handler)
		conn.readerReturned.Store(true)
		ws.readers.Add(-1)
	})

	if authenticate {
		if err := authenticateConnection(ctx, conn, ws.setup); err != nil {
			// Released so a later flush or request cannot reuse the connection without a login
			m.untrackConnection(conn, ws)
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

// hasConnections reports whether any setup has a connection, one that only carries requests included
func (m *Manager) hasConnections() bool {
	m.connectionManagerMu.RLock()
	defer m.connectionManagerMu.RUnlock()
	return len(m.connections) != 0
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

func (m *Manager) untrackConnection(conn Connection, ws *websocket) {
	m.connectionManagerMu.Lock()
	defer m.connectionManagerMu.Unlock()
	delete(m.connections, conn)
	ws.connections = slices.DeleteFunc(ws.connections, func(c Connection) bool { return c == conn })
}

// Connect initiates a websocket connection by using a package defined connection
// function. Once running, the connection monitor retries a disconnected websocket while it is enabled, so callers
// should not retry it themselves. It is not started when there is nothing to connect (no connector in single
// connection mode, no connection setups in multi connection mode) or when a multi connection attempt leaves the
// websocket disconnected after ctx has ended. The monitor reuses the ctx of the attempt that started it for every
// retry and reconnection, even after it ends, so pass a ctx that stays live for as long as the websocket is wanted.
// Optional connections are connected once the others are up and the websocket counts as connected. One with only optional
// streams counts as connected once the first of them is up. Connect waits for them and returns an error from one with the
// others left up. Shutting the websocket down meanwhile ends their attempts.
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
	err := m.connect(ctx, ctx, optional)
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

// restart shuts the websocket down and connects it again. It waits for an optional connection only when the websocket has
// no other, and only while ctx lasts, and the attempts still being made as it returns outlive ctx
// assumes m.m is held
func (m *Manager) restart(ctx context.Context) error {
	if err := m.shutdown(); err != nil {
		return err
	}
	var optional common.ErrorCollector
	optionalCtx := context.WithoutCancel(ctx)
	err := m.connect(ctx, optionalCtx, &optional)
	m.connectOptional(optionalCtx, &optional)
	go logOptionalFailures(&optional)
	return err
}

// logOptionalFailures waits for the attempts at optional connections and logs those that failed
func logOptionalFailures(optional *common.ErrorCollector) {
	if err := optional.Collect(); err != nil {
		log.Errorln(log.WebsocketMgr, err)
	}
}

// connect connects the websocket under ctx. One left without a connection by its other setups starts connecting its
// optional streams, under optionalCtx and with optional collecting their failures, and is connected once one is up
// assumes m.m is held
func (m *Manager) connect(ctx, optionalCtx context.Context, optional *common.ErrorCollector) error {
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
		if ws.setup.Optional || m.lacksAuthentication(ws) {
			continue
		}
		subs, dial, setupError, err := m.prepareSetup(ctx, i, ws)
		subscriptionError = common.AppendError(subscriptionError, setupError)
		if dial {
			setupError, err = m.connectSetup(ctx, i, ws, subs)
			subscriptionError = common.AppendError(subscriptionError, setupError)
		}
		if err != nil {
			multiConnectFatalError = fmt.Errorf("cannot connect to [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, err)
			break
		}
	}

	if multiConnectFatalError == nil && !m.hasConnections() {
		multiConnectFatalError = awaitFirstOptional(ctx, m.connectOptional(optionalCtx, optional))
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

	// Assume connected state here. All connections but the optional ones have
	// been established. All of their subscriptions have been sent and stored.
	// All data received is being handled by the appropriate data handler.
	m.setState(connectedState)

	m.Wg.Add(1)
	go m.monitorFrame(ctx, &m.Wg, m.monitorTraffic)

	m.reportConnectionsRestored(ctx)

	return subscriptionError
}

// prepareSetup generates the subscriptions a setup is to stream and checks that it can be dialled, reporting whether it
// has a connection to make, as one with nothing to stream has none. A subscription error is of subscriptions missing from
// those generated, and any other leaves the setup unconnected
// assumes m.m is held
func (m *Manager) prepareSetup(ctx context.Context, i int, ws *websocket) (subs subscription.List, dial bool, subscriptionError, err error) {
	if !ws.setup.SubscriptionsNotRequired {
		if ws.setup.GenerateSubscriptions == nil {
			return nil, false, nil, errWebsocketSubscriptionsGeneratorUnset
		}

		var fatalErr error
		subs, err = ws.setup.GenerateSubscriptions(ctx) // regenerate state on new connection
		if subscriptionError, fatalErr = collectSubscriptionGenerationError(nil, err); fatalErr != nil {
			return nil, false, nil, fmt.Errorf("%s websocket: %w", m.exchangeName, common.AppendError(ErrSubscriptionFailure, err))
		}
		if subscriptionError != nil {
			subscriptionError = fmt.Errorf("subscription error on [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, subscriptionError)
		}

		if len(subs) == 0 {
			// If no subscriptions are generated, we skip this connection.
			if m.verbose {
				log.Debugf(log.WebsocketMgr, "%s websocket: no subscriptions generated for [conn:%d] [URL:%s], skipping", m.exchangeName, i+1, ws.setup.URL)
			}
			return nil, false, subscriptionError, nil
		}
	}

	switch {
	case ws.setup.Connector == nil:
		return subs, false, subscriptionError, errNoConnectFunc
	case ws.setup.Handler == nil:
		return subs, false, subscriptionError, errWebsocketDataHandlerUnset
	case ws.setup.Subscriber == nil && !ws.setup.SubscriptionsNotRequired:
		return subs, false, subscriptionError, errWebsocketSubscriberUnset
	}
	return subs, true, subscriptionError, nil
}

// connectSetup makes the connections a setup needs for subs and subscribes them. A subscription error leaves the
// connections up, and any other is of one that could not be made
func (m *Manager) connectSetup(ctx context.Context, i int, ws *websocket, subs subscription.List) (subscriptionError, err error) {
	if len(subs) == 0 {
		if err := m.createConnectAndSubscribe(ctx, ws, nil); err != nil {
			if errors.Is(err, errAuthenticatedEndpointsUnavailable) {
				return nil, nil
			}
			return nil, err
		}
		if m.verbose {
			log.Debugf(log.WebsocketMgr, "%s websocket: [URL:%s] connected", m.exchangeName, ws.setup.URL)
		}
		return nil, nil
	}

	// Pre-pass: absorb trackable logical subscriptions onto already-managed connections before batching/capacity routing to avoid misplacement.
	remainingSubs, err := m.absorbTrackableSubscriptionsAndValidate(ctx, ws, subs)
	if err != nil {
		return fmt.Errorf("subscription error on [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, err), nil
	}
	if len(remainingSubs) == 0 {
		if m.verbose {
			log.Debugf(log.WebsocketMgr, "%s websocket: [URL:%s] tracked logical subscriptions on existing connection. [Total Subs: %d] [Tracked: %d]", m.exchangeName, ws.setup.URL, len(subs), len(subs))
		}
		return nil, nil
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
				return subscriptionError, err
			}
			subscriptionError = common.AppendError(subscriptionError, fmt.Errorf("subscription error on [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, err))
			continue
		}
		if m.verbose {
			log.Debugf(log.WebsocketMgr, "%s websocket: [URL:%s] connected. [Total Subs: %d] [Subscribed: %d]", m.exchangeName, ws.setup.URL, len(subs), len(batchRemainingSubs))
		}
	}
	return subscriptionError, nil
}

// awaitFirstOptional waits for one of the attempts at optional streams to bring its connections up, and returns why when
// none does. Their websocket has no other connection, so it is only connected once one of them is. The attempts end with
// ctx until then
func awaitFirstOptional(ctx context.Context, attempts []*optionalAttempt) (errs error) {
	defer context.AfterFunc(ctx, func() {
		for _, attempt := range attempts {
			attempt.cancel()
		}
	})()
	outcomes := make(chan error, len(attempts))
	for _, attempt := range attempts {
		go func() {
			<-attempt.done
			outcomes <- attempt.err
		}()
	}
	for range attempts {
		if <-outcomes == nil {
			return nil
		}
	}
	// Combining them can add to the first one's own error, which that attempt still reports when another has succeeded
	for _, attempt := range attempts {
		errs = common.AppendError(errs, attempt.err)
	}
	return errs
}

// dropOptionalConnection releases an optional setup's connections, returning err with any error releasing them other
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

// retryOptional starts connecting the optional setups that are down and due another attempt, once the lock is free. A
// websocket left with nothing connected without their streams is disconnected, for the connection monitor to connect it
// again. It returns without taking the lock for a websocket that has no optional setup
func (m *Manager) retryOptional(ctx context.Context) {
	setups := m.snapshotConnectionManager()
	if !slices.ContainsFunc(setups, func(ws *websocket) bool { return ws.setup.Optional }) {
		return
	}
	m.m.Lock()
	defer m.m.Unlock()
	var optional common.ErrorCollector
	m.connectOptional(ctx, &optional)
	if m.IsConnected() && !m.hasConnections() &&
		slices.ContainsFunc(setups, func(ws *websocket) bool { return len(ws.missing) != 0 && !m.lacksAuthentication(ws) }) &&
		!slices.ContainsFunc(setups, func(ws *websocket) bool { return ws.optionalAttempt != nil }) {
		// Unlike a shutdown, this keeps the setups' retry times, so that a venue dropping every connection it accepts is not
		// dialled for all of them each time
		if _, err := m.teardown(); err != nil {
			log.Errorln(log.WebsocketMgr, err)
		}
	}
	go func() {
		err := optional.Collect()
		switch {
		case err == nil:
		case errors.Is(err, ErrSubscriptionFailure), errors.Is(err, ErrSubscriptionPartial):
			// A connection kept without some of its subscriptions is not tried again
			log.Errorln(log.WebsocketMgr, err)
		case m.verbose:
			log.Debugf(log.WebsocketMgr, "%s websocket: %v, retrying in %s", m.exchangeName, err, optionalConnectionRetryDelay)
		}
	}()
}

// connectOptional releases the optional setups that lost a connection and starts an attempt at each that is down and due
// one, returning the attempts. They run at the same time, and optional collects their failures. Each setup has one
// attempt at a time, and none before its last connections' handlers have returned, as a connector may reset what they
// are using. A websocket still connecting has nothing up, so only its streams are tried, and the first of them whether
// it is due or not, as a required connection would be: trying each every time could have the venue refuse them all
// assumes m.m is held
func (m *Manager) connectOptional(ctx context.Context, optional *common.ErrorCollector) (attempts []*optionalAttempt) {
	connecting := m.IsConnecting()
	if !m.IsEnabled() || (!connecting && !m.IsConnected()) {
		return nil
	}
	for i, ws := range m.snapshotConnectionManager() {
		if !ws.setup.Optional || ws.optionalAttempt != nil || (connecting && ws.setup.SubscriptionsNotRequired) {
			continue
		}
		m.releaseLostOptional(ctx, ws)
		// One whose reader returned after releaseLostOptional looked is still tracked, for the next pass to release
		if m.lacksAuthentication(ws) || ws.readers.Load() != 0 || len(m.snapshotManagedConnections(ws)) != 0 {
			continue
		}
		if time.Now().Before(ws.optionalRetryAt) && (!connecting || len(attempts) != 0) {
			continue
		}
		if attempt := m.startOptional(ctx, i, ws, optional); attempt != nil {
			attempts = append(attempts, attempt)
		}
	}
	return attempts
}

// releaseLostOptional releases an optional setup's connections once the reader of one of them has returned. A setup a
// fault dropped a connection of is reported lost, while one with a connection shut down is not, as a websocket shut down
// is not
// assumes m.m is held
func (m *Manager) releaseLostOptional(ctx context.Context, ws *websocket) {
	lost, fault := lostConnections(m.snapshotManagedConnections(ws), func(conn *connection) bool { return conn.readerReturned.Load() })
	if !lost {
		return
	}
	if fault != nil {
		m.reportOptionalConnectionLost(ctx, ws, fault)
	}
	m.setMissing(ws, slices.Concat(ws.missing, ws.subscriptions.List()))
	if err := m.dropOptionalConnection(ws, fault); err != nil {
		log.Warnf(log.WebsocketMgr, "%s websocket: [URL:%s] optional connection lost: %v", m.exchangeName, ws.setup.URL, err)
	} else {
		log.Warnf(log.WebsocketMgr, "%s websocket: [URL:%s] optional connection lost", m.exchangeName, ws.setup.URL)
	}
}

// startOptional starts an attempt at an optional setup's connections and returns it, or nil when the setup has nothing
// to stream. The attempt runs without m.m, so that a slow server doesn't hold up the other connections, and optional
// collects why it failed
// assumes m.m is held
func (m *Manager) startOptional(ctx context.Context, i int, ws *websocket, optional *common.ErrorCollector) *optionalAttempt {
	ws.optionalRetryAt = time.Now().Add(optionalConnectionRetryDelay)
	subs, dial, subscriptionError, err := m.prepareSetup(ctx, i, ws)
	if err == nil {
		m.setMissing(ws, subs)
	}
	if !dial && err == nil {
		if subscriptionError != nil {
			optional.Go(func() error { return subscriptionError })
		}
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	attempt := &optionalAttempt{cancel: cancel, done: make(chan struct{})}
	ws.optionalAttempt = attempt
	optional.Go(func() error {
		defer cancel()
		if dial {
			var setupError error
			setupError, err = m.connectSetup(ctx, i, ws, subs)
			subscriptionError = common.AppendError(subscriptionError, setupError)
			// A connection can be lost or shut down once it is made, and an attempt that ctx ended has not made them all
			lost, fault := lostConnections(m.snapshotManagedConnections(ws), func(conn *connection) bool { return !conn.IsConnected() })
			if err == nil && (lost || ctx.Err() != nil) {
				err = common.AppendError(ErrNotConnected, fault)
			}
		}
		if err != nil {
			attempt.err = common.AppendError(subscriptionError, fmt.Errorf("cannot connect to optional [conn:%d] [URL:%s]: %w", i+1, ws.setup.URL, err))
		}
		close(attempt.done)
		return m.settleOptional(ctx, ws, attempt, subscriptionError)
	})
	return attempt
}

// settleOptional ends an attempt at an optional setup, keeping the connections it made or, once it has failed, releasing
// them. Neither an attempt already ended nor one that found authenticated endpoints unusable is a failure
func (m *Manager) settleOptional(ctx context.Context, ws *websocket, attempt *optionalAttempt, subscriptionError error) error {
	m.m.Lock()
	defer m.m.Unlock()
	if ws.optionalAttempt != attempt {
		return nil
	}
	ws.optionalAttempt = nil
	if attempt.err != nil {
		return m.dropOptionalConnection(ws, attempt.err)
	}
	if len(m.snapshotManagedConnections(ws)) != 0 {
		m.setMissing(ws, ws.subscriptions.Missing(ws.missing))
		log.Infof(log.WebsocketMgr, "%s websocket: [URL:%s] optional connection established", m.exchangeName, ws.setup.URL)
		// A setup lost, alone or with the websocket, is restored here
		m.reportConnectionsRestored(ctx)
	}
	return subscriptionError
}

// endOptionalAttempts ends the attempts being made at the setups and waits until they dial, log in and subscribe no
// more, leaving the connections they made for the caller to release
// assumes the manager's m is held
func endOptionalAttempts(setups ...*websocket) {
	for _, ws := range setups {
		if ws.optionalAttempt != nil {
			ws.optionalAttempt.cancel()
		}
	}
	for _, ws := range setups {
		if ws.optionalAttempt != nil {
			<-ws.optionalAttempt.done
			ws.optionalAttempt = nil
		}
	}
}

// lostConnections reports whether down finds any of an optional setup's connections lost, and the faults that dropped them
func lostConnections(conns []Connection, down func(*connection) bool) (lost bool, faults error) {
	for _, managed := range conns {
		conn, ok := managed.(*connection)
		if !ok || !down(conn) {
			continue
		}
		lost = true
		select {
		case fault := <-conn.readMessageErrors:
			faults = common.AppendError(faults, fault)
		default:
		}
	}
	return lost, faults
}

func (m *Manager) setMissing(ws *websocket, subs subscription.List) {
	m.connectionManagerMu.Lock()
	defer m.connectionManagerMu.Unlock()
	ws.missing = subs
}

// MissingSubscription reports whether the websocket lacks a channel's subscription for an asset's pair that an optional
// connection was to carry, because the connection is down or was refused it, so that a caller can get its data another way
// while the websocket stays connected without it. It goes by the last attempt at, loss of or flush of the connection, so a
// subscription that a caller has made on it since does not count
func (m *Manager) MissingSubscription(channel string, a asset.Item, p currency.Pair) bool {
	m.connectionManagerMu.RLock()
	defer m.connectionManagerMu.RUnlock()
	return slices.ContainsFunc(m.connectionManager, func(ws *websocket) bool {
		return !m.lacksAuthentication(ws) && slices.ContainsFunc(ws.missing, func(s *subscription.Subscription) bool {
			return s.Channel == channel && s.Asset == a && (len(s.Pairs) == 0 || s.Pairs.Contains(p, true))
		})
	})
}

// lacksAuthentication reports whether a setup can make no connections for now, as it needs authenticated endpoints that
// cannot be used
func (m *Manager) lacksAuthentication(ws *websocket) bool {
	return ws.setup.AuthenticatedOnly && !m.CanUseAuthenticatedEndpoints()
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

// reportConnectionsLost marks every setup that has connections down, other than those an attempt is still making.
// Informs DataHandler consumers of the outage.
// assumes m.m is held
func (m *Manager) reportConnectionsLost(ctx context.Context, reason error) {
	var reports []ConnectionLost
	now := time.Now()
	m.connectionManagerMu.Lock()
	if m.useMultiConnectionManagement {
		for _, ws := range m.connectionManager {
			if ws == nil || ws.setup == nil || len(ws.connections) == 0 || ws.optionalAttempt != nil || !ws.downSince.IsZero() {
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

// reportConnectionsRestored reports every lost setup that has connections again, other than those an attempt is still
// making.
// Informs DataHandler consumers of the restoration.
// assumes m.m is held
func (m *Manager) reportConnectionsRestored(ctx context.Context) {
	now := time.Now()
	var reports []ConnectionRestored
	m.connectionManagerMu.Lock()
	for _, ws := range m.connectionManager {
		if ws == nil || ws.setup == nil || ws.downSince.IsZero() || len(ws.connections) == 0 || ws.optionalAttempt != nil {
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
func (m *Manager) createConnectAndSubscribe(ctx context.Context, ws *websocket, subs subscription.List) (err error) {
	if maxSubs := m.maxSubscriptions(ws); maxSubs > 0 && len(subs) > maxSubs {
		return fmt.Errorf("%w %w: max subs allowed %d, requested %d", common.ErrFatal, errSubscriptionsExceedsLimit, maxSubs, len(subs))
	}

	var conn Connection
	var end context.CancelFunc
	if ws.setup.Optional {
		// An optional connection is given a context of its own, which ends as it is shut down, alone or with the websocket.
		// The caller's, which can be a request's, ends it only while the connection is being made. One ended so is released
		// here, as losing it would have the setup's other connections replaced too
		caller := ctx
		ctx, end = context.WithCancel(context.WithoutCancel(caller))
		stop := context.AfterFunc(caller, end)
		defer func() {
			if stop() {
				return
			}
			if conn != nil {
				// Untracked first, as a subscription still being made on it then no longer counts as the setup's. What it was asked
				// for and what it holds is released, but for what another of the setup's connections has made meanwhile
				m.untrackConnection(conn, ws)
				others := m.snapshotManagedConnections(ws)
				for _, s := range slices.Concat(subs, conn.Subscriptions().List()) {
					made := ws.subscriptions.Get(s)
					if made != nil && !slices.ContainsFunc(others, func(other Connection) bool { return other.Subscriptions().Get(made) != nil }) {
						err = common.AppendError(err, removeFromStore(ws.subscriptions, made))
					}
				}
			}
			if !errors.Is(err, caller.Err()) {
				err = common.AppendError(err, caller.Err())
			}
		}()
	}
	conn, err = m.createConnection(ctx, end, ws)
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

	for _, ws := range m.snapshotConnectionManager() {
		ws.optionalRetryAt = time.Time{} // Connecting again tries every setup at once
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
	endOptionalAttempts(m.snapshotConnectionManager()...)
	m.connectionManagerMu.Lock()
	for _, ws := range m.connectionManager {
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

	// Attempts at optional connections read it without m.m
	m.connectionManagerMu.Lock()
	m.proxyAddr = proxyAddr
	m.connectionManagerMu.Unlock()

	if !m.IsConnected() {
		return nil
	}
	return m.restart(ctx)
}

// GetProxyAddress returns the current websocket proxy
func (m *Manager) GetProxyAddress() string {
	m.connectionManagerMu.RLock()
	defer m.connectionManagerMu.RUnlock()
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
		if len(ws.connections) == 0 || ws.optionalAttempt != nil {
			return nil, fmt.Errorf("%s: %s %w associated with message filter: '%v'", m.exchangeName, ws.setup.URL, ErrNotConnected, messageFilter)
		}
		return ws.connections[0], nil
	}

	return nil, fmt.Errorf("%s: %w associated with message filter: '%v'", m.exchangeName, ErrRequestRouteNotFound, messageFilter)
}
