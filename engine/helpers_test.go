package engine

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/communications"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/dispatch"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/deposit"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/stats"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/livetest"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/network"
	"github.com/thrasher-corp/gocryptotrader/log"
)

var testExchange = "Bitstamp"

// newTestExchangeManager returns an exchange manager that, in mock runs, loads exchanges without their live APIs
func newTestExchangeManager() *ExchangeManager {
	m := NewExchangeManager()
	if livetest.Mock {
		m.Builder = testexch.OfflineBuilder{New: NewSupportedExchangeByName}
	}
	return m
}

func CreateTestBot(tb testing.TB) *Engine {
	tb.Helper()
	cFormat := &currency.PairFormat{Uppercase: true}
	cp1 := currency.NewBTCUSD()
	cp2 := currency.NewBTCUSDT()

	pairs1 := map[asset.Item]*currency.PairStore{
		asset.Spot: {
			AssetEnabled: true,
			Available:    currency.Pairs{cp1},
			Enabled:      currency.Pairs{cp1},
		},
	}
	pairs2 := map[asset.Item]*currency.PairStore{
		asset.Spot: {
			AssetEnabled: true,
			Available:    currency.Pairs{cp2},
			Enabled:      currency.Pairs{cp2},
		},
	}
	bot := &Engine{
		ExchangeManager: newTestExchangeManager(),
		Config: &config.Config{Exchanges: []config.Exchange{
			{
				Name:                    testExchange,
				Enabled:                 true,
				WebsocketTrafficTimeout: time.Second,
				API: config.APIConfig{
					Credentials: config.APICredentialsConfig{},
				},
				CurrencyPairs: &currency.PairsManager{
					RequestFormat:   cFormat,
					ConfigFormat:    cFormat,
					UseGlobalFormat: true,
					Pairs:           pairs1,
				},
			},
			{
				Name:                    "binance",
				Enabled:                 true,
				WebsocketTrafficTimeout: time.Second,
				API: config.APIConfig{
					Credentials: config.APICredentialsConfig{},
				},
				CurrencyPairs: &currency.PairsManager{
					RequestFormat:   cFormat,
					ConfigFormat:    cFormat,
					UseGlobalFormat: true,
					Pairs:           pairs2,
				},
			},
		}},
	}
	err := bot.LoadExchange(testExchange)
	assert.NoError(tb, err, "LoadExchange should not error")

	return bot
}

func TestGetSubsystemsStatus(t *testing.T) {
	assert.Len(t, (&Engine{}).GetSubsystemsStatus(), 12, "GetSubsystemStatus should return the correct number of subsystems")
}

func TestGetRPCEndpoints(t *testing.T) {
	_, err := (&Engine{}).GetRPCEndpoints()
	require.ErrorIs(t, err, errNilConfig)

	m, err := (&Engine{Config: &config.Config{}}).GetRPCEndpoints()
	require.NoError(t, err)
	assert.Len(t, m, 2, "GetRPCEndpoints should return the correct number of RPC endpoints")
}

func TestSetSubsystem(t *testing.T) { //nolint // TO-DO: Fix race t.Parallel() usage
	testCases := []struct {
		Subsystem    string
		Engine       *Engine
		EnableError  error
		DisableError error
	}{
		{Subsystem: "sillyBilly", EnableError: errNilBot, DisableError: errNilBot},
		{Subsystem: "sillyBilly", Engine: &Engine{}, EnableError: errNilConfig, DisableError: errNilConfig},
		{Subsystem: "sillyBilly", Engine: &Engine{Config: &config.Config{}}, EnableError: errSubsystemNotFound, DisableError: errSubsystemNotFound},
		{
			Subsystem:    CommunicationsManagerName,
			Engine:       &Engine{Config: &config.Config{}},
			EnableError:  communications.ErrNoRelayersEnabled,
			DisableError: ErrNilSubsystem,
		},
		{
			Subsystem:    ConnectionManagerName,
			Engine:       &Engine{Config: &config.Config{ConnectionMonitor: *localConnectionMonitorConfig()}},
			EnableError:  nil,
			DisableError: nil,
		},
		{
			Subsystem:    OrderManagerName,
			Engine:       &Engine{Config: &config.Config{}},
			EnableError:  nil,
			DisableError: nil,
		},
		{
			Subsystem:    PortfolioManagerName,
			Engine:       &Engine{Config: &config.Config{}},
			EnableError:  errNilExchangeManager,
			DisableError: ErrNilSubsystem,
		},
		{
			Subsystem:    NTPManagerName,
			Engine:       &Engine{Config: &config.Config{Logging: log.Config{Enabled: new(false)}}},
			EnableError:  errNilNTPConfigValues,
			DisableError: ErrNilSubsystem,
		},
		{
			Subsystem:    DatabaseConnectionManagerName,
			Engine:       &Engine{Config: &config.Config{}},
			EnableError:  database.ErrDatabaseSupportDisabled,
			DisableError: ErrSubSystemNotStarted,
		},
		{
			Subsystem:    SyncManagerName,
			Engine:       &Engine{Config: &config.Config{}},
			EnableError:  errNoSyncItemsEnabled,
			DisableError: ErrNilSubsystem,
		},
		{
			Subsystem:    dispatch.Name,
			Engine:       &Engine{Config: &config.Config{}},
			EnableError:  nil,
			DisableError: nil,
		},
		{
			Subsystem:    grpcName,
			Engine:       &Engine{Config: &config.Config{}},
			EnableError:  errGRPCManagementFault,
			DisableError: errGRPCManagementFault,
		},
		{
			Subsystem:    grpcProxyName,
			Engine:       &Engine{Config: &config.Config{}},
			EnableError:  errGRPCManagementFault,
			DisableError: errGRPCManagementFault,
		},
		{
			Subsystem:    dataHistoryManagerName,
			Engine:       &Engine{Config: &config.Config{}},
			EnableError:  database.ErrNilInstance,
			DisableError: ErrNilSubsystem,
		},
	}

	for _, tt := range testCases {
		t.Run(tt.Subsystem, func(t *testing.T) {
			t.Parallel()
			err := tt.Engine.SetSubsystem(tt.Subsystem, true)
			require.ErrorIs(t, err, tt.EnableError)

			err = tt.Engine.SetSubsystem(tt.Subsystem, false)
			require.ErrorIs(t, err, tt.DisableError)
		})
	}
}

