package exchange

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mock"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
)

var errCopyingExchangeConfig = errors.New("error copying exchange config")

// testConfig is shared by every Setup call, so its result must not be modified
var testConfig = sync.OnceValues(loadTestConfig)

func loadTestConfig() (*config.Config, error) {
	root, err := testutils.RootPathFromCWD()
	if err != nil {
		return nil, err
	}
	cfg := &config.Config{}
	if err := cfg.LoadConfig(filepath.Join(root, "testdata", "configtest.json"), true); err != nil {
		return nil, fmt.Errorf("LoadConfig() error: %w", err)
	}
	return cfg, nil
}

func copyExchangeConfig(src *config.Exchange) (*config.Exchange, error) {
	// Currencies and pairs are cloned because a JSON round trip re-parses them from strings, which can change them
	rest := *src
	rest.BaseCurrencies, rest.CurrencyPairs = nil, nil
	data, err := json.Marshal(&rest)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errCopyingExchangeConfig, err)
	}
	c := new(config.Exchange)
	if err := json.Unmarshal(data, c); err != nil {
		return nil, fmt.Errorf("%w: %w", errCopyingExchangeConfig, err)
	}
	c.BaseCurrencies = slices.Clone(src.BaseCurrencies)
	if src.CurrencyPairs != nil {
		c.CurrencyPairs = new(currency.PairsManager)
		c.CurrencyPairs.Load(src.CurrencyPairs)
	}
	return c, nil
}

// Option gives Setup an input, so an exchange is set up with it once instead of being changed afterwards
type Option func(*options)

type options struct {
	configure []func(*config.Exchange)
	capacity  uint
}

// WithConfig applies configure to the exchange's own copy of its test config, such as to turn on useSandbox
func WithConfig(configure func(*config.Exchange)) Option {
	return func(o *options) { o.configure = append(o.configure, configure) }
}

// WithCapacity gives the websocket's DataHandler room for this many messages
func WithCapacity(messages uint) Option {
	return func(o *options) { o.capacity = messages }
}

// WithCredentials enables authenticated REST and websocket support with creds. Empty credentials leave it off, so a test
// file can pass the ones it declares whether or not they are filled in
func WithCredentials(creds *accounts.Credentials) Option {
	return WithConfig(func(c *config.Exchange) {
		if creds.IsEmpty() {
			return
		}
		c.API.AuthenticatedSupport, c.API.AuthenticatedWebsocketSupport = true, true
		c.API.Credentials = config.APICredentialsConfig{
			Key:        creds.Key,
			Secret:     creds.Secret,
			ClientID:   creds.ClientID,
			Subaccount: creds.SubAccount,
			PEMKey:     creds.PEMKey,
			OTPSecret:  creds.OneTimePassword,
		}
	})
}

// SetupWithConfig is Setup with only WithConfig
func SetupWithConfig(e exchange.IBotExchange, configure func(*config.Exchange)) error {
	return Setup(e, WithConfig(configure))
}

// Setup takes an empty exchange instance and sets it up with its own copy of its testdata/configtest.json config and the
// inputs that opts give
func Setup(e exchange.IBotExchange, opts ...Option) error {
	o := options{capacity: sharedtestvalues.WebsocketChannelOverrideCapacity}
	for _, opt := range opts {
		opt(&o)
	}
	cfg, err := testConfig()
	if err != nil {
		return err
	}
	e.SetDefaults()
	eName := e.GetName()
	shared, err := cfg.GetExchangeConfig(eName)
	if err != nil {
		return fmt.Errorf("GetExchangeConfig(%q) error: %w", eName, err)
	}
	exchConf, err := copyExchangeConfig(shared)
	if err != nil {
		return fmt.Errorf("%s %w", eName, err)
	}
	for _, configure := range o.configure {
		if configure != nil {
			configure(exchConf)
		}
	}

	b := e.GetBase()
	if b.Websocket != nil {
		b.Websocket.DataHandler = stream.NewRelay(o.capacity)
	}
	// Assigned before Setup so SetupDefaults does not register the exchange in the global accounts store, which never
	// releases it
	b.Accounts = accounts.MustNewAccounts(b)

	if err = e.Setup(exchConf); err != nil {
		return fmt.Errorf("Setup() error: %w", err)
	}

	return nil
}

// httpMockFile is a consistent path under each exchange to find the mock server definitions
const httpMockFile = "testdata/http.json"

var errMockHTTPTransport = errors.New("mock HTTP server client has no *http.Transport to copy")

// mockHTTPServers holds the VCR server for each recording, keyed by the recording's absolute path, so that a test
// binary decodes each recording and starts its server once rather than on every MockHTTPInstance call
var (
	mockHTTPServersMu sync.Mutex
	mockHTTPServers   = make(map[string]func() (*mockHTTPServer, error))
)

