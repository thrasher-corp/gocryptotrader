package exchange

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/binance"
	"github.com/thrasher-corp/gocryptotrader/exchanges/bybit"
	"github.com/thrasher-corp/gocryptotrader/exchanges/hitbtc"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

const multiConnectionFilter = "multi-connection-test"

// coldSetupEnv marks the process TestSetup's concurrent case starts to run its workers before anything loads the config
const coldSetupEnv = "TESTEXCH_TEST_COLD_SETUP"

type multiConnectionSetupExchange struct {
	sharedtestvalues.CustomEx
}

func (e *multiConnectionSetupExchange) GetBase() *exchange.Base {
	return &e.Base
}

func newMultiConnectionSetupExchange(tb testing.TB, websocketURL string, dialer *gws.Dialer, trafficTimeout time.Duration, modify ...func(*multiConnectionSetupExchange, *websocket.ConnectionSetup)) *multiConnectionSetupExchange {
	tb.Helper()

	e := &multiConnectionSetupExchange{}
	e.Base.Name = "MultiConnectionSetupExchange"
	e.Base.Features.Subscriptions = subscription.List{{Channel: "ticker"}}
	e.Base.Websocket = websocket.NewManager()

	err := e.Base.Websocket.Setup(&websocket.ManagerSetup{
		ExchangeConfig: &config.Exchange{
			Name: "MultiConnectionSetupExchange",
			Features: &config.FeaturesConfig{
				Enabled: config.FeaturesEnabledConfig{Websocket: true},
			},
			WebsocketTrafficTimeout: trafficTimeout,
		},
		Features:                     &protocol.Features{},
		UseMultiConnectionManagement: true,
	})
	require.NoError(tb, err, "Setup must not error for the multi-connection manager")

	setup := &websocket.ConnectionSetup{
		URL: websocketURL,
		Connector: func(ctx context.Context, conn websocket.Connection) error {
			return conn.Dial(ctx, dialer, nil, nil)
		},
		GenerateSubscriptions: func(context.Context) (subscription.List, error) {
			return e.Base.Features.Subscriptions.Clone(), nil
		},
		Subscriber:    func(context.Context, websocket.Connection, subscription.List) error { return nil },
		Handler:       func(context.Context, websocket.Connection, []byte) error { return nil },
		MessageFilter: multiConnectionFilter,
	}
	for _, m := range modify {
		m(e, setup)
	}
	err = e.Base.Websocket.SetupNewConnection(setup)
	require.NoError(tb, err, "SetupNewConnection must not error for the multi-connection manager")

	return e
}

// accountsProbeExchange records the accounts the exchange's own Setup receives
type accountsProbeExchange struct {
	binance.Exchange
	setupErr      error
	setupAccounts *accounts.Accounts
}

func (e *accountsProbeExchange) Setup(exch *config.Exchange) error {
	e.setupAccounts = e.Accounts
	if e.setupErr != nil {
		return e.setupErr
	}
	return e.Exchange.Setup(exch)
}

// failingMarshaler fails marshalling with err, so copy errors can be checked for their cause
type failingMarshaler struct {
	err error
}

func (m failingMarshaler) MarshalJSON() ([]byte, error) {
	return nil, m.err
}

// testBook returns an order book named after the test, so that it is alone in the global store
func testBook(t *testing.T) *orderbook.Book {
	t.Helper()
	return &orderbook.Book{Exchange: t.Name(), Pair: currency.NewBTCUSDT(), Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, Asks: orderbook.Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now()}
}