func TestSetSubsystemEnableDeniedAfterShutdownRequest(t *testing.T) {
	t.Parallel()
	bot := &Engine{Config: &config.Config{}}
	bot.RequestShutdown()

	err := bot.SetSubsystem(ConnectionManagerName, true)
	require.ErrorIs(t, err, errRuntimeShutdownRequest)
}

func TestGetExchangeOTPs(t *testing.T) {
	t.Parallel()
	bot := CreateTestBot(t)
	_, err := bot.GetExchangeOTPs()
	if err == nil {
		t.Fatal("Expected err with no exchange OTP secrets set")
	}

	bnCfg, err := bot.Config.GetExchangeConfig("binance")
	if err != nil {
		t.Fatal(err)
	}
	bCfg, err := bot.Config.GetExchangeConfig(testExchange)
	if err != nil {
		t.Fatal(err)
	}

	bnCfg.API.Credentials.OTPSecret = "JBSWY3DPEHPK3PXP"
	bCfg.API.Credentials.OTPSecret = "JBSWY3DPEHPK3PXP"
	result, err := bot.GetExchangeOTPs()
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 2 {
		t.Fatal("Expected 2 OTP results")
	}

	bnCfg.API.Credentials.OTPSecret = "°"
	result, err = bot.GetExchangeOTPs()
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 1 {
		t.Fatal("Expected 1 OTP code with invalid OTP Secret")
	}

	// Flush settings
	bnCfg.API.Credentials.OTPSecret = ""
	bCfg.API.Credentials.OTPSecret = ""
}

func TestGetExchangeoOTPByName(t *testing.T) {
	t.Parallel()
	bot := CreateTestBot(t)
	_, err := bot.GetExchangeOTPByName(testExchange)
	if err == nil {
		t.Fatal("Expected err with no exchange OTP secrets set")
	}

	bCfg, err := bot.Config.GetExchangeConfig(testExchange)
	if err != nil {
		t.Fatal(err)
	}

	bCfg.API.Credentials.OTPSecret = "JBSWY3DPEHPK3PXP"
	result, err := bot.GetExchangeOTPByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	if result == "" {
		t.Fatal("Expected valid OTP code")
	}

	// Flush setting
	bCfg.API.Credentials.OTPSecret = ""
}

func TestGetAuthAPISupportedExchanges(t *testing.T) {
	t.Parallel()
	e := CreateTestBot(t)
	if result := e.GetAuthAPISupportedExchanges(); len(result) != 0 {
		t.Fatal("Unexpected result", result)
	}

	exch, err := e.ExchangeManager.GetExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}

	b := exch.GetBase()
	b.API.AuthenticatedWebsocketSupport = true
	b.SetCredentials(&accounts.Credentials{Key: "test", Secret: "test"})
	if result := e.GetAuthAPISupportedExchanges(); len(result) != 1 {
		t.Fatal("Unexpected result", result)
	}
}

func TestIsOnline(t *testing.T) {
	t.Parallel()
	e := CreateTestBot(t)
	e.Config.ConnectionMonitor = *localConnectionMonitorConfig()
	var err error
	e.connectionManager, err = setupConnectionManager(&e.Config.ConnectionMonitor)
	require.NoError(t, err, "setupConnectionManager must not error")
	require.False(t, e.IsOnline(), "IsOnline must be false before the connection manager starts")

	require.NoError(t, e.connectionManager.Start(), "connection manager Start must not error")
	t.Cleanup(func() { assert.NoError(t, e.connectionManager.Stop(), "connection manager Stop should not error") })
	assert.Eventually(t, e.IsOnline, 5*time.Second, 10*time.Millisecond, "IsOnline should become true once the connection manager is running")
}