// mockHTTPServer is a VCR server shared by every exchange mocked from the same recording; its handlers only read the
// recording, so one server can serve them all
type mockHTTPServer struct {
	url    string
	client *http.Client
}

// getMockHTTPServer returns the VCR server for the recording at path, starting it on first use
func getMockHTTPServer(path string) (*mockHTTPServer, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("error resolving mock HTTP recording path %q: %w", path, err)
	}
	mockHTTPServersMu.Lock()
	start, ok := mockHTTPServers[abs]
	if !ok {
		start = sync.OnceValues(func() (*mockHTTPServer, error) {
			server, err := mock.NewVCRServer(abs)
			if err != nil {
				return nil, err
			}
			return &mockHTTPServer{url: server.URL, client: server.Client()}, nil
		})
		mockHTTPServers[abs] = start
	}
	mockHTTPServersMu.Unlock()
	return start()
}

// newClient returns a client for the server with a copy of its client's transport, since a requester refuses a client
// that another requester uses and changes the settings of its client's transport
func (s *mockHTTPServer) newClient() (*http.Client, error) {
	t, ok := s.client.Transport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("%w: %T", errMockHTTPTransport, s.client.Transport)
	}
	return &http.Client{Transport: t.Clone()}, nil
}

// MockHTTPInstance takes an existing Exchange instance and attaches it to the mock http server for its package's
// recording, which every instance mocked from that recording shares
// It disables the exchange's rate limiter, since requests to the local server need no throttling
func MockHTTPInstance(e exchange.IBotExchange, optionalPathPostfix ...string) error {
	s, err := getMockHTTPServer(httpMockFile)
	if err != nil {
		return fmt.Errorf("error getting mock HTTP server: %w", err)
	}
	newClient, err := s.newClient()
	if err != nil {
		return fmt.Errorf("error creating mock HTTP client: %w", err)
	}
	serverPath := s.url

	b := e.GetBase()
	b.SkipAuthCheck = true
	if err := b.DisableRateLimiter(); err != nil && !errors.Is(err, request.ErrRateLimiterAlreadyDisabled) {
		return fmt.Errorf("error disabling rate limiter: %w", err)
	}
	if err := b.SetHTTPClient(newClient); err != nil {
		return fmt.Errorf("error setting HTTP client: %w", err)
	}

	if len(optionalPathPostfix) > 0 {
		newPath, err := url.JoinPath(serverPath, optionalPathPostfix...)
		if err != nil {
			return fmt.Errorf("error joining server URL path: %w", err)
		}
		serverPath = newPath
	}

	for k := range b.API.Endpoints.GetURLMap() {
		if err := b.API.Endpoints.SetRunningURL(k, serverPath); err != nil {
			return fmt.Errorf("error setting running endpoint: %w", err)
		}
	}

	log.Printf(sharedtestvalues.MockTesting, e.GetName())

	return nil
}

var errRecordingRequestRefused = errors.New("request refused while recording")

// refusingTransport refuses every request, so that one sent while recording never reaches the recorder, and keeps each
// request's method and escaped path
type refusingTransport struct {
	mu   sync.Mutex
	sent []string
}

func (r *refusingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.sent = append(r.sent, req.Method+" "+req.URL.EscapedPath())
	r.mu.Unlock()
	if req.Body == nil {
		return nil, errRecordingRequestRefused
	}
	// A RoundTripper closes the request body, even when it refuses the request
	return nil, errors.Join(errRecordingRequestRefused, req.Body.Close())
}

// RequestsWhileRecording runs tests as subtests of t with HTTPRecording set on e, as the mock README's recording lines
// set it, and returns the requests they send through e as "METHOD /path", in the order sent. Each one is refused before
// it leaves, so nothing is sent or recorded. It changes e, so no other test, and no other call of it, may use e until t
// ends; then HTTPRecording is cleared and MockHTTPInstance reinstalls e's mock HTTP client with optionalPathPostfix
func RequestsWhileRecording(t *testing.T, e exchange.IBotExchange, tests map[string]func(*testing.T), optionalPathPostfix ...string) []string {
	t.Helper()
	b := e.GetBase()
	refuse := new(refusingTransport)
	require.NoError(t, b.SetHTTPClient(&http.Client{Transport: refuse}), "SetHTTPClient must not error")
	b.HTTPRecording = true
	t.Cleanup(func() {
		b.HTTPRecording = false
		assert.NoError(t, MockHTTPInstance(e, optionalPathPostfix...), "MockHTTPInstance should reinstall the mock HTTP client")
	})
	// Not parallel, as the requests are read once every test, parallel ones included, has finished
	t.Run("while recording", func(t *testing.T) {
		for _, name := range slices.Sorted(maps.Keys(tests)) {
			t.Run(name, tests[name])
		}
	})
	refuse.mu.Lock()
	defer refuse.mu.Unlock()
	return slices.Clone(refuse.sent)
}