// TestSetup is not parallel, as two of its cases replace testConfig
func TestSetup(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		b := new(binance.Exchange)
		require.NoError(t, Setup(b), "Setup must not error")
		assert.NotNil(t, b.Websocket, "Websocket should not be nil after Setup")
	})

	t.Run("missing exchange", func(t *testing.T) {
		assert.ErrorIs(t, Setup(new(sharedtestvalues.CustomEx)), config.ErrExchangeNotFound, "Setup should error correctly on a missing exchange")
	})

	t.Run("WithConfig", func(t *testing.T) {
		b := new(binance.Exchange)
		require.NoError(t, Setup(b, WithConfig(func(c *config.Exchange) { c.Verbose = true }), WithConfig(func(c *config.Exchange) { c.UseSandbox = c.Verbose })), "Setup must not error")
		assert.True(t, b.Config.Verbose && b.Config.UseSandbox, "Setup should apply each function in turn to the exchange's config")
	})

	t.Run("WithCapacity", func(t *testing.T) {
		b := new(binance.Exchange)
		require.NoError(t, Setup(b, WithCapacity(7)), "Setup must not error")
		assert.Equal(t, 7, cap(b.Websocket.DataHandler.C), "Setup should give the DataHandler the capacity asked for")
		require.NoError(t, b.Websocket.Orderbook.LoadSnapshot(t.Context(), testBook(t)), "LoadSnapshot must not error")
		assert.Len(t, b.Websocket.DataHandler.C, 1, "Setup should have the orderbook share that DataHandler")
	})

	t.Run("WithCredentials", func(t *testing.T) {
		b := new(binance.Exchange)
		creds := accounts.Credentials{Key: "key", Secret: "secret", ClientID: "client", SubAccount: "sub", PEMKey: "pem", OneTimePassword: "otp"}
		require.NoError(t, Setup(b, WithCredentials(&creds)), "Setup must not error")
		assert.Equal(t, creds, *b.GetDefaultCredentials(), "Setup should set every credential given")
		assert.True(t, b.API.AuthenticatedSupport, "Setup should enable authenticated REST support")
		assert.True(t, b.API.AuthenticatedWebsocketSupport, "Setup should enable authenticated websocket support")
		assert.True(t, b.Websocket.CanUseAuthenticatedEndpoints(), "Setup should let the websocket use authenticated endpoints")
	})

	t.Run("empty credentials", func(t *testing.T) {
		b := new(binance.Exchange)
		require.NoError(t, Setup(b, WithCredentials(new(accounts.Credentials))), "Setup must not error")
		assert.False(t, b.API.AuthenticatedSupport || b.API.AuthenticatedWebsocketSupport, "Setup should leave authenticated support off without credentials")
	})

	t.Run("accounts assigned before exchange setup", func(t *testing.T) {
		e := new(accountsProbeExchange)
		require.NoError(t, Setup(e), "Setup must not error")
		require.NotNil(t, e.setupAccounts, "Accounts must be assigned before the exchange's Setup runs")
		assert.Same(t, e.setupAccounts, e.Accounts, "Setup should keep the accounts assigned before the exchange's Setup")
	})

	t.Run("exchange setup error", func(t *testing.T) {
		errSetup := errors.New("setup failure")
		e := &accountsProbeExchange{setupErr: errSetup}
		assert.ErrorIs(t, Setup(e), errSetup, "Setup should return the exchange's Setup error")
		assert.NotNil(t, e.setupAccounts, "Accounts should be assigned before a failing exchange Setup runs")
	})

	t.Run("does not retain exchange", func(t *testing.T) {
		exch := func() weak.Pointer[binance.Exchange] {
			e := new(binance.Exchange)
			require.NoError(t, Setup(e), "Setup must not error")
			return weak.Make(e)
		}()
		assert.Eventually(t, func() bool {
			runtime.GC()
			return exch.Value() == nil
		}, 10*time.Second, 10*time.Millisecond, "Setup should not keep the exchange reachable once the caller drops it")
	})

	t.Run("own config per exchange", func(t *testing.T) {
		a, b := new(binance.Exchange), new(binance.Exchange)
		require.NoError(t, Setup(a), "Setup must not error")
		require.NoError(t, Setup(b), "Setup must not error for a second exchange")
		require.NotSame(t, a.Config, b.Config, "Setup must give each exchange its own config")
		a.Config.HTTPTimeout = time.Nanosecond
		assert.NotEqual(t, time.Nanosecond, b.Config.HTTPTimeout, "Changing one exchange's config should not affect another's")
	})

	t.Run("concurrent", func(t *testing.T) {
		if os.Getenv(coldSetupEnv) == "" {
			// Earlier cases have loaded the config, so the workers run in a fresh process, where they contend for the
			// first load
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSetup$/^concurrent$", "-test.timeout=90s") //nolint:gosec // re-runs this test binary with nothing loaded
			cmd.Env = append(os.Environ(), coldSetupEnv+"=1")
			out, err := cmd.CombinedOutput()
			require.NoErrorf(t, err, "Concurrent Setup must not error in a fresh process:\n%s", out)
			return
		}
		const workers = 8
		ready, start := make(chan struct{}, workers), make(chan struct{})
		var ec common.ErrorCollector
		for range workers {
			ec.Go(func() error {
				ready <- struct{}{}
				<-start
				return Setup(new(binance.Exchange))
			})
		}
		done := make(chan error, 1)
		go func() {
			for range workers {
				<-ready
			}
			close(start)
			done <- ec.Collect()
		}()
		select {
		case err := <-done:
			assert.NoError(t, err, "Concurrent Setup should not error")
		case <-time.After(time.Minute):
			assert.Fail(t, "Concurrent Setup should finish within a minute")
		}
	})

	t.Run("config load error", func(t *testing.T) {
		errLoad := errors.New("load failure")
		load := testConfig
		t.Cleanup(func() { testConfig = load })
		testConfig = func() (*config.Config, error) { return nil, errLoad }
		e := new(binance.Exchange)
		assert.ErrorIs(t, Setup(e), errLoad, "Setup should return the config load error")
		assert.Equal(t, new(binance.Exchange), e, "Setup should leave the exchange untouched when the config cannot be loaded")
	})

	t.Run("config copy error", func(t *testing.T) {
		load := testConfig
		t.Cleanup(func() { testConfig = load })
		errMarshal := errors.New("marshal failure")
		bad := &config.Config{Exchanges: []config.Exchange{{
			Name:     "Binance",
			Features: &config.FeaturesConfig{Subscriptions: subscription.List{{Channel: "x", Params: map[string]any{"bad": failingMarshaler{err: errMarshal}}}}},
		}}}
		testConfig = func() (*config.Config, error) { return bad, nil }
		err := Setup(new(binance.Exchange))
		assert.ErrorIs(t, err, errCopyingExchangeConfig, "Setup should return the config copy error")
		assert.ErrorIs(t, err, errMarshal, "Setup should keep the cause of the config copy error")
		assert.ErrorContains(t, err, "Binance error copying exchange config", "Setup should name the exchange in the config copy error")
	})
}

func TestTestConfig(t *testing.T) {
	a, err := testConfig()
	require.NoError(t, err, "testConfig must not error")
	b, err := testConfig()
	require.NoError(t, err, "testConfig must not error when called again")
	assert.Same(t, a, b, "testConfig should load the config once")
}

func TestLoadTestConfig(t *testing.T) {
	cfg, err := loadTestConfig()
	require.NoError(t, err, "loadTestConfig must not error from within the repository")
	_, err = cfg.GetExchangeConfig("Binance")
	assert.NoError(t, err, "loadTestConfig should load the exchange configs")

	t.Run("outside the repository", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := testutils.RootPath(dir); err == nil {
			t.Skipf("Temporary directory %s is inside a GoCryptoTrader checkout", dir)
		}
		t.Chdir(dir)
		_, err := loadTestConfig()
		assert.ErrorIs(t, err, testutils.ErrRootNotFound, "loadTestConfig should error outside the repository")
	})

	t.Run("invalid config", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "LICENSE"), nil, 0o600), "Writing LICENSE must not error")
		require.NoError(t, os.Mkdir(filepath.Join(root, "testdata"), 0o700), "Creating testdata must not error")
		require.NoError(t, os.WriteFile(filepath.Join(root, "testdata", "configtest.json"), []byte("{"), 0o600), "Writing configtest.json must not error")
		t.Chdir(root)
		_, err := loadTestConfig()
		assert.ErrorIs(t, err, config.ErrFailureOpeningConfig, "loadTestConfig should error on an invalid config")
	})
}