func TestGetSpecificAvailablePairs(t *testing.T) {
	t.Parallel()
	e := CreateTestBot(t)
	c := currency.Code{
		Item: &currency.Item{
			Role:   currency.Cryptocurrency,
			Symbol: "usdt",
		},
	}
	e.Config = &config.Config{
		Exchanges: []config.Exchange{
			{
				Enabled: true,
				Name:    testExchange,
				CurrencyPairs: &currency.PairsManager{Pairs: map[asset.Item]*currency.PairStore{
					asset.Spot: {
						AssetEnabled: true,
						Enabled:      currency.Pairs{currency.NewBTCUSD(), currency.NewPair(currency.BTC, c)},
						Available:    currency.Pairs{currency.NewBTCUSD(), currency.NewPair(currency.BTC, c)},
						ConfigFormat: &currency.PairFormat{
							Uppercase: true,
						},
					},
				}},
			},
		},
	}
	assetType := asset.Spot

	result := e.GetSpecificAvailablePairs(true, true, true, true, assetType)
	btcUSD := currency.NewBTCUSD()
	if !result.Contains(btcUSD, true) {
		t.Error("Unexpected result")
	}

	btcUSDT := currency.NewPair(currency.BTC, c)
	if !result.Contains(btcUSDT, false) {
		t.Error("Unexpected result")
	}

	result = e.GetSpecificAvailablePairs(true, true, false, false, assetType)

	if result.Contains(btcUSDT, false) {
		t.Error("Unexpected result")
	}

	ltcBTC := currency.NewPair(currency.LTC, currency.BTC)
	result = e.GetSpecificAvailablePairs(true, false, false, true, assetType)
	if result.Contains(ltcBTC, false) {
		t.Error("Unexpected result")
	}
}

func TestIsRelatablePairs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		p1, p2  currency.Pair
		tether  bool
		related bool
	}{
		{"similar names", currency.NewPair(currency.XBT, currency.USD), currency.NewBTCUSD(), false, true},
		{"similar names reversed", currency.NewBTCUSD(), currency.NewPair(currency.XBT, currency.USD), false, true},
		{"tether disabled", currency.NewPair(currency.XBT, currency.USD), currency.NewBTCUSDT(), false, false},
		{"tether enabled", currency.NewPair(currency.XBT, currency.USDT), currency.NewBTCUSD(), true, true},
		{"different ordering tether enabled", currency.NewPair(currency.AE, currency.USDT), currency.NewPair(currency.USDT, currency.AE), true, true},
		{"different ordering tether disabled", currency.NewPair(currency.AE, currency.USDT), currency.NewPair(currency.USDT, currency.AE), false, true},
		{"similar names different fiat", currency.NewPair(currency.XBT, currency.EUR), currency.NewPair(currency.BTC, currency.AUD), false, true},
		{"different fiat different ordering", currency.NewPair(currency.USD, currency.BTC), currency.NewPair(currency.BTC, currency.EUR), false, true},
		{"different fiat tether enabled", currency.NewPair(currency.USD, currency.BTC), currency.NewBTCUSDT(), true, true},
		{"crypto pairs similar names", currency.NewPair(currency.LTC, currency.BTC), currency.NewPair(currency.BTC, currency.LTC), false, true},
		{"crypto pairs different bases", currency.NewPair(currency.LTC, currency.ETH), currency.NewPair(currency.BTC, currency.ETH), false, false},
		{"USDT/USD not relatable to BTC/USD", currency.NewPair(currency.USDT, currency.USD), currency.NewBTCUSD(), true, false},
		{"XBT translation", currency.NewPair(currency.XBT, currency.LTC), currency.NewPair(currency.BTC, currency.LTC), false, true},
		{"XBT translation reversed", currency.NewPair(currency.LTC, currency.XBT), currency.NewPair(currency.BTC, currency.LTC), false, true},
		{"non-relatable fiat pair", currency.NewPair(currency.EUR, currency.USD), currency.NewBTCUSD(), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.related, IsRelatablePairs(tc.p1, tc.p2, tc.tether))
		})
	}
}

func TestGetRelatableCryptocurrencies(t *testing.T) {
	t.Parallel()
	CreateTestBot(t)
	btcltc, err := currency.NewPairFromStrings("BTC", "LTC")
	if err != nil {
		t.Fatal(err)
	}

	btcbtc, err := currency.NewPairFromStrings("BTC", "BTC")
	if err != nil {
		t.Fatal(err)
	}

	ltcltc, err := currency.NewPairFromStrings("LTC", "LTC")
	if err != nil {
		t.Fatal(err)
	}

	btceth, err := currency.NewPairFromStrings("BTC", "ETH")
	if err != nil {
		t.Fatal(err)
	}

	p := GetRelatableCryptocurrencies(btcltc)
	if p.Contains(btcltc, true) {
		t.Error("Unexpected result")
	}
	if p.Contains(btcbtc, true) {
		t.Error("Unexpected result")
	}
	if p.Contains(ltcltc, true) {
		t.Error("Unexpected result")
	}
	if !p.Contains(btceth, true) {
		t.Error("Unexpected result")
	}

	p = GetRelatableCryptocurrencies(btcltc)
	if p.Contains(btcltc, true) {
		t.Error("Unexpected result")
	}
	if p.Contains(btcbtc, true) {
		t.Error("Unexpected result")
	}
	if p.Contains(ltcltc, true) {
		t.Error("Unexpected result")
	}
	if !p.Contains(btceth, true) {
		t.Error("Unexpected result")
	}
}

func TestGetRelatableFiatCurrencies(t *testing.T) {
	t.Parallel()
	btcUSD, err := currency.NewPairFromStrings("BTC", "USD")
	if err != nil {
		t.Fatal(err)
	}

	btcEUR, err := currency.NewPairFromStrings("BTC", "EUR")
	if err != nil {
		t.Fatal(err)
	}

	p := GetRelatableFiatCurrencies(btcUSD)
	if !p.Contains(btcEUR, true) {
		t.Error("Unexpected result")
	}

	if p.Contains(currency.NewPair(currency.DOGE, currency.XRP), true) {
		t.Error("Unexpected result")
	}
}