// MockWebsocketInstance creates a new Exchange instance with a mock websocket instance and HTTP server
// It accepts an exchange package type argument and a http.HandlerFunc
// See CurryWsMockUpgrader for a convenient way to curry t and a ws mock function
// It is expected to be run from any WS tests which need a specific response function
// No default subscriptions will be run since they disrupt unit tests
// The websocket is disabled and shut down, and the mock's handlers awaited, when the test ends
func MockWebsocketInstance[T any, PT interface {
	*T
	exchange.IBotExchange
}](tb testing.TB, h http.HandlerFunc, verbose ...bool) *T {
	tb.Helper()

	e := PT(new(T))
	err := SetupWithConfig(e, func(exchConf *config.Exchange) {
		// Some exchanges' test configs leave the websocket disabled, which would stop the mock from connecting
		exchConf.Features.Enabled.Websocket = true
		if len(verbose) > 0 {
			exchConf.Verbose = verbose[0]
		}
	})
	require.NoError(tb, err, "Test exchange Setup must not error")

	var handlers mockHandlers
	s := httptest.NewTestServer(tb, handlers.track(tb, h))
	s.Start()

	b := e.GetBase()
	b.SkipAuthCheck = true
	// Mock sockets exercise authenticated requests on both legacy and managed connections.
	b.API.AuthenticatedWebsocketSupport = true
	err = b.API.Endpoints.SetRunningURL("RestSpotURL", s.URL)
	require.NoError(tb, err, "Endpoints.SetRunningURL must not error for RestSpotURL")

	wsURL := "ws" + strings.TrimPrefix(s.URL, "http")
	err = b.Websocket.SetAllConnectionURLs(wsURL)
	require.NoError(tb, err, "SetAllConnectionURLs must not error")

	// For testing we never want to use the default subscriptions; Tests of GenerateSubscriptions should be exercising it directly
	b.Features.Subscriptions = subscription.List{}
	b.Websocket.SetSubscriptionsNotRequired()

	// The test server's Close neither closes a hijacked connection nor waits for its handler, so without this the mock
	// handler would keep running with this tb after the test ends. Registered before Connect, so a failed connection's
	// monitor stops too
	w := b.Websocket
	tb.Cleanup(func() {
		stopped := handlers.stop()
		if err := w.Disable(); err != nil {
			assert.ErrorIs(tb, err, websocket.ErrAlreadyDisabled, "Websocket Disable should not error")
		}
		if err := w.Shutdown(); err != nil {
			assert.ErrorIs(tb, err, websocket.ErrNotConnected, "Websocket Shutdown should not error")
		}
		select {
		case <-stopped:
		case <-time.After(mockHandlerTimeout):
			assert.Fail(tb, "Mock handlers should return once the websocket is shut down")
		}
	})

	err = b.Websocket.Connect(context.TODO())
	require.NoError(tb, err, "Connect must not error")

	return e
}

// mockHandlerTimeout bounds the wait for a mock server's handlers once its websocket has been shut down
const mockHandlerTimeout = time.Minute

// mockHandlers counts a mock server's running handlers, so that a test can wait for them before it ends
type mockHandlers struct {
	mu      sync.Mutex
	running int
	// idle is nil until stop is called, and is closed once no handler is running
	idle chan struct{}
}

// track returns h wrapped to count as running until it returns; requests arriving after stop are refused
func (m *mockHandlers) track(tb testing.TB, h http.HandlerFunc) http.HandlerFunc {
	tb.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		if m.idle != nil {
			m.mu.Unlock()
			http.Error(w, "mock server has stopped", http.StatusServiceUnavailable)
			return
		}
		m.running++
		m.mu.Unlock()
		defer m.done()
		// The test server reports a panic through tb only after this handler has returned, which can be after the test
		// has ended, so it is reported here instead
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			if p != http.ErrAbortHandler {
				assert.Failf(tb, "Mock handler should not panic", "%v\n%s", p, debug.Stack())
			}
			panic(http.ErrAbortHandler)
		}()
		h(w, r)
	}
}

func (m *mockHandlers) done() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.running--
	if m.running == 0 && m.idle != nil {
		close(m.idle)
	}
}

// stop refuses further requests and returns a channel that is closed once every running handler has returned
func (m *mockHandlers) stop() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.idle == nil {
		m.idle = make(chan struct{})
		if m.running == 0 {
			close(m.idle)
		}
	}
	return m.idle
}

// FixtureError contains an error and the message that caused it
type FixtureError struct {
	Err error
	Msg string
}