func TestCopyExchangeConfig(t *testing.T) {
	cfg, err := testConfig()
	require.NoError(t, err, "testConfig must not error")

	t.Run("independent copy", func(t *testing.T) {
		shared, err := cfg.GetExchangeConfig("Binance")
		require.NoError(t, err, "GetExchangeConfig must not error")
		sharedSpot := shared.CurrencyPairs.Pairs[asset.Spot]
		require.NotEmpty(t, shared.BaseCurrencies, "Binance's config must have base currencies")
		require.NotEmpty(t, sharedSpot.Enabled, "Binance's spot config must have enabled pairs")
		require.NotNil(t, sharedSpot.ConfigFormat, "Binance's spot config must have a config format")
		require.NotEmpty(t, shared.API.Endpoints, "Binance's config must have endpoints")
		require.NotEmpty(t, shared.Features.Subscriptions, "Binance's config must have subscriptions")
		baseCurrency, enabledPair, delimiter := shared.BaseCurrencies[0], sharedSpot.Enabled[0], sharedSpot.ConfigFormat.Delimiter
		endpoints, channel := maps.Clone(shared.API.Endpoints), shared.Features.Subscriptions[0].Channel

		a, err := copyExchangeConfig(shared)
		require.NoError(t, err, "copyExchangeConfig must not error")
		require.NotSame(t, shared, a, "copyExchangeConfig must return a new config")
		aSpot := a.CurrencyPairs.Pairs[asset.Spot]
		a.Name = "changed"
		a.BaseCurrencies[0] = currency.XRP
		aSpot.Enabled[0] = currency.NewPair(currency.XRP, currency.USD)
		aSpot.ConfigFormat.Delimiter = "?"
		a.API.Endpoints["changed"] = "changed"
		a.Features.Subscriptions[0].Channel = "changed"

		assert.Equal(t, "Binance", shared.Name, "Changing a copy's name should not affect the shared config")
		assert.Equal(t, baseCurrency, shared.BaseCurrencies[0], "Changing a copy's base currencies should not affect the shared config")
		assert.Equal(t, enabledPair, sharedSpot.Enabled[0], "Changing a copy's pairs should not affect the shared config")
		assert.Equal(t, delimiter, sharedSpot.ConfigFormat.Delimiter, "Changing a copy's pair format should not affect the shared config")
		assert.Equal(t, endpoints, shared.API.Endpoints, "Changing a copy's endpoints should not affect the shared config")
		assert.Equal(t, channel, shared.Features.Subscriptions[0].Channel, "Changing a copy's subscriptions should not affect the shared config")

		b, err := copyExchangeConfig(shared)
		require.NoError(t, err, "copyExchangeConfig must not error after a copy is changed")
		assert.Equal(t, baseCurrency, b.BaseCurrencies[0], "Changing a copy's base currencies should not affect a later copy")
		assert.Equal(t, enabledPair, b.CurrencyPairs.Pairs[asset.Spot].Enabled[0], "Changing a copy's pairs should not affect a later copy")
	})

	t.Run("no currency pairs", func(t *testing.T) {
		c, err := copyExchangeConfig(&config.Exchange{Name: "NoPairs"})
		require.NoError(t, err, "copyExchangeConfig must not error without currency pairs")
		assert.Equal(t, &config.Exchange{Name: "NoPairs"}, c, "copyExchangeConfig should copy a config without currency pairs")
	})

	t.Run("matches a fresh load", func(t *testing.T) {
		fresh, err := loadTestConfig()
		require.NoError(t, err, "loadTestConfig must not error")
		require.NotEmpty(t, fresh.Exchanges, "configtest.json must contain exchanges")
		for i := range fresh.Exchanges {
			want := fresh.Exchanges[i]
			t.Run(want.Name, func(t *testing.T) {
				t.Parallel()
				src, err := cfg.GetExchangeConfig(want.Name)
				require.NoErrorf(t, err, "GetExchangeConfig must not error for %s", want.Name)
				got, err := copyExchangeConfig(src)
				require.NoErrorf(t, err, "copyExchangeConfig must not error for %s", want.Name)
				require.NotNilf(t, want.CurrencyPairs, "%s's config must have currency pairs", want.Name)
				require.NotNilf(t, got.CurrencyPairs, "copyExchangeConfig must copy the currency pairs for %s", want.Name)
				assert.Equalf(t, want.CurrencyPairs.Pairs, got.CurrencyPairs.Pairs, "copyExchangeConfig should copy the pair stores for %s", want.Name)
				assert.Equalf(t, want.CurrencyPairs.RequestFormat, got.CurrencyPairs.RequestFormat, "copyExchangeConfig should copy the request format for %s", want.Name)
				assert.Equalf(t, want.CurrencyPairs.ConfigFormat, got.CurrencyPairs.ConfigFormat, "copyExchangeConfig should copy the config format for %s", want.Name)
				assert.Equalf(t, want.CurrencyPairs.UseGlobalFormat, got.CurrencyPairs.UseGlobalFormat, "copyExchangeConfig should copy UseGlobalFormat for %s", want.Name)
				assert.Equalf(t, want.CurrencyPairs.BypassConfigFormatUpgrades, got.CurrencyPairs.BypassConfigFormatUpgrades, "copyExchangeConfig should copy BypassConfigFormatUpgrades for %s", want.Name)
				assert.Equalf(t, want.CurrencyPairs.LastUpdated, got.CurrencyPairs.LastUpdated, "copyExchangeConfig should copy LastUpdated for %s", want.Name)
				rest := *got
				want.CurrencyPairs, rest.CurrencyPairs = nil, nil
				assert.Equalf(t, want, rest, "copyExchangeConfig should copy the rest of the config for %s", want.Name)
			})
		}
	})

	t.Run("copy errors", func(t *testing.T) {
		errMarshal := errors.New("marshal failure")
		for _, tc := range []struct {
			name     string
			features *config.FeaturesConfig
			cause    error
		}{
			{"marshal failure", &config.FeaturesConfig{Subscriptions: subscription.List{{Channel: "x", Params: map[string]any{"bad": failingMarshaler{err: errMarshal}}}}}, errMarshal},
			{"unmarshal failure", &config.FeaturesConfig{Subscriptions: subscription.List{{Channel: "x", Pairs: currency.Pairs{currency.NewPair(currency.NewCode("A"), currency.EMPTYCODE)}}}}, currency.ErrCreatingPair},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				c, err := copyExchangeConfig(&config.Exchange{Name: "Bad", Features: tc.features})
				assert.ErrorIs(t, err, errCopyingExchangeConfig, "copyExchangeConfig should error when the config cannot be copied")
				assert.ErrorIs(t, err, tc.cause, "copyExchangeConfig should wrap the cause of the copy error")
				assert.Nil(t, c, "copyExchangeConfig should return no config when the config cannot be copied")
			})
		}
	})
}

func BenchmarkSetup(b *testing.B) {
	b.ReportAllocs()
	// Loaded first, so that the one-off load is not shared out over however many calls the run makes
	_, err := testConfig()
	require.NoError(b, err, "testConfig must not error")
	for b.Loop() {
		require.NoError(b, Setup(new(binance.Exchange)), "Setup must not error")
	}
}

func TestSetupWithConfig(t *testing.T) {
	b := new(binance.Exchange)
	require.NoError(t, SetupWithConfig(b, func(c *config.Exchange) { c.Verbose = true }), "SetupWithConfig must not error")
	assert.True(t, b.IsVerbose(), "SetupWithConfig should set the exchange up from the changed config")

	b = new(binance.Exchange)
	require.NoError(t, SetupWithConfig(b, nil), "SetupWithConfig must not error without a configure function")
	assert.False(t, b.IsVerbose(), "SetupWithConfig should leave the test config unchanged without a configure function")
}