func TestMapCurrenciesByExchange(t *testing.T) {
	t.Parallel()
	pairs := []currency.Pair{
		currency.NewBTCUSD(),
		currency.NewPair(currency.BTC, currency.EUR),
	}
	for _, tc := range []struct {
		name      string
		requested currency.Pairs
		expected  map[string]currency.Pairs
	}{
		{
			name:      "exchange without a requested pair is left out",
			requested: currency.Pairs{pairs[0], currency.NewPair(currency.BTC, currency.JPY), pairs[1]},
			expected:  map[string]currency.Pairs{testExchange: pairs},
		},
		{
			name:      "each exchange maps to its requested pairs",
			requested: currency.Pairs{pairs[0], currency.NewPair(currency.BTC, currency.JPY), pairs[1], currency.NewBTCUSDT()},
			expected:  map[string]currency.Pairs{testExchange: pairs, "binance": {currency.NewBTCUSDT()}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := CreateTestBot(t)
			exch, err := e.GetExchangeByName(testExchange)
			require.NoError(t, err, "GetExchangeByName must not error")
			available := currency.Pairs{pairs[1], pairs[0], currency.NewPair(currency.ETH, currency.USD)}
			require.NoError(t, exch.GetBase().UpdatePairs(available, asset.Spot, false), "UpdatePairs must not error")

			result := e.MapCurrenciesByExchange(tc.requested, true, asset.Spot)
			assert.Equal(t, tc.expected, result, "MapCurrenciesByExchange should map only the requested pairs each exchange supports")
		})
	}
}

func TestGetExchangeNamesByCurrency(t *testing.T) {
	t.Parallel()
	btsusd, err := currency.NewPairFromStrings("BTC", "USD")
	if err != nil {
		t.Fatal(err)
	}

	btcjpy, err := currency.NewPairFromStrings("BTC", "JPY")
	if err != nil {
		t.Fatal(err)
	}

	blahjpy, err := currency.NewPairFromStrings("blah", "JPY")
	if err != nil {
		t.Fatal(err)
	}

	e := CreateTestBot(t)
	bf := "Bitflyer"
	e.Config.Exchanges = append(e.Config.Exchanges, config.Exchange{
		Enabled: true,
		Name:    bf,
		CurrencyPairs: &currency.PairsManager{Pairs: map[asset.Item]*currency.PairStore{
			asset.Spot: {
				AssetEnabled: true,
				Enabled:      currency.Pairs{btcjpy},
				Available:    currency.Pairs{btcjpy},
				ConfigFormat: &currency.PairFormat{
					Uppercase: true,
				},
			},
		}},
	})
	assetType := asset.Spot

	result := e.GetExchangeNamesByCurrency(btsusd,
		true,
		assetType)
	if !slices.Contains(result, testExchange) {
		t.Fatal("Unexpected result")
	}

	result = e.GetExchangeNamesByCurrency(btcjpy,
		true,
		assetType)
	if !slices.Contains(result, bf) {
		t.Fatal("Unexpected result")
	}

	result = e.GetExchangeNamesByCurrency(blahjpy,
		true,
		assetType)
	if len(result) > 0 {
		t.Fatal("Unexpected result")
	}
}

func TestGetExchangeHighestPriceByCurrencyPair(t *testing.T) {
	t.Parallel()
	CreateTestBot(t)

	p, err := currency.NewPairFromStrings("BTC", "USD")
	if err != nil {
		t.Fatal(err)
	}

	err = stats.Add("Bitfinex", p, asset.Spot, 1000, 10000)
	if err != nil {
		t.Error(err)
	}
	err = stats.Add(testExchange, p, asset.Spot, 1337, 10000)
	if err != nil {
		t.Error(err)
	}
	exchangeName, err := GetExchangeHighestPriceByCurrencyPair(p, asset.Spot)
	if err != nil {
		t.Error(err)
	}

	if exchangeName != testExchange {
		t.Error("Unexpected result")
	}

	btcaud, err := currency.NewPairFromStrings("BTC", "AUD")
	if err != nil {
		t.Fatal(err)
	}

	_, err = GetExchangeHighestPriceByCurrencyPair(btcaud, asset.Spot)
	if err == nil {
		t.Error("Unexpected result")
	}
}

func TestGetExchangeLowestPriceByCurrencyPair(t *testing.T) {
	t.Parallel()
	CreateTestBot(t)

	p, err := currency.NewPairFromStrings("BTC", "USD")
	if err != nil {
		t.Fatal(err)
	}

	err = stats.Add("Bitfinex", p, asset.Spot, 1000, 10000)
	if err != nil {
		t.Error(err)
	}
	err = stats.Add(testExchange, p, asset.Spot, 1337, 10000)
	if err != nil {
		t.Error(err)
	}
	exchangeName, err := GetExchangeLowestPriceByCurrencyPair(p, asset.Spot)
	if err != nil {
		t.Error(err)
	}

	if exchangeName != "Bitfinex" {
		t.Error("Unexpected result")
	}

	btcaud, err := currency.NewPairFromStrings("BTC", "AUD")
	if err != nil {
		t.Fatal(err)
	}

	_, err = GetExchangeLowestPriceByCurrencyPair(btcaud, asset.Spot)
	if err == nil {
		t.Error("Unexpected result")
	}
}