// FixtureToDataHandler squirts the contents of a file to a reader function (probably e.wsHandleData) and asserts no errors are returned
func FixtureToDataHandler(tb testing.TB, fixturePath string, reader func(context.Context, []byte) error) {
	tb.Helper()

	for _, e := range FixtureToDataHandlerWithErrors(tb, fixturePath, reader) {
		assert.NoErrorf(tb, e.Err, "Should not error handling message:\n%s", e.Msg)
	}
}

// FixtureToDataHandlerWithErrors squirts the contents of a file to a reader function (probably e.wsHandleData) and returns handler errors
// Any errors setting up the fixture will fail tests
func FixtureToDataHandlerWithErrors(tb testing.TB, fixturePath string, reader func(context.Context, []byte) error) []FixtureError {
	tb.Helper()

	fixture, err := os.Open(fixturePath)
	require.NoErrorf(tb, err, "Opening fixture %q must not error", fixturePath)
	defer func() {
		assert.NoError(tb, fixture.Close(), "Closing the fixture file should not error")
	}()

	errs := []FixtureError{}
	s := bufio.NewScanner(fixture)
	for s.Scan() {
		msg := s.Bytes()
		if err := reader(tb.Context(), msg); err != nil {
			errs = append(errs, FixtureError{
				Err: err,
				Msg: string(msg),
			})
		}
	}
	assert.NoError(tb, s.Err(), "Fixture Scanner should not error")
	return errs
}

// SkipTestIfCannotUseAuthenticatedWebsocket checks the common requirements for
// authenticated websocket tests.
func SkipTestIfCannotUseAuthenticatedWebsocket(tb testing.TB, e exchange.IBotExchange) {
	tb.Helper()

	if !e.GetBase().Websocket.IsEnabled() {
		tb.Skip(websocket.ErrWebsocketNotEnabled.Error())
	}

	sharedtestvalues.SkipTestIfCredentialsUnset(tb, e)

	if !e.GetBase().API.AuthenticatedWebsocketSupport {
		tb.Skip("Authenticated websocket API support not enabled")
	}
}

var (
	setupWsMutex sync.Mutex
	// Weak keys let an exchange be collected once its tests drop it
	setupWsOnce = make(map[weak.Pointer[exchange.Base]]bool)
)

// forgetWebsocketSetup drops a collected exchange's entry, which would otherwise stay for the life of the test binary
func forgetWebsocketSetup(key weak.Pointer[exchange.Base]) {
	setupWsMutex.Lock()
	defer setupWsMutex.Unlock()
	delete(setupWsOnce, key)
}

// SetupWebsocket is a helper function to connect both auth and normal websockets
// It will skip the test if websockets are not enabled
// It's up to the test to skip if it requires creds, though
// It expects to be the first to connect the exchange's websocket: the relay it installs is not synchronised with the
// readers or monitor of an earlier connection
func SetupWebsocket(tb testing.TB, e exchange.IBotExchange) {
	tb.Helper()

	setupWsMutex.Lock()
	defer setupWsMutex.Unlock()

	b := e.GetBase()
	key := weak.Make(b)
	if setupWsOnce[key] {
		return
	}

	w, err := b.GetWebsocket()
	if err != nil || !b.Websocket.IsEnabled() {
		tb.Skip("Websocket not enabled")
	}
	if w.IsConnected() {
		return
	}

	// For testing we never want to use the default subscriptions; Tests of GenerateSubscriptions should be exercising it directly
	b.Features.Subscriptions = subscription.List{}
	w.SetSubscriptionsNotRequired()

	// Enlarged in place, as the orderbook, trade and fill feeds hold the same relay, and before Connect, which starts the
	// readers, so that a frame handled while connecting reaches the relay the test reads
	*w.DataHandler = *stream.NewRelay(100000)
	err = w.Connect(context.TODO())
	require.NoError(tb, err, "Connect must not error")
	setupWsOnce[key] = true
	runtime.AddCleanup(b, forgetWebsocketSetup, key)
}

var (
	updatePairsMutex sync.Mutex
	updatePairsOnce  = make(map[string]*currency.PairsManager)
)

// UpdatePairsOnce ensures pairs are only updated once in parallel tests
// A clone of the cache of the updated pairs is used to populate duplicate requests
// Any pairs enabled after this is called will be lost on the next call
func UpdatePairsOnce(tb testing.TB, e exchange.IBotExchange) {
	tb.Helper()

	updatePairsMutex.Lock()
	defer updatePairsMutex.Unlock()

	b := e.GetBase()
	if c, ok := updatePairsOnce[e.GetName()]; ok {
		b.CurrencyPairs.Load(c)
		return
	}

	err := e.UpdateTradablePairs(tb.Context())
	require.NoError(tb, err, "UpdateTradablePairs must not error")

	cache := new(currency.PairsManager)
	cache.Load(&b.CurrencyPairs)
	updatePairsOnce[e.GetName()] = cache
}