// TestMockHTTPInstance exercises MockHTTPInstance
// It runs serially, as several cases change the working directory
func TestMockHTTPInstance(t *testing.T) {
	// The test config is loaded once per binary, so it is loaded here before any case leaves the package directory
	_, err := testConfig()
	require.NoError(t, err, "testConfig must not error")
	s, err := getMockHTTPServer(httpMockFile)
	require.NoError(t, err, "getMockHTTPServer must not error")

	t.Run("with and without an optional path", func(t *testing.T) {
		b := new(binance.Exchange)
		require.NoError(t, Setup(b), "Test exchange Setup must not error")
		require.NoError(t, MockHTTPInstance(b), "MockHTTPInstance with no optional path must not error")
		assert.ErrorIs(t, b.DisableRateLimiter(), request.ErrRateLimiterAlreadyDisabled, "MockHTTPInstance should disable the rate limiter")
		require.NoError(t, MockHTTPInstance(b, "api"), "MockHTTPInstance with optional path must not error")
	})

	t.Run("exchanges share the recording's server with clients of their own", func(t *testing.T) {
		// The requester refuses a client that another requester uses, so the second exchange's mock also shows its client
		// is its own
		for range 2 {
			e := new(binance.Exchange)
			require.NoError(t, Setup(e), "Test exchange Setup must not error")
			require.NoError(t, MockHTTPInstance(e), "MockHTTPInstance must not error")
			u, err := e.API.Endpoints.GetURL(exchange.RestSpot)
			require.NoError(t, err, "GetURL must not error")
			assert.True(t, strings.HasPrefix(u, s.url), "MockHTTPInstance should point each exchange at the recording's one server")
		}
	})

	t.Run("exchange without a requester", func(t *testing.T) {
		assert.ErrorIs(t, MockHTTPInstance(new(binance.Exchange)), request.ErrRequestSystemIsNil, "MockHTTPInstance should error without a requester")
	})

	t.Run("invalid recording", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "testdata"), 0o700), "Mkdir must not error")
		require.NoError(t, os.WriteFile(filepath.Join(dir, httpMockFile), []byte("{"), 0o600), "WriteFile must not error")
		t.Chdir(dir)
		assert.ErrorContains(t, MockHTTPInstance(new(binance.Exchange)), "not valid JSON", "MockHTTPInstance should return the recording's error")
	})

	t.Run("missing recording", func(t *testing.T) {
		t.Chdir(t.TempDir())
		e := new(binance.Exchange)
		require.NoError(t, Setup(e), "Test exchange Setup must not error")
		require.NoError(t, MockHTTPInstance(e), "MockHTTPInstance must not error for a missing recording")
		assert.FileExists(t, httpMockFile, "MockHTTPInstance should create an empty recording")
	})

	// useServer makes server the one for the recording in a working directory of the case's own
	useServer := func(t *testing.T, server *mockHTTPServer) {
		t.Helper()
		t.Chdir(t.TempDir())
		abs, err := filepath.Abs(httpMockFile)
		require.NoError(t, err, "Abs must not error")
		mockHTTPServersMu.Lock()
		defer mockHTTPServersMu.Unlock()
		mockHTTPServers[abs] = func() (*mockHTTPServer, error) { return server, nil }
	}

	t.Run("server client without a transport to copy", func(t *testing.T) {
		useServer(t, &mockHTTPServer{client: &http.Client{Transport: http.NewFileTransport(http.Dir(t.TempDir()))}})
		assert.ErrorIs(t, MockHTTPInstance(new(binance.Exchange)), errMockHTTPTransport, "MockHTTPInstance should return the client's error")
	})

	badURL := &mockHTTPServer{url: "http://%zz", client: s.client}
	for _, tc := range []struct {
		name    string
		postfix []string
	}{
		{name: "server URL that cannot take a path", postfix: []string{"api"}},
		{name: "server URL an endpoint refuses"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useServer(t, badURL)
			e := new(binance.Exchange)
			require.NoError(t, Setup(e), "Test exchange Setup must not error")
			var urlErr *url.Error
			assert.ErrorAs(t, MockHTTPInstance(e, tc.postfix...), &urlErr, "MockHTTPInstance should return the server URL's error")
		})
	}
}

func TestGetMockHTTPServer(t *testing.T) {
	t.Parallel()
	s, err := getMockHTTPServer(httpMockFile)
	require.NoError(t, err, "getMockHTTPServer must not error")
	require.NotNil(t, s, "getMockHTTPServer must return a server")

	t.Run("same recording by its absolute path", func(t *testing.T) {
		t.Parallel()
		abs, err := filepath.Abs(httpMockFile)
		require.NoError(t, err, "Abs must not error")
		again, err := getMockHTTPServer(abs)
		require.NoError(t, err, "getMockHTTPServer must not error for the recording's absolute path")
		assert.Same(t, s, again, "getMockHTTPServer should return the server it started for the same recording")
	})

	t.Run("another recording, read once", func(t *testing.T) {
		t.Parallel()
		recording := filepath.Join(t.TempDir(), "http.json")
		require.NoError(t, os.WriteFile(recording, []byte(`{"routes":{}}`), 0o600), "WriteFile must not error")
		other, err := getMockHTTPServer(recording)
		require.NoError(t, err, "getMockHTTPServer must not error for another recording")
		assert.NotEqual(t, s.url, other.url, "getMockHTTPServer should start a server for each recording")

		require.NoError(t, os.WriteFile(recording, []byte("{"), 0o600), "WriteFile must not error")
		again, err := getMockHTTPServer(recording)
		require.NoError(t, err, "getMockHTTPServer must not read a recording again once its server has started")
		assert.Same(t, other, again, "getMockHTTPServer should return the server it started for the recording")
	})

	t.Run("invalid recording", func(t *testing.T) {
		t.Parallel()
		invalid := filepath.Join(t.TempDir(), "invalid.json")
		require.NoError(t, os.WriteFile(invalid, []byte("{"), 0o600), "WriteFile must not error")
		_, err := getMockHTTPServer(invalid)
		assert.ErrorContains(t, err, "not valid JSON", "getMockHTTPServer should return the recording's error")
	})
}