func TestGetCryptocurrenciesByExchange(t *testing.T) {
	t.Parallel()
	e := CreateTestBot(t)
	_, err := e.GetCryptocurrenciesByExchange("Bitfinex", false, false, asset.Spot)
	if err != nil {
		t.Fatalf("Err %s", err)
	}
}

type fakeDepositExchangeOpts struct {
	SupportsAuth             bool
	SupportsMultiChain       bool
	RequiresChainSet         bool
	ReturnMultipleChains     bool
	ThrowPairError           bool
	ThrowTransferChainError  bool
	ThrowDepositAddressError bool
}

type fakeDepositExchange struct {
	exchange.IBotExchange
	*fakeDepositExchangeOpts
	base     *exchange.Base
	returned *exchange.Base // what GetBase returns in place of base, as a custom exchange can answer for its credentials itself
}

func newFakeDepositExchange(opts *fakeDepositExchangeOpts) fakeDepositExchange {
	b := &exchange.Base{
		Features: exchange.Features{Supports: exchange.FeaturesSupported{
			RESTCapabilities: protocol.Features{
				MultiChainDeposits:                opts.SupportsMultiChain,
				MultiChainDepositRequiresChainSet: opts.RequiresChainSet,
			},
		}},
	}
	b.SetCredentials(&accounts.Credentials{Key: "configured"})
	return fakeDepositExchange{fakeDepositExchangeOpts: opts, base: b}
}

func (f fakeDepositExchange) GetName() string {
	return "fake"
}

func (f fakeDepositExchange) GetBase() *exchange.Base {
	return cmp.Or(f.returned, f.base)
}

func (f fakeDepositExchange) GetCredentials(ctx context.Context) (*accounts.Credentials, error) {
	return f.base.GetCredentials(ctx)
}

func (f fakeDepositExchange) GetDefaultCredentials() *accounts.Credentials {
	return f.base.GetDefaultCredentials()
}

func (f fakeDepositExchange) IsRESTAuthenticationSupported() bool {
	return f.SupportsAuth
}

func (f fakeDepositExchange) GetAvailableTransferChains(_ context.Context, c currency.Code) ([]string, error) {
	if f.ThrowTransferChainError {
		return nil, errors.New("unable to get available transfer chains")
	}
	if c.Equal(currency.XRP) {
		return nil, nil
	}
	if c.Equal(currency.USDT) {
		return []string{"sol", "btc", "usdt", ""}, nil
	}
	return []string{"BITCOIN"}, nil
}

func (f fakeDepositExchange) GetDepositAddress(ctx context.Context, c currency.Code, accountID, chain string) (*deposit.Address, error) {
	if f.ThrowDepositAddressError {
		return nil, errors.New("unable to get deposit address")
	}
	creds, err := f.base.GetCredentials(ctx)
	if err != nil {
		return nil, err
	}
	address := "fakeaddr"
	if accountID != "" || *creds != *f.base.GetDefaultCredentials() {
		address += " of " + creds.Key + "/" + creds.SubAccount + "/" + accountID
	}
	if !c.Equal(currency.BTC) {
		address += " for " + c.String()
	}
	if chain != "" {
		address += " on " + chain
	}
	return &deposit.Address{Address: address, Tag: "faketag", Chain: chain}, nil
}

// accountContext returns the context of a call with its own credentials or sub-account, when given
func accountContext(ctx context.Context, creds *accounts.Credentials, subAccount string) context.Context {
	if creds != nil {
		ctx = accounts.DeployCredentialsToContext(ctx, creds)
	}
	if subAccount != "" {
		ctx = accounts.DeploySubAccountOverrideToContext(ctx, subAccount)
	}
	return ctx
}

func createDepositEngine(opts *fakeDepositExchangeOpts) *Engine {
	ps := currency.PairStore{
		AssetEnabled: true,
		Enabled: currency.Pairs{
			currency.NewBTCUSDT(),
			currency.NewPair(currency.XRP, currency.USDT),
		},
		Available: currency.Pairs{
			currency.NewBTCUSDT(),
			currency.NewPair(currency.XRP, currency.USDT),
		},
	}
	if opts.ThrowPairError {
		ps.Available = nil
	}
	return &Engine{
		Settings: Settings{CoreSettings: CoreSettings{Verbose: true}},
		Config: &config.Config{
			Exchanges: []config.Exchange{
				{
					Name:    "fake",
					Enabled: true,
					CurrencyPairs: &currency.PairsManager{
						UseGlobalFormat: true,
						ConfigFormat:    &currency.EMPTYFORMAT,
						Pairs: map[asset.Item]*currency.PairStore{
							asset.Spot: &ps,
						},
					},
				},
			},
		},
		ExchangeManager: &ExchangeManager{
			exchanges: map[string]exchange.IBotExchange{
				"fake": newFakeDepositExchange(opts),
			},
		},
	}
}

func TestGetCryptocurrencyDepositAddressesByExchange(t *testing.T) {
	t.Parallel()
	const exchName = "fake"
	e := createDepositEngine(&fakeDepositExchangeOpts{SupportsAuth: true, SupportsMultiChain: true})
	_, err := e.GetCryptocurrencyDepositAddressesByExchange(exchName)
	assert.NoError(t, err, "GetCryptocurrencyDepositAddressesByExchange should not error")
	_, err = e.GetCryptocurrencyDepositAddressesByExchange("non-existent")
	assert.ErrorIs(t, err, ErrExchangeNotFound)

	e.DepositAddressManager = SetupDepositAddressManager()
	_, err = e.GetCryptocurrencyDepositAddressesByExchange(exchName)
	if err == nil {
		t.Error("expected error")
	}
	if err = e.DepositAddressManager.Sync(e.GetAllExchangeCryptocurrencyDepositAddresses()); err != nil {
		t.Fatal(err)
	}
	_, err = e.GetCryptocurrencyDepositAddressesByExchange(exchName)
	if err != nil {
		t.Error(err)
	}
}