func TestMockHTTPServerNewClient(t *testing.T) {
	t.Parallel()
	s, err := getMockHTTPServer(httpMockFile)
	require.NoError(t, err, "getMockHTTPServer must not error")

	t.Run("client and transport of its own", func(t *testing.T) {
		t.Parallel()
		c, err := s.newClient()
		require.NoError(t, err, "newClient must not error")
		other, err := s.newClient()
		require.NoError(t, err, "newClient must not error")
		assert.NotSame(t, c, other, "newClient should return a new client each time")
		assert.NotSame(t, c.Transport, other.Transport, "newClient should give each client a transport of its own")
		assert.NotSame(t, s.client.Transport, c.Transport, "newClient should not hand out the server client's own transport")
	})

	t.Run("reaches the server", func(t *testing.T) {
		t.Parallel()
		c, err := s.newClient()
		require.NoError(t, err, "newClient must not error")
		t.Cleanup(c.CloseIdleConnections)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.url, http.NoBody)
		require.NoError(t, err, "NewRequestWithContext must not error")
		resp, err := c.Do(req)
		require.NoError(t, err, "Do must reach the server through the copied transport")
		assert.NoError(t, resp.Body.Close(), "Close should not error")
		// The recording here has no routes, so the server answers every path with not found
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, "the server should answer from the recording")
	})

	t.Run("server client without a *http.Transport", func(t *testing.T) {
		t.Parallel()
		noTransport := &mockHTTPServer{client: &http.Client{Transport: http.NewFileTransport(http.Dir(t.TempDir()))}}
		_, err := noTransport.newClient()
		assert.ErrorIs(t, err, errMockHTTPTransport, "newClient should error when the server's client has no *http.Transport")
	})
}

type closeCounter struct {
	io.Reader
	closes int
	err    error
}

func (c *closeCounter) Close() error {
	c.closes++
	return c.err
}

func TestRefusingTransportRoundTrip(t *testing.T) {
	t.Parallel()
	errClose := errors.New("close failed")
	for _, tc := range []struct {
		name    string
		method  string
		url     string
		body    io.Reader
		want    string
		wantErr error
	}{
		{name: "no body", method: http.MethodGet, url: "http://127.0.0.1/api/time", want: "GET /api/time"},
		{name: "body closed", method: http.MethodPost, url: "http://127.0.0.1/api/order", body: &closeCounter{Reader: strings.NewReader("a=1")}, want: "POST /api/order"},
		{name: "body that fails to close", method: http.MethodDelete, url: "http://127.0.0.1/api/order", body: &closeCounter{Reader: strings.NewReader("a=1"), err: errClose}, want: "DELETE /api/order", wantErr: errClose},
		{name: "typed nil body", method: http.MethodPut, url: "http://127.0.0.1/api/file", body: (*os.File)(nil), want: "PUT /api/file", wantErr: os.ErrInvalid},
		{name: "query left out and escaping kept", method: http.MethodHead, url: "http://127.0.0.1/api/a%2Fb?c=d", want: "HEAD /api/a%2Fb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := new(refusingTransport)
			req, err := http.NewRequestWithContext(t.Context(), tc.method, tc.url, tc.body)
			require.NoError(t, err, "NewRequestWithContext must not error")
			resp, err := r.RoundTrip(req) //nolint:bodyclose // A refused request has no response, as the assertion below checks
			assert.ErrorIs(t, err, errRecordingRequestRefused, "RoundTrip should refuse the request")
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr, "RoundTrip should return the body's close error too")
			}
			assert.Nil(t, resp, "RoundTrip should return no response")
			assert.Equal(t, []string{tc.want}, r.sent, "RoundTrip should keep the request's method and escaped path")
			if c, ok := tc.body.(*closeCounter); ok {
				assert.Equal(t, 1, c.closes, "RoundTrip should close the request body once")
			}
		})
	}
}

func TestRequestsWhileRecording(t *testing.T) {
	t.Parallel()
	newMockExchange := func(t *testing.T) (*binance.Exchange, string, func(context.Context, string, string) error) {
		t.Helper()
		e := new(binance.Exchange)
		require.NoError(t, Setup(e), "Setup must not error")
		require.NoError(t, MockHTTPInstance(e, "api", "v3"), "MockHTTPInstance must not error")
		mockURL, err := e.API.Endpoints.GetURL(exchange.RestSpot)
		require.NoError(t, err, "GetURL must not error")
		return e, mockURL, func(ctx context.Context, method, path string) error {
			return e.Requester.SendPayload(ctx, request.Unset, func() (*request.Item, error) {
				// The connection is closed after the answer, so the case leaves none open to the shared mock server
				return &request.Item{Method: method, Path: mockURL + path, Headers: map[string]string{"Connection": "close"}, HTTPRecording: e.HTTPRecording}, nil
			}, request.UnauthenticatedRequest)
		}
	}
	assertRestored := func(t *testing.T, e *binance.Exchange, mockURL string, send func(context.Context, string, string) error) {
		t.Helper()
		assert.False(t, e.HTTPRecording, "HTTPRecording should be cleared once the caller ends")
		restoredURL, err := e.API.Endpoints.GetURL(exchange.RestSpot)
		require.NoError(t, err, "GetURL must not error")
		assert.Equal(t, mockURL, restoredURL, "the running URL should keep its whole path postfix")
		// The recording here has no routes, so the mock server answers every path with not found and this message
		err = send(t.Context(), http.MethodGet, "/time")
		assert.ErrorIs(t, err, request.ErrBadStatus, "a request should reach the mock server again")
		assert.ErrorContains(t, err, "There is no mock data available in file", "the answer should come from the mock server")
	}

	t.Run("tests sending requests", func(t *testing.T) {
		t.Parallel()
		e, mockURL, send := newMockExchange(t)
		var ran atomic.Int32
		var sent []string
		// Not parallel, as the checks below need the caller and its cleanup to have finished
		t.Run("caller", func(t *testing.T) {
			sent = RequestsWhileRecording(t, e, map[string]func(*testing.T){
				"no request": func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
					t.Parallel()
					ran.Add(1)
				},
				"parallel requests": func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
					t.Parallel()
					ran.Add(1)
					assert.True(t, e.HTTPRecording, "HTTPRecording should be set while a parallel test runs")
					for _, method := range []string{http.MethodPost, http.MethodPost, http.MethodDelete} {
						assert.ErrorIs(t, send(t.Context(), method, "/order"), errRecordingRequestRefused, "each request should be refused")
					}
				},
				"serial request": func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
					ran.Add(1)
					assert.True(t, e.HTTPRecording, "HTTPRecording should be set while a serial test runs")
					assert.ErrorIs(t, send(t.Context(), http.MethodGet, "/time"), errRecordingRequestRefused, "the request should be refused")
				},
			}, "api", "v3")
			assert.True(t, e.HTTPRecording, "HTTPRecording should stay set until the caller ends")
			assert.ErrorIs(t, send(t.Context(), http.MethodGet, "/time"), errRecordingRequestRefused, "requests should be refused until the caller ends")
		})
		assert.Equal(t, int32(3), ran.Load(), "RequestsWhileRecording should run each test once")
		// The serial test runs while the parallel ones wait for the loop running them to end
		assert.Equal(t, []string{"GET /api/v3/time", "POST /api/v3/order", "POST /api/v3/order", "DELETE /api/v3/order"}, sent, "RequestsWhileRecording should return every request sent, in order")
		assertRestored(t, e, mockURL, send)
	})

	t.Run("no tests", func(t *testing.T) {
		t.Parallel()
		e, mockURL, send := newMockExchange(t)
		// Not parallel, as the checks below need the caller and its cleanup to have finished
		t.Run("caller", func(t *testing.T) {
			assert.Empty(t, RequestsWhileRecording(t, e, nil, "api", "v3"), "RequestsWhileRecording should return no request")
			assert.True(t, e.HTTPRecording, "HTTPRecording should stay set until the caller ends")
			assert.ErrorIs(t, send(t.Context(), http.MethodGet, "/time"), errRecordingRequestRefused, "requests should be refused until the caller ends")
		})
		assertRestored(t, e, mockURL, send)
	})
}