func TestGetExchangeCryptocurrencyDepositAddress(t *testing.T) {
	t.Parallel()
	e := createDepositEngine(&fakeDepositExchangeOpts{SupportsAuth: true, SupportsMultiChain: true})
	_, err := e.GetExchangeCryptocurrencyDepositAddress(t.Context(), "non-existent", "", "", currency.BTC, false)
	assert.ErrorIs(t, err, ErrExchangeNotFound)

	const exchName = "fake"
	r, err := e.GetExchangeCryptocurrencyDepositAddress(t.Context(), exchName, "", "", currency.BTC, false)
	require.NoError(t, err, "GetExchangeCryptocurrencyDepositAddress must not error")
	assert.Equal(t, "fakeaddr", r.Address, "Should return the correct r.Address")
	e.DepositAddressManager = SetupDepositAddressManager()
	ctx := t.Context()
	// Serial, as the manager syncs right after it
	t.Run("before the manager has synced", func(t *testing.T) {
		r, err := e.GetExchangeCryptocurrencyDepositAddress(ctx, exchName, "", "", currency.BTC, false)
		require.NoError(t, err, "GetExchangeCryptocurrencyDepositAddress must not error")
		assert.Equal(t, "fakeaddr", r.Address, "GetExchangeCryptocurrencyDepositAddress should ask the exchange")
	})
	err = e.DepositAddressManager.Sync(e.GetAllExchangeCryptocurrencyDepositAddresses())
	assert.NoError(t, err, "Sync should not error")
	_, err = e.GetExchangeCryptocurrencyDepositAddress(t.Context(), "meow", "", "", currency.BTC, false)
	assert.ErrorIs(t, err, ErrExchangeNotFound)
	_, err = e.GetExchangeCryptocurrencyDepositAddress(t.Context(), exchName, "", "", currency.BTC, false)
	assert.NoError(t, err, "GetExchangeCryptocurrencyDepositAddress should not error")

	require.NoError(t, e.DepositAddressManager.Sync(map[string]ExchangeDepositAddresses{exchName: {"BTC": {{Address: "stored"}}}}), "Sync must not error")
	for _, tc := range []struct {
		name       string
		creds      *accounts.Credentials
		subAccount string
		accountID  string
		coin       currency.Code // BTC when unset
		chain      string
		bypass     bool
		exp        string
		err        error
	}{
		{name: "the configured account", exp: "stored"},
		{name: "the configured account's credentials", creds: &accounts.Credentials{Key: "configured"}, exp: "stored"},
		{name: "the configured account's main sub-account", subAccount: "main", exp: "stored"},
		{name: "the configured account past the store", bypass: true, exp: "fakeaddr"},
		{name: "another coin past the store", coin: currency.USDT, bypass: true, exp: "fakeaddr for USDT"},
		{name: "a chain past the store", chain: "Bitcoin", bypass: true, exp: "fakeaddr on Bitcoin"},
		{name: "a coin that is not stored", coin: currency.USDT, err: ErrDepositAddressNotFound},
		{name: "a chain that is not stored", chain: "bitcoin", err: errDepositAddressChainNotFound},
		{name: "another account's credentials", creds: &accounts.Credentials{Key: "other"}, exp: "fakeaddr of other//"},
		{name: "a sub-account", subAccount: "sub", exp: "fakeaddr of configured/sub/"},
		{name: "an account ID", accountID: "id", exp: "fakeaddr of configured//id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, err := e.GetExchangeCryptocurrencyDepositAddress(accountContext(t.Context(), tc.creds, tc.subAccount), exchName, tc.accountID, tc.chain, cmp.Or(tc.coin, currency.BTC), tc.bypass)
			require.ErrorIs(t, err, tc.err, "GetExchangeCryptocurrencyDepositAddress must return the expected error")
			if tc.err != nil {
				return
			}
			assert.Equal(t, tc.exp, r.Address, "GetExchangeCryptocurrencyDepositAddress should return the address of the account the call acts for")
			assert.Equal(t, tc.chain, r.Chain, "GetExchangeCryptocurrencyDepositAddress should return an address on the chain asked for")
		})
	}

	// Serial, so that the table's cases run after it and can show what it leaves in e
	t.Run("credentials of another type", func(t *testing.T) {
		_, err := e.GetExchangeCryptocurrencyDepositAddress(context.WithValue(ctx, accounts.ContextCredentialsFlag, "configured"), exchName, "", "", currency.BTC, false)
		assert.ErrorIs(t, err, common.ErrTypeAssertFailure, "GetExchangeCryptocurrencyDepositAddress should return the credentials' error")
	})

	t.Run("an exchange without an address", func(t *testing.T) {
		t.Parallel()
		e := createDepositEngine(&fakeDepositExchangeOpts{SupportsAuth: true, ThrowDepositAddressError: true})
		_, err := e.GetExchangeCryptocurrencyDepositAddress(t.Context(), exchName, "", "", currency.BTC, false)
		assert.ErrorContains(t, err, "unable to get deposit address", "GetExchangeCryptocurrencyDepositAddress should return the exchange's error")
	})
}