// TestMockWebsocketInstance exercises MockWebsocketInstance
func TestMockWebsocketInstance(t *testing.T) {
	newInstance := func(tb testing.TB) *binance.Exchange {
		tb.Helper()
		return MockWebsocketInstance[binance.Exchange](tb, mockws.CurryWsMockUpgrader(tb, func(_ testing.TB, _ []byte, _ *gws.Conn) error { return nil }))
	}

	t.Run("success", func(t *testing.T) {
		require.NotNil(t, newInstance(t), "MockWebsocketInstance must not be nil")
	})

	t.Run("verbose", func(t *testing.T) {
		b := MockWebsocketInstance[binance.Exchange](t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, _ []byte, _ *gws.Conn) error { return nil }), true)
		require.NotNil(t, b, "MockWebsocketInstance must not be nil when verbose is overridden")
		assert.True(t, b.IsVerbose(), "MockWebsocketInstance should honour the verbose override")
	})

	t.Run("websocket disabled in the test config", func(t *testing.T) {
		cfg, err := testConfig()
		require.NoError(t, err, "testConfig must not error")
		exchCfg, err := cfg.GetExchangeConfig("HitBTC")
		require.NoError(t, err, "GetExchangeConfig must not error for HitBTC")
		require.False(t, exchCfg.Features.Enabled.Websocket, "HitBTC's test config must leave its websocket disabled for this case")
		b := MockWebsocketInstance[hitbtc.Exchange](t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, _ []byte, _ *gws.Conn) error { return nil }))
		require.NotNil(t, b, "MockWebsocketInstance must not be nil for an exchange whose test config disables its websocket")
		assert.True(t, b.Websocket.IsConnected(), "Websocket should be connected for an exchange whose test config disables it")
	})

	t.Run("multi-connection management", func(t *testing.T) {
		b := MockWebsocketInstance[bybit.Exchange](t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, _ []byte, _ *gws.Conn) error { return nil }))
		require.NotNil(t, b, "MockWebsocketInstance must not be nil for multi-connection websocket exchanges")
		t.Cleanup(func() {
			if b.GetBase().Websocket.IsConnected() {
				assert.NoError(t, b.GetBase().Websocket.Shutdown(), "Websocket shutdown should not error for multi-connection websocket exchanges")
			}
		})
		assert.True(t, b.GetBase().Websocket.IsConnected(), "Websocket manager should be connected for multi-connection websocket exchanges")
	})

	t.Run("shut down once its test ends", func(t *testing.T) {
		var e *binance.Exchange
		t.Run("instance", func(t *testing.T) {
			e = newInstance(t)
			require.True(t, e.Websocket.IsConnected(), "Websocket must be connected during its test")
		})
		assert.False(t, e.Websocket.IsEnabled(), "Websocket should be disabled once its test ends")
		assert.False(t, e.Websocket.IsConnected(), "Websocket should be shut down once its test ends")
	})

	t.Run("shut down with no handler running", func(t *testing.T) {
		// Its handler returns once it has upgraded the connection, so this case checks the cleanup's own shutdown rather
		// than one the connection monitor makes while the cleanup waits for a running handler
		upgrader := gws.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		upgraded := make(chan *gws.Conn, 1)
		var e *binance.Exchange
		var serverConn *gws.Conn
		t.Run("instance", func(t *testing.T) {
			e = MockWebsocketInstance[binance.Exchange](t, func(w http.ResponseWriter, r *http.Request) {
				c, err := upgrader.Upgrade(w, r, nil)
				if assert.NoError(t, err, "Upgrade should not error") {
					upgraded <- c
				}
			})
			require.True(t, e.Websocket.IsConnected(), "Websocket must be connected during its test")
			select {
			case serverConn = <-upgraded:
			case <-time.After(10 * time.Second):
				require.FailNow(t, "Mock handler must upgrade the connection")
			}
		})
		require.NotNil(t, serverConn, "Mock handler must have upgraded the connection")
		assert.False(t, e.Websocket.IsConnected(), "Websocket should be shut down once its test ends")
		assert.NoError(t, serverConn.Close(), "Closing the mock's connection should not error")
	})

	t.Run("already shut down", func(t *testing.T) {
		require.NoError(t, newInstance(t).Shutdown(), "Shutdown must not error")
	})

	t.Run("websocket shut down but still enabled", func(t *testing.T) {
		var e *binance.Exchange
		t.Run("instance", func(t *testing.T) {
			e = newInstance(t)
			require.NoError(t, e.Websocket.Shutdown(), "Websocket Shutdown must not error")
		})
		assert.False(t, e.Websocket.IsEnabled(), "Websocket should be disabled once its test ends, so its monitor stops reconnecting")
	})

	t.Run("waits for a running mock handler", func(t *testing.T) {
		entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
		releaseHandler := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseHandler)
		handlerReturned := sync.OnceFunc(func() { close(returned) })
		var waited bool
		t.Run("instance", func(t *testing.T) {
			held := mockws.CurryWsMockUpgrader(t, func(_ testing.TB, _ []byte, _ *gws.Conn) error {
				close(entered)
				<-release
				return nil
			})
			// Registered before the instance's own cleanup, so it runs after it
			t.Cleanup(func() {
				select {
				case <-returned:
					waited = true
				default:
				}
			})
			e := MockWebsocketInstance[binance.Exchange](t, func(w http.ResponseWriter, r *http.Request) {
				defer handlerReturned()
				held(w, r)
			})
			err := e.Websocket.Conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("{}"))
			require.NoError(t, err, "SendRawMessage must not error")
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				require.FailNow(t, "Mock handler must receive the frame")
			}
			// Still held when the test ends, so its cleanup has to wait for the release
			time.AfterFunc(100*time.Millisecond, releaseHandler)
		})
		assert.True(t, waited, "MockWebsocketInstance should wait for a running mock handler before its test ends")
	})

	t.Run("does not retain exchange", func(t *testing.T) {
		var ref weak.Pointer[binance.Exchange]
		t.Run("instance", func(t *testing.T) {
			ref = weak.Make(newInstance(t))
		})
		assert.Eventually(t, func() bool {
			runtime.GC()
			return ref.Value() == nil
		}, 10*time.Second, 10*time.Millisecond, "MockWebsocketInstance should not keep the exchange reachable once its test ends")
	})
}