func TestIsConfiguredAccount(t *testing.T) {
	t.Parallel()
	configured := accounts.Credentials{Key: "configured", ClientID: "client", SubAccount: "sub"}
	exch := newFakeDepositExchange(&fakeDepositExchangeOpts{})
	exch.base.SetCredentials(&configured)
	otherBase := new(exchange.Base)
	otherBase.SetCredentials(&accounts.Credentials{Key: "configured", ClientID: "client", SubAccount: "other"})
	for _, tc := range []struct {
		name       string
		creds      *accounts.Credentials
		subAccount string
		exp        bool
	}{
		{name: "nothing of its own", exp: true},
		{name: "the configured credentials", creds: &configured, exp: true},
		{name: "the configured credentials with a one-time password", creds: &accounts.Credentials{Key: "configured", ClientID: "client", SubAccount: "sub", OneTimePassword: "123456"}, exp: true},
		{name: "the configured key with its secret", creds: &accounts.Credentials{Key: "configured", Secret: "secret", ClientID: "client", SubAccount: "sub"}, exp: true},
		{name: "the configured sub-account", subAccount: "sub", exp: true},
		{name: "another key", creds: &accounts.Credentials{Key: "other", ClientID: "client", SubAccount: "sub"}},
		{name: "the configured key in another case", creds: &accounts.Credentials{Key: "Configured", ClientID: "client", SubAccount: "sub"}},
		{name: "another client ID", creds: &accounts.Credentials{Key: "configured", ClientID: "other", SubAccount: "sub"}},
		{name: "the configured key without its sub-account", creds: &accounts.Credentials{Key: "configured", ClientID: "client"}},
		{name: "another sub-account", subAccount: "other"},
	} {
		for suffix, exch := range map[string]fakeDepositExchange{
			"":                                exch,
			", a Base without credentials":    {base: exch.base, returned: new(exchange.Base)},
			", a Base with other credentials": {base: exch.base, returned: otherBase},
		} {
			t.Run(tc.name+suffix, func(t *testing.T) {
				t.Parallel()
				got, err := isConfiguredAccount(accountContext(t.Context(), tc.creds, tc.subAccount), exch)
				require.NoError(t, err, "isConfiguredAccount must not error")
				assert.Equal(t, tc.exp, got, "isConfiguredAccount should tell the configured account from others")
			})
		}
	}

	ctx := context.WithValue(t.Context(), accounts.ContextCredentialsFlag, "configured")
	// Serial, so that the table's cases run after it and can show what it leaves in exch
	t.Run("credentials of another type", func(t *testing.T) {
		_, err := isConfiguredAccount(ctx, exch)
		assert.ErrorIs(t, err, common.ErrTypeAssertFailure, "isConfiguredAccount should return the credentials' error")
	})
}

func TestGetAllExchangeCryptocurrencyDepositAddresses(t *testing.T) {
	t.Parallel()
	e := createDepositEngine(&fakeDepositExchangeOpts{})
	if r := e.GetAllExchangeCryptocurrencyDepositAddresses(); len(r) > 0 {
		t.Error("should have no addresses returned for an unauthenticated exchange")
	}
	e = createDepositEngine(&fakeDepositExchangeOpts{SupportsAuth: true, ThrowPairError: true})
	if r := e.GetAllExchangeCryptocurrencyDepositAddresses(); len(r) > 0 {
		t.Error("should have no cryptos returned for no enabled pairs")
	}
	e = createDepositEngine(&fakeDepositExchangeOpts{SupportsAuth: true, SupportsMultiChain: true, ThrowTransferChainError: true})
	if r := e.GetAllExchangeCryptocurrencyDepositAddresses(); len(r["fake"]) != 0 {
		t.Error("should have returned no deposit addresses for a fake exchange with transfer error")
	}
	e = createDepositEngine(&fakeDepositExchangeOpts{SupportsAuth: true, SupportsMultiChain: true, ThrowDepositAddressError: true})
	if r := e.GetAllExchangeCryptocurrencyDepositAddresses(); len(r["fake"]["btc"]) != 0 {
		t.Error("should have returned no deposit addresses for fake exchange with deposit error, with multichain support enabled")
	}
	e = createDepositEngine(&fakeDepositExchangeOpts{SupportsAuth: true, SupportsMultiChain: true, RequiresChainSet: true})
	if r := e.GetAllExchangeCryptocurrencyDepositAddresses(); len(r["fake"]["btc"]) == 0 {
		t.Error("should of returned a BTC address")
	}
	e = createDepositEngine(&fakeDepositExchangeOpts{SupportsAuth: true, SupportsMultiChain: true})
	if r := e.GetAllExchangeCryptocurrencyDepositAddresses(); len(r["fake"]["btc"]) == 0 {
		t.Error("should of returned a BTC address")
	}
	e = createDepositEngine(&fakeDepositExchangeOpts{SupportsAuth: true})
	if r := e.GetAllExchangeCryptocurrencyDepositAddresses(); len(r["fake"]["xrp"]) == 0 {
		t.Error("should have returned a XRP address")
	}
}

func TestGetExchangeNames(t *testing.T) {
	t.Parallel()
	bot := CreateTestBot(t)
	if e := bot.GetExchangeNames(true); len(e) == 0 {
		t.Error("exchange names should be populated")
	}
	if err := bot.UnloadExchange(testExchange); err != nil {
		t.Fatal(err)
	}
	if e := bot.GetExchangeNames(true); slices.Contains(e, testExchange) {
		t.Error("Bitstamp should be missing")
	}
	if e := bot.GetExchangeNames(false); len(e) != 0 {
		t.Errorf("Expected %v Received %v", len(e), 0)
	}

	for i := range bot.Config.Exchanges {
		exch, err := bot.ExchangeManager.NewExchangeByName(bot.Config.Exchanges[i].Name)
		require.Truef(t, err == nil || errors.Is(err, ErrExchangeAlreadyLoaded),
			"%s NewExchangeByName must not error: %s", bot.Config.Exchanges[i].Name, err)
		if exch != nil {
			exch.SetDefaults()
			err = bot.ExchangeManager.Add(exch)
			require.NoError(t, err)
		}
	}
	if e := bot.GetExchangeNames(false); len(e) != len(bot.Config.Exchanges) {
		t.Errorf("Expected %v Received %v", len(bot.Config.Exchanges), len(e))
	}
}

func TestNewSupportedExchangeByName(t *testing.T) {
	t.Parallel()

	for _, name := range exchange.Exchanges {
		exch, err := NewSupportedExchangeByName(name)
		require.NoErrorf(t, err, "NewSupportedExchangeByName must not error for %s", name)
		require.NotNilf(t, exch, "NewSupportedExchangeByName must return an exchange for %s", name)
	}

	for _, name := range []string{"", "Bitmex"} {
		_, err := NewSupportedExchangeByName(name)
		assert.ErrorIsf(t, err, ErrExchangeNotFound, "NewSupportedExchangeByName should reject %q", name)
	}
}

func TestNewExchangeByNameWithDefaults(t *testing.T) {
	t.Parallel()

	t.Run("unknown exchange name", func(t *testing.T) {
		t.Parallel()
		_, err := NewExchangeByNameWithDefaults(t.Context(), "moarunlikelymeow")
		assert.ErrorIs(t, err, ErrExchangeNotFound, "NewExchangeByNameWithDefaults should error for an unknown exchange name")
	})

	// TestGetDefaultConfigurations builds every exchange's default config in mock runs, so one live exchange covers this helper
	t.Run("live default config", func(t *testing.T) {
		t.Parallel()
		if livetest.Mock {
			t.Skip("NewExchangeByNameWithDefaults downloads the exchange's pairs; build with the mock_test_off tag to run it")
		}
		exch, err := NewExchangeByNameWithDefaults(t.Context(), "bitstamp")
		require.NoError(t, err, "NewExchangeByNameWithDefaults must not error")
		assert.Equal(t, "bitstamp", strings.ToLower(exch.GetName()), "NewExchangeByNameWithDefaults should return the named exchange")
		assert.True(t, exch.IsEnabled(), "NewExchangeByNameWithDefaults should set up the exchange from its enabled default config")
	})
}

func TestResolvePPROFListenAddress(t *testing.T) {
	t.Parallel()

	assert.Equal(t, defaultPPROFListenAddress, resolvePPROFListenAddress(""), "Empty listen address should default to localhost:8085")
	assert.Equal(t, "127.0.0.1:0", resolvePPROFListenAddress("127.0.0.1:0"), "Explicit listen address should be preserved")
}

func TestStartPPROF(t *testing.T) {
	t.Parallel()
	assert.NoError(t, StartPPROF(t.Context(), &config.Profiler{Enabled: false}), "StartPPROF with a disabled config should not error")
	listenAddr := network.ReserveAddress(t, "127.0.0.1", network.EnginePorts)

	pprofConfig := &config.Profiler{
		Enabled:              true,
		ListenAddress:        listenAddr,
		MutexProfileFraction: 1,
		BlockProfileRate:     1,
	}
	require.NoError(t, StartPPROF(t.Context(), pprofConfig), "StartPPROF with a valid config must not error")
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+listenAddr+"/debug/pprof/mutex", http.NoBody)
	require.NoError(t, err, "NewRequestWithContext must not error")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err, "Do must not error")
	require.Equal(t, http.StatusOK, resp.StatusCode, "Get response status must be OK")
	resp.Body.Close()
	assert.Error(t, StartPPROF(t.Context(), pprofConfig), "StartPPROF with a valid config on already used port should error")
}

func TestGetAllActiveTickers(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	pair := currency.NewBTCUSD()
	b := newFakeExchange(t, em, map[asset.Item]currency.Pairs{asset.Spot: {pair}, asset.Margin: {pair}})
	for _, a := range []asset.Item{asset.Spot, asset.Margin} {
		err := ticker.ProcessTicker(&ticker.Price{ExchangeName: b.Name, Pair: pair, AssetType: a, Last: 1, LastUpdated: time.Now()})
		require.NoErrorf(t, err, "ProcessTicker must not error for %s", a)
	}
	got := (&Engine{ExchangeManager: em}).GetAllActiveTickers()
	require.Len(t, got, 1, "GetAllActiveTickers must return one entry per exchange")
	assert.Equal(t, b.Name, got[0].ExchangeName, "entry should name the exchange")
	assert.Len(t, got[0].ExchangeValues, 2, "entry should hold a ticker for each enabled asset")
}