func TestMockHandlersTrack(t *testing.T) {
	t.Parallel()

	newRequest := func(tb testing.TB) *http.Request {
		tb.Helper()
		return httptest.NewRequestWithContext(tb.Context(), http.MethodGet, "/", http.NoBody)
	}

	t.Run("refuses requests after stop", func(t *testing.T) {
		t.Parallel()
		var m mockHandlers
		var calls int
		h := m.track(t, func(http.ResponseWriter, *http.Request) { calls++ })

		h(httptest.NewRecorder(), newRequest(t))
		require.Equal(t, 1, calls, "track must run the handler before stop")

		stopped := m.stop()
		w := httptest.NewRecorder()
		h(w, newRequest(t))
		assert.Equal(t, 1, calls, "track should not run the handler after stop")
		assert.Equal(t, http.StatusServiceUnavailable, w.Code, "track should refuse a request after stop")
		select {
		case <-stopped:
		default:
			assert.Fail(t, "stop's channel should be closed when no handler is running")
		}
		assert.Equal(t, stopped, m.stop(), "stop should return the same channel when called again")
	})

	t.Run("stays open until the running handler returns", func(t *testing.T) {
		t.Parallel()
		var m mockHandlers
		entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
		h := m.track(t, func(http.ResponseWriter, *http.Request) {
			close(entered)
			<-release
		})
		r := newRequest(t)
		go func() {
			defer close(returned)
			h(httptest.NewRecorder(), r)
		}()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			require.FailNow(t, "The handler must start")
		}
		stopped := m.stop()
		select {
		case <-stopped:
			assert.Fail(t, "stop's channel should stay open while a handler is running")
		default:
		}
		close(release)
		select {
		case <-returned:
		case <-time.After(10 * time.Second):
			require.FailNow(t, "The handler must return")
		}
		select {
		case <-stopped:
		default:
			assert.Fail(t, "stop's channel should be closed once the running handler has returned")
		}
	})

	for _, tc := range []struct {
		name   string
		value  any
		report string
	}{
		{"reports a panic while its handler still counts as running", "mock failure", "mock failure"},
		{"reports a panic that only wraps the abort sentinel", fmt.Errorf("wrapped: %w", http.ErrAbortHandler), "wrapped: "},
		{"passes an aborted response through without a report", http.ErrAbortHandler, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var m mockHandlers
			entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var stopped <-chan struct{}
			var reportedAfterReturn bool
			rec := &testutils.FailureRecorder{TB: t}
			rec.OnFailure = func() {
				select {
				case <-stopped:
					reportedAfterReturn = true
				default:
				}
			}
			h := m.track(rec, func(http.ResponseWriter, *http.Request) {
				close(entered)
				<-release
				panic(tc.value)
			})
			r := newRequest(t)
			var escaped error
			go func() {
				defer close(returned)
				defer func() { escaped, _ = recover().(error) }()
				h(httptest.NewRecorder(), r)
			}()
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				require.FailNow(t, "The handler must start")
			}
			stopped = m.stop()
			close(release)
			select {
			case <-returned:
			case <-time.After(10 * time.Second):
				require.FailNow(t, "The handler must return")
			}
			assert.ErrorIs(t, escaped, http.ErrAbortHandler, "track should abort the response of a handler that panics")
			if tc.report == "" {
				assert.Empty(t, rec.Failures, "track should not report an aborted response")
				return
			}
			require.Len(t, rec.Failures, 1, "track must report the panic once")
			assert.Contains(t, rec.Failures[0], "Mock handler should not panic", "track should say what the failure is")
			assert.Contains(t, rec.Failures[0], tc.report, "track should report the panic's value")
			assert.False(t, reportedAfterReturn, "track should report the panic before its handler stops counting as running")
		})
	}
}

func TestMockHandlersStop(t *testing.T) {
	t.Parallel()

	t.Run("closes at once when no handler is running", func(t *testing.T) {
		t.Parallel()
		var m mockHandlers
		select {
		case <-m.stop():
		default:
			assert.Fail(t, "stop's channel should be closed when no handler is running")
		}
	})

	t.Run("stays open while a handler is running", func(t *testing.T) {
		t.Parallel()
		m := mockHandlers{running: 1}
		select {
		case <-m.stop():
			assert.Fail(t, "stop's channel should stay open while a handler is running")
		default:
		}
	})

	t.Run("returns the same channel when called again", func(t *testing.T) {
		t.Parallel()
		m := mockHandlers{running: 1}
		stopped := m.stop()
		assert.Equal(t, stopped, m.stop(), "stop should return the same channel when called again")
	})
}

func TestMockHandlersDone(t *testing.T) {
	t.Parallel()

	t.Run("closes stop's channel once the last handler returns", func(t *testing.T) {
		t.Parallel()
		m := mockHandlers{running: 2}
		stopped := m.stop()
		m.done()
		select {
		case <-stopped:
			assert.Fail(t, "stop's channel should stay open while another handler is running")
		default:
		}
		m.done()
		select {
		case <-stopped:
		default:
			assert.Fail(t, "stop's channel should be closed once the last handler has returned")
		}
	})

	t.Run("before stop", func(t *testing.T) {
		t.Parallel()
		m := mockHandlers{running: 1}
		m.done()
		select {
		case <-m.stop():
		default:
			assert.Fail(t, "stop's channel should be closed once the only handler has returned")
		}
	})
}

func TestForgetWebsocketSetup(t *testing.T) {
	t.Parallel()
	forgottenKey, keptKey := weak.Make(new(exchange.Base)), weak.Make(new(exchange.Base))
	setupWsMutex.Lock()
	setupWsOnce[forgottenKey], setupWsOnce[keptKey] = true, true
	setupWsMutex.Unlock()
	t.Cleanup(func() { forgetWebsocketSetup(keptKey) })

	forgetWebsocketSetup(forgottenKey)

	setupWsMutex.Lock()
	_, forgottenFound := setupWsOnce[forgottenKey]
	_, keptFound := setupWsOnce[keptKey]
	setupWsMutex.Unlock()
	assert.False(t, forgottenFound, "forgetWebsocketSetup should drop the given exchange's entry")
	assert.True(t, keptFound, "forgetWebsocketSetup should keep other exchanges' entries")
}

func TestSetupWebsocket(t *testing.T) {
	server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	websocketURL := "ws" + strings.TrimPrefix(server.URL, "http")
	const trafficTimeout = 5 * time.Second

	t.Run("multi-connection management", func(t *testing.T) {
		e := newMultiConnectionSetupExchange(t, websocketURL, dialer, trafficTimeout)
		t.Cleanup(func() {
			if e.Base.Websocket.IsConnected() {
				assert.NoError(t, e.Base.Websocket.Shutdown(), "Websocket shutdown should not error after SetupWebsocket")
			}
		})

		SetupWebsocket(t, e)

		assert.Empty(t, e.Base.Features.Subscriptions, "Features.Subscriptions should be cleared by SetupWebsocket")
		assert.True(t, e.Base.Websocket.IsConnected(), "Websocket manager should be connected after SetupWebsocket")
		require.NoError(t, e.Base.Websocket.Orderbook.LoadSnapshot(t.Context(), testBook(t)), "LoadSnapshot must not error")
		assert.Len(t, e.Base.Websocket.DataHandler.C, 1, "SetupWebsocket should leave the orderbook on the DataHandler the test reads")

		conn, err := e.Base.Websocket.GetConnection(multiConnectionFilter)
		require.NoError(t, err, "GetConnection must not error after SetupWebsocket on a multi-connection manager")
		assert.NotNil(t, conn, "GetConnection should return a connection after SetupWebsocket on a multi-connection manager")
		assert.Empty(t, conn.Subscriptions().List(), "Connection subscriptions should remain empty when subscriptions are not required")
	})

	t.Run("already set up", func(t *testing.T) {
		e := newMultiConnectionSetupExchange(t, websocketURL, dialer, trafficTimeout)
		SetupWebsocket(t, e)
		// Disabled, so only the set-up-once check can stop the second call skipping its test
		require.NoError(t, e.Base.Websocket.Disable(), "Websocket disable must not error")
		var skipped bool
		t.Run("again", func(t *testing.T) {
			t.Cleanup(func() { skipped = t.Skipped() })
			SetupWebsocket(t, e)
		})
		assert.False(t, skipped, "SetupWebsocket should return early for an exchange it has already set up")
	})

	t.Run("already connected", func(t *testing.T) {
		// A silent connection must outlast any pause before SetupWebsocket, or the traffic monitor drops it
		e := newMultiConnectionSetupExchange(t, websocketURL, dialer, time.Hour)
		t.Cleanup(func() { assert.NoError(t, e.Base.Websocket.Disable(), "Websocket disable should not error") })
		e.Base.Websocket.SetSubscriptionsNotRequired()
		require.NoError(t, e.Base.Websocket.Connect(t.Context()), "Connect must not error")
		SetupWebsocket(t, e)
		assert.Len(t, e.Base.Features.Subscriptions, 1, "SetupWebsocket should leave a connected exchange alone")
	})

	t.Run("relays a frame handled during connect", func(t *testing.T) {
		const reply = "auth reply"
		handled := make(chan struct{})
		replyHandled := sync.OnceFunc(func() { close(handled) })
		// A silent connection must outlast the test, or the monitors reconnect it and authenticate again
		e := newMultiConnectionSetupExchange(t, websocketURL, dialer, time.Hour, func(e *multiConnectionSetupExchange, s *websocket.ConnectionSetup) {
			s.Handler = func(ctx context.Context, _ websocket.Connection, msg []byte) error {
				defer replyHandled()
				return e.Base.Websocket.DataHandler.Send(ctx, string(msg))
			}
			// The server echoes the frame, and waiting for the reader to handle the echo puts that before Connect returns
			s.Authenticate = func(ctx context.Context, conn websocket.Connection) error {
				if err := conn.SendRawMessage(ctx, request.Unset, gws.TextMessage, []byte(reply)); err != nil {
					return err
				}
				select {
				case <-handled:
					return nil
				case <-time.After(10 * time.Second):
					return errors.New("reply not handled within ten seconds")
				}
			}
		})
		e.Base.Websocket.SetCanUseAuthenticatedEndpoints(true)
		t.Cleanup(func() { assert.NoError(t, e.Base.Websocket.Disable(), "Websocket disable should not error") })

		SetupWebsocket(t, e)

		select {
		case got := <-e.Base.Websocket.DataHandler.C:
			assert.Equal(t, reply, got.Data, "SetupWebsocket should relay the frame handled during Connect")
		default:
			assert.Fail(t, "SetupWebsocket should relay a frame handled during Connect to the relay its test reads")
		}
	})

	t.Run("websocket disabled", func(t *testing.T) {
		e := newMultiConnectionSetupExchange(t, websocketURL, dialer, trafficTimeout)
		require.NoError(t, e.Base.Websocket.Disable(), "Websocket disable must not error")
		var skipped bool
		t.Run("setup", func(t *testing.T) {
			t.Cleanup(func() { skipped = t.Skipped() })
			SetupWebsocket(t, e)
		})
		assert.True(t, skipped, "SetupWebsocket should skip a test whose websocket is disabled")
	})

	t.Run("does not retain exchange", func(t *testing.T) {
		recorded := func(key weak.Pointer[exchange.Base]) bool {
			setupWsMutex.Lock()
			defer setupWsMutex.Unlock()
			_, ok := setupWsOnce[key]
			return ok
		}
		ref, key := func() (weak.Pointer[multiConnectionSetupExchange], weak.Pointer[exchange.Base]) {
			e := newMultiConnectionSetupExchange(t, websocketURL, dialer, trafficTimeout)
			SetupWebsocket(t, e)
			require.True(t, e.Base.Websocket.IsConnected(), "Websocket must be connected after SetupWebsocket")
			require.NoError(t, e.Base.Websocket.Disable(), "Websocket disable must not error")
			key := weak.Make(&e.Base)
			require.True(t, recorded(key), "SetupWebsocket must record the exchange it set up")
			// The exchange must stay referenced until its entry has been seen, or it could be collected and forgotten first
			runtime.KeepAlive(e)
			return weak.Make(e), key
		}()
		assert.Eventually(t, func() bool {
			runtime.GC()
			return ref.Value() == nil
		}, 10*time.Second, 10*time.Millisecond, "SetupWebsocket should not keep a disabled exchange reachable")
		assert.Eventually(t, func() bool {
			runtime.GC()
			return !recorded(key)
		}, 10*time.Second, 10*time.Millisecond, "SetupWebsocket should forget an exchange once it is collected")
	})
}
