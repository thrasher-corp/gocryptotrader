package engine

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/common"
	"github.com/thrasher-corp/gocryptotrader/backtester/config"
	"github.com/thrasher-corp/gocryptotrader/backtester/data"
	"github.com/thrasher-corp/gocryptotrader/backtester/data/kline"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/eventholder"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/exchange"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/holdings"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/risk"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/size"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/statistics"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/strategies"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/strategies/base"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/strategies/binancecashandcarry"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/strategies/dollarcostaverage"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/event"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/fill"
	evkline "github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/kline"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/order"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/signal"
	"github.com/thrasher-corp/gocryptotrader/backtester/funding"
	"github.com/thrasher-corp/gocryptotrader/backtester/report"
	gctcommon "github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/database/drivers"
	"github.com/thrasher-corp/gocryptotrader/database/repository"
	exchangeDB "github.com/thrasher-corp/gocryptotrader/database/repository/exchange"
	"github.com/thrasher-corp/gocryptotrader/engine"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	gctexchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/binance"
	"github.com/thrasher-corp/gocryptotrader/exchanges/binanceus"
	gctkline "github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/okx"
	gctorder "github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/livetest"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
	"github.com/thrasher-corp/goose"
)

const testExchange = "binanceus"

var leet = decimal.NewFromInt(1337)

func TestMain(m *testing.M) {
	if livetest.Mock {
		newExchangeManager = func() *engine.ExchangeManager {
			em := engine.NewExchangeManager()
			em.Builder = testexch.OfflineBuilder{New: engine.NewSupportedExchangeByName}
			return em
		}
	}
	os.Exit(m.Run())
}

func TestSetupFromConfig(t *testing.T) {
	t.Parallel()
	bt, err := NewBacktester()
	require.NoError(t, err)

	err = bt.SetupFromConfig(t.Context(), nil, "", "", false)
	assert.ErrorIs(t, err, errNilConfig)

	cfg := &config.Config{}
	err = bt.SetupFromConfig(t.Context(), cfg, "", "", false)
	assert.ErrorIs(t, err, gctkline.ErrInvalidInterval)

	cfg.DataSettings.Interval = gctkline.OneMonth
	err = bt.SetupFromConfig(t.Context(), cfg, "", "", false)
	assert.ErrorIs(t, err, base.ErrStrategyNotFound)

	const testExchange = "okx"
	require.NoError(t, bt.exchangeManager.Add(newMockOKX(t)), "adding the mock OKX exchange must not error")

	cfg.CurrencySettings = []config.CurrencySettings{
		{
			ExchangeName: testExchange,
			Base:         currency.BTC,
			Quote:        currency.USDT,
			Asset:        asset.Spot,
		},
	}
	err = bt.SetupFromConfig(t.Context(), cfg, "", "", false)
	assert.ErrorIs(t, err, base.ErrStrategyNotFound)

	cfg.StrategySettings = config.StrategySettings{
		Name: dollarcostaverage.Name,
		CustomSettings: map[string]any{
			"hello": "moto",
		},
	}
	cfg.DataSettings.APIData = &config.APIData{}

	err = bt.SetupFromConfig(t.Context(), cfg, "", "", false)
	if err != nil && !strings.Contains(err.Error(), "unrecognised dataType") {
		t.Error(err)
	}
	cfg.DataSettings.DataType = common.CandleStr
	err = bt.SetupFromConfig(t.Context(), cfg, "", "", false)
	assert.ErrorIs(t, err, gctcommon.ErrDateUnset)

	cfg.DataSettings.Interval = gctkline.OneMin
	cfg.CurrencySettings[0].MakerFee = &decimal.Zero
	cfg.CurrencySettings[0].TakerFee = &decimal.Zero
	err = bt.SetupFromConfig(t.Context(), cfg, "", "", false)
	assert.ErrorIs(t, err, gctcommon.ErrDateUnset)
	assert.False(t, bt.orderManager.IsRunning(), "SetupFromConfig should leave no order manager running after it fails")

	cfg.DataSettings.APIData.StartDate = time.Date(2026, time.September, 1, 0, 0, 0, 0, time.UTC)
	cfg.DataSettings.APIData.EndDate = cfg.DataSettings.APIData.StartDate.Add(gctkline.OneMin.Duration() * 5)
	cfg.DataSettings.APIData.InclusiveEndDate = true
	err = bt.SetupFromConfig(t.Context(), cfg, "", "", false)
	assert.ErrorIs(t, err, holdings.ErrInitialFundsZero)
	assert.False(t, bt.orderManager.IsRunning(), "SetupFromConfig should leave no order manager running after it fails")

	cfg.FundingSettings.UseExchangeLevelFunding = true
	cfg.FundingSettings.ExchangeLevelFunding = []config.ExchangeLevelFunding{
		{
			ExchangeName: testExchange,
			Asset:        asset.Spot,
			Currency:     currency.USDT,
			InitialFunds: leet,
			TransferFee:  leet,
		},
	}
	err = bt.SetupFromConfig(t.Context(), cfg, "", "", false)
	assert.NoError(t, err)
	assert.True(t, bt.orderManager.IsRunning(), "SetupFromConfig should start the order manager once it succeeds")

	// newCSVTask returns a backtester holding its own mock OKX exchange and a strategy config for one pair whose
	// candles come from a CSV file, so setup sends no requests
	newCSVTask := func(t *testing.T, a asset.Item, cp currency.Pair) (*BackTest, *config.Config) {
		t.Helper()
		task, err := NewBacktester()
		require.NoError(t, err, "NewBacktester must not error")
		require.NoError(t, task.exchangeManager.Add(newMockOKX(t)), "adding the mock OKX exchange must not error")
		t.Cleanup(func() {
			if task.orderManager != nil && task.orderManager.IsRunning() {
				assert.NoError(t, task.orderManager.Stop(), "order manager Stop should not error")
			}
		})
		csvPath := filepath.Join(t.TempDir(), "candles.csv")
		require.NoError(t, os.WriteFile(csvPath, []byte("1609459200,1,10,10,10,10\n1609459260,1,10,10,10,10\n"), 0o600), "writing the candles must not error")
		return task, &config.Config{
			DataSettings: config.DataSettings{
				Interval: gctkline.OneMin,
				DataType: common.CandleStr,
				CSVData:  &config.CSVData{FullPath: csvPath},
			},
			StrategySettings: config.StrategySettings{Name: dollarcostaverage.Name, DisableUSDTracking: true},
			CurrencySettings: []config.CurrencySettings{{
				ExchangeName: testExchange,
				Asset:        a,
				Base:         cp.Base,
				Quote:        cp.Quote,
				MakerFee:     &decimal.Zero,
				TakerFee:     &decimal.Zero,
				SpotDetails:  &config.SpotDetails{InitialQuoteFunds: &leet},
			}},
		}
	}

	t.Run("a strategy pair the exchange doesn't list matches after setup", func(t *testing.T) {
		t.Parallel()
		cp := currency.NewPair(currency.NewCode("GCTTEST"), currency.USDT)
		task, cfg := newCSVTask(t, asset.Spot, cp)
		require.NoError(t, task.SetupFromConfig(t.Context(), cfg, "", "", false), "SetupFromConfig must not error")
		exch, err := task.exchangeManager.GetExchangeByName(testExchange)
		require.NoError(t, err, "GetExchangeByName must not error")
		enabled, err := exch.GetEnabledPairs(asset.Spot)
		require.NoError(t, err, "GetEnabledPairs must not error")
		assert.True(t, enabled.Contains(cp, true), "SetupFromConfig should enable the strategy's pair")
		matched, err := exch.MatchSymbolWithAvailablePairs("GCTTEST-USDT", asset.Spot, true)
		require.NoError(t, err, "SetupFromConfig must leave the strategy's pair matchable")
		assert.Equal(t, "GCTTEST-USDT", matched.String(), "the strategy's pair should match in the exchange's format")
	})

	t.Run("USD tracking enables each tracking pair", func(t *testing.T) {
		t.Parallel()
		task, cfg := newCSVTask(t, asset.Spot, currency.NewPair(currency.ETH, currency.BTC))
		cfg.StrategySettings.DisableUSDTracking = false
		exch, err := task.exchangeManager.GetExchangeByName(testExchange)
		require.NoError(t, err, "GetExchangeByName must not error")
		ethusdt := currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)
		btcusdt := currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter)
		pm := &exch.GetBase().CurrencyPairs
		require.NoError(t, pm.StorePairs(asset.Spot, currency.Pairs{ethusdt, btcusdt}, false), "StorePairs must not error for available pairs")
		require.NoError(t, pm.StorePairs(asset.Spot, currency.Pairs{btcusdt}, true), "StorePairs must not error for enabled pairs")
		require.NoError(t, task.SetupFromConfig(t.Context(), cfg, "", "", false), "SetupFromConfig must not error")
		enabled, err := exch.GetEnabledPairs(asset.Spot)
		require.NoError(t, err, "GetEnabledPairs must not error")
		for _, cp := range []currency.Pair{ethusdt, btcusdt} {
			assert.Truef(t, enabled.Contains(cp, true), "SetupFromConfig should enable tracking pair %s", cp)
		}
	})

	t.Run("a strategy asset the exchange doesn't support", func(t *testing.T) {
		t.Parallel()
		task, cfg := newCSVTask(t, asset.Binary, currency.NewBTCUSDT())
		assert.ErrorIs(t, task.SetupFromConfig(t.Context(), cfg, "", "", false), asset.ErrNotSupported, "SetupFromConfig should refuse an asset the exchange doesn't support")
	})

	t.Run("cancelled context stops fee lookup", func(t *testing.T) {
		t.Parallel()
		task, err := NewBacktester()
		require.NoError(t, err, "NewBacktester must not error")
		exch := &cancelFeeExchange{Exchange: newMockOKX(t)}
		require.NoError(t, task.exchangeManager.Add(exch), "adding the mock OKX exchange must not error")
		t.Cleanup(func() {
			if task.orderManager != nil && task.orderManager.IsRunning() {
				assert.NoError(t, task.orderManager.Stop(), "order manager Stop should not error")
			}
		})
		csvPath := filepath.Join(t.TempDir(), "candles.csv")
		require.NoError(t, os.WriteFile(csvPath, []byte("1609459200,1,10,10,10,10\n1609459260,1,10,10,10,10\n"), 0o600), "writing candles must not error")

		cfg := &config.Config{
			DataSettings: config.DataSettings{
				Interval: gctkline.OneMin,
				DataType: common.CandleStr,
				CSVData:  &config.CSVData{FullPath: csvPath},
			},
			StrategySettings: config.StrategySettings{Name: dollarcostaverage.Name, DisableUSDTracking: true},
			CurrencySettings: []config.CurrencySettings{{
				ExchangeName: exch.GetName(),
				Asset:        asset.Spot,
				Base:         currency.BTC,
				Quote:        currency.USDT,
				SpotDetails:  &config.SpotDetails{InitialQuoteFunds: &leet},
			}},
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err = task.SetupFromConfig(ctx, cfg, "", "", false)
		assert.ErrorIs(t, err, context.Canceled, "SetupFromConfig should propagate cancelled context from fee retrieval")
		assert.False(t, task.orderManager.IsRunning(), "SetupFromConfig should leave no order manager running after cancellation")
	})

	t.Run("cancelled context stops the pair refresh", func(t *testing.T) {
		t.Parallel()
		_, cfg := newCSVTask(t, asset.Spot, currency.NewBTCUSDT())
		// A task without the mock OKX builds the exchange, so setup refreshes its pairs first
		task, err := NewBacktester()
		require.NoError(t, err, "NewBacktester must not error")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		assert.ErrorIs(t, task.SetupFromConfig(ctx, cfg, "", "", false), context.Canceled, "SetupFromConfig should propagate cancelled context from the pair refresh")
		assert.False(t, task.orderManager.IsRunning(), "SetupFromConfig should leave no order manager running after cancellation")
	})

	t.Run("cancelled context stops setup's API data loading", func(t *testing.T) {
		t.Parallel()
		task, cfg := newCSVTask(t, asset.Spot, currency.NewBTCUSDT())
		start := time.Date(2026, time.September, 1, 0, 0, 0, 0, time.UTC)
		cfg.DataSettings.CSVData = nil
		cfg.DataSettings.APIData = &config.APIData{StartDate: start, EndDate: start.Add(gctkline.OneMin.Duration() * 5)}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		assert.ErrorIs(t, task.SetupFromConfig(ctx, cfg, "", "", false), context.Canceled, "SetupFromConfig should propagate cancelled context from API data loading")
		assert.False(t, task.orderManager.IsRunning(), "SetupFromConfig should leave no order manager running after cancellation")
	})

	t.Run("a PostgreSQL task's setup does not switch the driver under a SQLite load", func(t *testing.T) {
		t.Parallel()
		cp := currency.NewBTCUSDT()
		start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		dbConfig := database.Config{
			Enabled:  true,
			Driver:   database.DBSQLite3,
			Database: "setup.db",
		}
		dataPath := t.TempDir()
		seedCandleDatabase(t, dataPath, &dbConfig, cp, start, gctkline.OneHour)
		exch, err := newExchangeManager().NewExchangeByName("binanceus")
		require.NoError(t, err, "NewExchangeByName must not error")
		exch.SetDefaults()

		postgresTask := &config.Config{DataSettings: config.DataSettings{
			Interval:     gctkline.OneHour,
			DatabaseData: &config.DatabaseData{Config: database.Config{Enabled: true, Driver: database.DBPostgreSQL}},
		}}
		loadsDone := make(chan struct{})
		setupsDone := make(chan struct{})
		go func() {
			defer close(setupsDone)
			for {
				select {
				case <-loadsDone:
					return
				default:
				}
				task, err := NewBacktester()
				if !assert.NoError(t, err, "NewBacktester should not error") {
					return
				}
				// The task stops for want of a strategy, after setting up its database manager
				assert.ErrorIs(t, task.SetupFromConfig(t.Context(), postgresTask, "", "", false), base.ErrStrategyNotFound, "SetupFromConfig should fail for want of a strategy")
				assert.NotNil(t, task.databaseManager, "SetupFromConfig should set up the task's database manager")
				assert.False(t, task.orderManager.IsRunning(), "SetupFromConfig should leave no order manager running after it fails")
			}
		}()
		t.Cleanup(func() {
			close(loadsDone)
			select {
			case <-setupsDone:
			case <-time.After(time.Minute):
				assert.Fail(t, "PostgreSQL task setups should stop")
			}
		})

		loadErrs := make(chan []error, 1)
		go func() {
			var errs []error
			for range 200 {
				loader := &BackTest{Reports: &report.Data{}, shutdown: make(chan struct{})}
				var err error
				if loader.databaseManager, err = engine.SetupDatabaseConnectionManager(&dbConfig); err == nil {
					_, err = loader.loadData(t.Context(), &config.Config{DataSettings: config.DataSettings{
						DataType: common.CandleStr,
						Interval: gctkline.OneHour,
						DatabaseData: &config.DatabaseData{
							Config:    dbConfig,
							StartDate: start,
							EndDate:   start.Add(time.Hour),
							Path:      dataPath,
						},
					}}, exch, cp, asset.Spot, false)
				}
				if err != nil {
					errs = append(errs, err)
				}
			}
			loadErrs <- errs
		}()
		select {
		case errs := <-loadErrs:
			assert.Empty(t, errs, "SQLite loads should not query with the PostgreSQL task's driver")
		case <-time.After(time.Minute):
			require.FailNow(t, "SQLite loads must finish beside the PostgreSQL task's setups")
		}
	})
}

// newMockOKX returns an OKX exchange whose REST requests reach a local server, so that a test does not
// depend on the network or on OKX still listing a pair. It is built from OKX's standard config rather
// than testdata/configtest.json, which cmd/exchange_template's test rewrites while other packages'
// tests run. The server answers candle requests with OKX's BTC-USDT candles, one-minute ones from
// 2026-09-01 00:00 to 00:06 UTC or monthly ones from May to August 2026; the exchange drops those outside
// the requested range.
func newMockOKX(t *testing.T) *okx.Exchange {
	t.Helper()
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v5/market/history-candles", r.URL.Path, "the request path should be candle history")
		assert.Equal(t, "BTC-USDT", r.URL.Query().Get("instId"), "instId should be the configured pair")
		candles, ok := map[string]string{
			"1m": `
			["1788221160000","78676.7","78676.7","78618.7","78618.7","2.7867378","219156.404915931","219156.404915931","1"],
			["1788221100000","78645","78690.5","78645","78677.4","2.76639104","217637.28375909","217637.28375909","1"],
			["1788221040000","78628.9","78645.8","78615.1","78645.8","0.3852116","30290.504560427","30290.504560427","1"],
			["1788220980000","78602.5","78633.9","78601.7","78630.1","2.9811496","234361.292366974","234361.292366974","1"],
			["1788220920000","78584.1","78603.5","78572.4","78602.5","1.33334246","104796.487666947","104796.487666947","1"],
			["1788220860000","78560.1","78584.5","78560.1","78584.5","0.53752658","42233.722015053","42233.722015053","1"],
			["1788220800000","78582.2","78582.2","78552.9","78560.1","4.17043622","327637.068724681","327637.068724681","1"]`,
			"1Mutc": `
			["1785542400000","62891.1","81499.9","62268.5","78582.1","168823.0895314","12043040602.82913392","12043040602.82913392","1"],
			["1782864000000","58628.1","66955","57809.4","62891.1","210632.36297454","13348516027.8567223","13348516027.8567223","1"],
			["1780272000000","73681.7","74097.6","58110","58628","299316.36205999","18849647630.96344809","18849647630.96344809","1"],
			["1777593600000","76344.9","82842","72508","73681.6","188385.56283907","14704450792.50361219","14704450792.50361219","1"]`,
		}[r.URL.Query().Get("bar")]
		assert.True(t, ok, "bar should be one minute or one month")
		_, err := w.Write([]byte(`{"code":"0","msg":"","data":[` + candles + `]}`))
		assert.NoError(t, err, "writing the candles response should not error")
	}))
	ex := new(okx.Exchange)
	ex.SetDefaults()
	cfg, err := ex.GetStandardConfig()
	require.NoError(t, err, "GetStandardConfig must not error")
	require.NoError(t, ex.Setup(cfg), "Setup must not error")
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(gctexchange.RestSpot.String(), server.URL+"/api/v5/"), "SetRunningURL must not error")
	return ex
}

func TestLoadDataAPI(t *testing.T) {
	t.Parallel()
	bt := BackTest{
		Reports: &report.Data{},
	}
	cp := currency.NewBTCUSDT()
	cfg := &config.Config{
		CurrencySettings: []config.CurrencySettings{
			{
				ExchangeName: testExchange,
				Asset:        asset.Spot,
				Base:         cp.Base,
				Quote:        cp.Quote,
				SpotDetails: &config.SpotDetails{
					InitialQuoteFunds: &leet,
				},
			},
		},
		DataSettings: config.DataSettings{
			DataType: common.CandleStr,
			Interval: gctkline.OneMin,
			APIData: &config.APIData{
				StartDate: time.Now().Truncate(gctkline.OneMin.Duration()).Add(-time.Minute * 5),
				EndDate:   time.Now().Truncate(gctkline.OneMin.Duration()),
			},
		},
		StrategySettings: config.StrategySettings{
			Name: dollarcostaverage.Name,
			CustomSettings: map[string]any{
				"hello": "moto",
			},
		},
	}
	em := newExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Uppercase: true},
		RequestFormat: &currency.PairFormat{Uppercase: true},
	}

	_, err = bt.loadData(t.Context(), cfg, exch, cp, asset.Spot, false)
	if err != nil {
		t.Error(err)
	}

	mockExch := newMockOKX(t)
	mockPair := currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter)
	mockExch.GetBase().CurrencyPairs.Pairs = map[asset.Item]*currency.PairStore{
		asset.Spot: {
			Available:     currency.Pairs{mockPair},
			Enabled:       currency.Pairs{mockPair},
			AssetEnabled:  true,
			ConfigFormat:  &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter},
			RequestFormat: &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter},
		},
	}
	apiConfig := func(interval gctkline.Interval, start, end time.Time, inclusive bool) *config.Config {
		return &config.Config{DataSettings: config.DataSettings{
			Interval: interval,
			DataType: common.CandleStr,
			APIData:  &config.APIData{StartDate: start, EndDate: end, InclusiveEndDate: inclusive},
		}}
	}
	start := time.Date(2026, time.September, 1, 0, 0, 0, 0, time.UTC)
	mockCfg := apiConfig(gctkline.OneMin, start, start.Add(2*time.Minute), true)
	month := func(m time.Month, zone *time.Location) time.Time { return time.Date(2026, m, 1, 0, 0, 0, 0, zone) }
	sydney := time.FixedZone("AEST", 10*60*60)
	for _, tc := range []struct {
		name string
		cfg  *config.Config
		want []time.Time
	}{
		{name: "an inclusive end date gives every pair the same candles", cfg: mockCfg, want: []time.Time{start, start.Add(time.Minute), start.Add(2 * time.Minute)}},
		{name: "the end date's candle is left out", cfg: apiConfig(gctkline.OneMin, start, start.Add(2*time.Minute), false), want: []time.Time{start, start.Add(time.Minute)}},
		{name: "months dated in Sydney", cfg: apiConfig(gctkline.OneMonth, month(6, sydney), month(8, sydney), false), want: []time.Time{month(6, time.UTC), month(7, time.UTC)}},
		{name: "months dated in Sydney include the end date's candle", cfg: apiConfig(gctkline.OneMonth, month(6, sydney), month(8, sydney), true), want: []time.Time{month(6, time.UTC), month(7, time.UTC), month(8, time.UTC)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for range 2 {
				bt := BackTest{Reports: &report.Data{}}
				resp, err := bt.loadData(t.Context(), tc.cfg, mockExch, mockPair, asset.Spot, false)
				require.NoError(t, err, "loadData must not error")
				checkLoadedCandles(t, resp, tc.want)
			}
		})
	}

	t.Run("cancelled context stops API data loading", func(t *testing.T) {
		t.Parallel()
		bt := BackTest{Reports: &report.Data{}}
		// A cancelled request can panic if it overlaps a new exchange's first request, so this case has its own exchange
		exch := newMockOKX(t)
		exch.GetBase().CurrencyPairs.Pairs = mockExch.GetBase().CurrencyPairs.Pairs
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := bt.loadData(ctx, mockCfg, exch, mockPair, asset.Spot, false)
		assert.ErrorIs(t, err, context.Canceled, "loadData should propagate cancelled context from API data loading")
	})
}

func TestLoadDataCSV(t *testing.T) {
	t.Parallel()
	bt := BackTest{
		Reports: &report.Data{},
	}
	cp := currency.NewBTCUSDT()
	cfg := &config.Config{
		CurrencySettings: []config.CurrencySettings{
			{
				ExchangeName: testExchange,
				Asset:        asset.Spot,
				Base:         cp.Base,
				Quote:        cp.Quote,
				SpotDetails: &config.SpotDetails{
					InitialQuoteFunds: &leet,
				},
				MakerFee: &decimal.Zero,
				TakerFee: &decimal.Zero,
			},
		},
		DataSettings: config.DataSettings{
			DataType: common.CandleStr,
			Interval: gctkline.OneMin,
			CSVData: &config.CSVData{
				FullPath: "test",
			},
		},
		StrategySettings: config.StrategySettings{
			Name: dollarcostaverage.Name,
			CustomSettings: map[string]any{
				"hello": "moto",
			},
		},
	}
	em := engine.ExchangeManager{}
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Uppercase: true},
		RequestFormat: &currency.PairFormat{Uppercase: true},
	}
	_, err = bt.loadData(t.Context(), cfg, exch, cp, asset.Spot, false)
	if err != nil &&
		!strings.Contains(err.Error(), "The system cannot find the file specified.") &&
		!strings.Contains(err.Error(), "no such file or directory") {
		t.Error(err)
	}

	t.Run("a calendar candle's range ends with its month", func(t *testing.T) {
		t.Parallel()
		january := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
		path := filepath.Join(t.TempDir(), "months.csv")
		candles := fmt.Appendf(nil, "%d,1,1,1,1,1\n%d,1,1,1,1,1\n", january.AddDate(0, -1, 0).Unix(), january.Unix())
		require.NoError(t, os.WriteFile(path, candles, 0o600), "WriteFile must not error")
		bt := BackTest{Reports: &report.Data{}}
		resp, err := bt.loadData(t.Context(), &config.Config{DataSettings: config.DataSettings{
			DataType: common.CandleStr,
			Interval: gctkline.OneMonth,
			CSVData:  &config.CSVData{FullPath: path},
		}}, exch, cp, asset.Spot, false)
		require.NoError(t, err, "loadData must not error")
		assert.Equal(t, january.AddDate(0, 1, 0), resp.RangeHolder.End.Time, "the range should end when January does")
		assert.True(t, resp.RangeHolder.HasDataAtDate(january), "the range should hold January's candle")
	})
}

func TestLoadDataDatabase(t *testing.T) {
	t.Parallel()
	bt := BackTest{
		Reports:  &report.Data{},
		shutdown: make(chan struct{}),
	}
	cp := currency.NewBTCUSDT()
	cfg := &config.Config{
		CurrencySettings: []config.CurrencySettings{
			{
				ExchangeName: testExchange,
				Asset:        asset.Spot,
				Base:         cp.Base,
				Quote:        cp.Quote,
				SpotDetails: &config.SpotDetails{
					InitialQuoteFunds: &leet,
				},
				MakerFee: &decimal.Zero,
				TakerFee: &decimal.Zero,
			},
		},
		DataSettings: config.DataSettings{
			DataType: common.CandleStr,
			Interval: gctkline.OneMin,
			DatabaseData: &config.DatabaseData{
				Config: database.Config{
					Enabled: true,
					Driver:  "sqlite3",
					ConnectionDetails: drivers.ConnectionDetails{
						Database: "gocryptotrader.db",
					},
				},
				StartDate:        time.Now().Add(-time.Minute),
				EndDate:          time.Now(),
				InclusiveEndDate: true,
			},
		},
		StrategySettings: config.StrategySettings{
			Name: dollarcostaverage.Name,
			CustomSettings: map[string]any{
				"hello": "moto",
			},
		},
	}
	em := engine.ExchangeManager{}
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Uppercase: true},
		RequestFormat: &currency.PairFormat{Uppercase: true},
	}
	bt.databaseManager, err = engine.SetupDatabaseConnectionManager(&cfg.DataSettings.DatabaseData.Config)
	if err != nil {
		t.Fatal(err)
	}
	_, err = bt.loadData(t.Context(), cfg, exch, cp, asset.Spot, false)
	if err != nil && !strings.Contains(err.Error(), "unable to retrieve data from GoCryptoTrader database") {
		t.Error(err)
	}

	dbConfig := database.Config{Enabled: true, Driver: database.DBSQLite3, Database: "dates.db"}
	dataPath := t.TempDir()
	seedCandleDatabase(t, dataPath, &dbConfig, cp, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), gctkline.OneHour, gctkline.OneDay, gctkline.OneWeek, gctkline.OneMonth)
	at := func(month time.Month, day, hour int) time.Time {
		return time.Date(2024, month, day, hour, 0, 0, 0, time.UTC)
	}
	sydney := time.FixedZone("AEDT", 11*60*60)
	for _, tc := range []struct {
		name      string
		dataType  string
		interval  gctkline.Interval
		start     time.Time
		end       time.Time
		inclusive bool
		want      []time.Time
		volume    float64
		wantErr   string
		err       error
	}{
		{name: "dates within one month", interval: gctkline.OneMonth, start: at(3, 1, 0), end: at(3, 20, 0), err: gctcommon.ErrStartEqualsEnd},
		{name: "days before the first one saved", interval: gctkline.OneDay, start: time.Date(2023, 12, 28, 0, 0, 0, 0, time.UTC), end: at(1, 1, 0), wantErr: "could not retrieve database candle data for binanceus spot BTCUSDT"},
		{name: "hours leave out the end date's candle", interval: gctkline.OneHour, start: at(1, 1, 2), end: at(1, 1, 5), want: []time.Time{at(1, 1, 2), at(1, 1, 3), at(1, 1, 4)}},
		{name: "hours include the end date's candle", interval: gctkline.OneHour, start: at(1, 1, 2), end: at(1, 1, 4), inclusive: true, want: []time.Time{at(1, 1, 2), at(1, 1, 3), at(1, 1, 4)}},
		{name: "days start mid-morning", interval: gctkline.OneDay, start: at(1, 3, 10), end: at(1, 6, 0), want: []time.Time{at(1, 3, 0), at(1, 4, 0), at(1, 5, 0)}},
		{name: "weeks start on a Wednesday", interval: gctkline.OneWeek, start: at(1, 17, 0), end: at(2, 5, 0), want: []time.Time{at(1, 15, 0), at(1, 22, 0), at(1, 29, 0)}},
		{name: "months start on the 15th", interval: gctkline.OneMonth, start: at(3, 15, 0), end: at(6, 1, 0), want: []time.Time{at(3, 1, 0), at(4, 1, 0), at(5, 1, 0)}},
		{name: "months include the end date's candle", interval: gctkline.OneMonth, start: at(3, 1, 0), end: at(5, 1, 0), inclusive: true, want: []time.Time{at(3, 1, 0), at(4, 1, 0), at(5, 1, 0)}},
		{name: "months dated in Sydney", interval: gctkline.OneMonth, start: time.Date(2024, 2, 1, 0, 0, 0, 0, sydney), end: time.Date(2024, 3, 1, 0, 0, 0, 0, sydney), want: []time.Time{at(2, 1, 0)}},
		{name: "months dated in Sydney include the end date's candle", interval: gctkline.OneMonth, start: time.Date(2024, 2, 1, 0, 0, 0, 0, sydney), end: time.Date(2024, 3, 1, 0, 0, 0, 0, sydney), inclusive: true, want: []time.Time{at(2, 1, 0), at(3, 1, 0)}},
		{name: "months built from trades", dataType: common.TradeStr, interval: gctkline.OneMonth, start: at(2, 1, 0), end: at(4, 1, 0), want: []time.Time{at(2, 1, 0), at(3, 1, 0)}, volume: 2},
		{name: "months built from trades include the end date's candle", dataType: common.TradeStr, interval: gctkline.OneMonth, start: at(2, 1, 0), end: at(3, 1, 0), inclusive: true, want: []time.Time{at(2, 1, 0), at(3, 1, 0)}, volume: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &config.Config{DataSettings: config.DataSettings{
				DataType: cmp.Or(tc.dataType, common.CandleStr),
				Interval: tc.interval,
				DatabaseData: &config.DatabaseData{
					Config:           dbConfig,
					StartDate:        tc.start,
					EndDate:          tc.end,
					InclusiveEndDate: tc.inclusive,
					Path:             dataPath,
				},
			}}
			// A run loads each of its pairs with the same config
			for range 2 {
				bt := BackTest{Reports: &report.Data{}, shutdown: make(chan struct{})}
				var err error
				bt.databaseManager, err = engine.SetupDatabaseConnectionManager(&dbConfig)
				require.NoError(t, err, "SetupDatabaseConnectionManager must not error")
				resp, err := bt.loadData(t.Context(), cfg, exch, cp, asset.Spot, false)
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, "loadData should keep the error from the dates")
					continue
				}
				if tc.wantErr != "" {
					assert.ErrorContains(t, err, tc.wantErr, "loadData should say which pair has no candles")
					continue
				}
				require.NoError(t, err, "loadData must not error")
				checkLoadedCandles(t, resp, tc.want)
				for i := range resp.Item.Candles {
					assert.Equal(t, cmp.Or(tc.volume, 1), resp.Item.Candles[i].Volume, "each candle should have its whole volume")
				}
			}
		})
	}
}

func TestLoadDataDatabaseConcurrently(t *testing.T) {
	t.Parallel()
	cp := currency.NewBTCUSDT()
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	dbConfig := database.Config{
		Enabled:  true,
		Driver:   database.DBSQLite3,
		Database: "concurrent.db",
	}
	dataPath := t.TempDir()
	seedCandleDatabase(t, dataPath, &dbConfig, cp, start, gctkline.OneHour)

	em := newExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err, "NewExchangeByName must not error")
	exch.SetDefaults()

	loads := make(chan error, 16)
	var wg sync.WaitGroup
	for range cap(loads) {
		wg.Go(func() {
			bt := &BackTest{Reports: &report.Data{}, shutdown: make(chan struct{})}
			var err error
			if bt.databaseManager, err = engine.SetupDatabaseConnectionManager(&dbConfig); err != nil {
				loads <- err
				return
			}
			cfg := &config.Config{
				DataSettings: config.DataSettings{
					DataType: common.CandleStr,
					Interval: gctkline.OneHour,
					DatabaseData: &config.DatabaseData{
						Config:    dbConfig,
						StartDate: start,
						EndDate:   start.Add(time.Hour),
						Path:      dataPath,
					},
				},
			}
			_, err = bt.loadData(t.Context(), cfg, exch, cp, asset.Spot, false)
			loads <- err
		})
	}
	loadsFinished := make(chan struct{})
	go func() {
		wg.Wait()
		close(loadsFinished)
	}()
	select {
	case <-loadsFinished:
	case <-time.After(time.Minute):
		require.FailNow(t, "concurrent database loads must finish")
	}
	close(loads)
	for err := range loads {
		assert.NoError(t, err, "concurrent database loads should not interfere")
	}
}

func checkLoadedCandles(t *testing.T, d *kline.DataFromKline, starts []time.Time) {
	t.Helper()
	loaded := make([]time.Time, len(d.Item.Candles))
	for i := range d.Item.Candles {
		loaded[i] = d.Item.Candles[i].Time.UTC()
	}
	assert.Equal(t, starts, loaded, "loadData should load the candles the dates cover")
	missing, total := d.RangeHolder.IntervalsWithoutData()
	assert.Zero(t, missing, "no candle in the range should be missing")
	assert.Equal(t, uint64(len(starts)), total, "the range should hold just those candles")
}

// seedCandleDatabase migrates the SQLite database cfg names in dataPath and stores ten candles of each interval from
// start. Months also get trades in their first and last second.
func seedCandleDatabase(t *testing.T, dataPath string, cfg *database.Config, pair currency.Pair, start time.Time, intervals ...gctkline.Interval) {
	t.Helper()
	locked := make(chan struct{})
	go func() {
		databaseLoadMu.Lock()
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(time.Minute):
		require.FailNow(t, "seedCandleDatabase must take the database load mutex within a minute")
	}
	defer databaseLoadMu.Unlock()
	database.DB.DataPath = dataPath
	require.NoError(t, database.DB.SetConfig(cfg), "SetConfig must not error")
	m, err := engine.SetupDatabaseConnectionManager(cfg)
	require.NoError(t, err, "SetupDatabaseConnectionManager must not error")
	require.NoError(t, m.Start(&sync.WaitGroup{}), "Start must not error")
	defer func() { assert.NoError(t, m.Stop(), "Stop should not error") }()
	err = goose.Run("up", database.DB.SQL, repository.GetSQLDialect(), filepath.Join("..", "..", "database", "migrations"), "")
	require.NoError(t, err, "goose.Run must not error")
	require.NoError(t, exchangeDB.InsertMany([]exchangeDB.Details{{Name: testExchange}}), "InsertMany must not error")
	for _, interval := range intervals {
		item := &gctkline.Item{Exchange: testExchange, Pair: pair, Asset: asset.Spot, Interval: interval}
		var trades []trade.Data
		for at := start; len(item.Candles) < 10; at = interval.End(at) {
			item.Candles = append(item.Candles, gctkline.Candle{Time: at, Open: 1, High: 1, Low: 1, Close: 1, Volume: 1})
			if interval == gctkline.OneMonth {
				first := trade.Data{Exchange: testExchange, CurrencyPair: pair, AssetType: asset.Spot, Side: gctorder.Buy, Price: 1, Amount: 1, Timestamp: at}
				last := first
				last.Timestamp = interval.End(at).Add(-time.Second)
				trades = append(trades, first, last)
			}
		}
		_, err = gctkline.StoreInDatabase(item, true)
		require.NoError(t, err, "StoreInDatabase must not error")
		require.NoError(t, trade.SaveTradesToDatabase(trades...), "SaveTradesToDatabase must not error")
	}
}

func TestLoadDataLive(t *testing.T) {
	t.Parallel()
	bt := BackTest{
		Reports:         &fakeReport{},
		Funding:         &funding.FundManager{},
		DataHolder:      &data.HandlerHolder{},
		Statistic:       &fakeStats{},
		exchangeManager: newExchangeManager(),
		shutdown:        make(chan struct{}),
	}

	cp := currency.NewBTCUSDT()
	cfg := &config.Config{
		CurrencySettings: []config.CurrencySettings{
			{
				ExchangeName: testExchange,
				Asset:        asset.Spot,
				Base:         cp.Base,
				Quote:        cp.Quote,
				SpotDetails: &config.SpotDetails{
					InitialQuoteFunds: &leet,
				},
				MakerFee: &decimal.Zero,
				TakerFee: &decimal.Zero,
			},
		},
		DataSettings: config.DataSettings{
			DataType: common.CandleStr,
			Interval: 1234,
			LiveData: &config.LiveData{
				ExchangeCredentials: []config.Credentials{
					{
						Exchange: testExchange,
						Keys: accounts.Credentials{
							Key:             "test",
							Secret:          "test",
							ClientID:        "test",
							PEMKey:          "test",
							SubAccount:      "test",
							OneTimePassword: "test",
						},
					},
				},
				RealOrders: true,
			},
		},
		StrategySettings: config.StrategySettings{
			Name: dollarcostaverage.Name,
			CustomSettings: map[string]any{
				"hello": "moto",
			},
		},
	}
	exch, err := bt.exchangeManager.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	err = bt.SetupLiveDataHandler(0, 0, false, false)
	require.NoError(t, err)

	err = bt.LiveDataHandler.Start()
	assert.NoError(t, err)

	b := exch.GetBase()
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Uppercase: true},
		RequestFormat: &currency.PairFormat{Uppercase: true},
	}
	_, err = bt.loadData(t.Context(), cfg, exch, cp, asset.Spot, false)
	assert.ErrorIs(t, err, gctkline.ErrCannotConstructInterval)

	cfg.DataSettings.Interval = gctkline.OneMin
	_, err = bt.loadData(t.Context(), cfg, exch, cp, asset.Spot, false)
	assert.NoError(t, err)

	err = bt.Stop()
	assert.NoError(t, err)
}

func TestReset(t *testing.T) {
	t.Parallel()
	f, err := funding.SetupFundingManager(&engine.ExchangeManager{}, true, false, false)
	assert.NoError(t, err)

	bt := &BackTest{
		shutdown:   make(chan struct{}),
		DataHolder: &data.HandlerHolder{},
		Strategy:   &dollarcostaverage.Strategy{},
		Portfolio:  &portfolio.Portfolio{},
		Exchange:   &exchange.Exchange{},
		Statistic:  &statistics.Statistic{},
		EventQueue: &eventholder.Holder{},
		Reports:    &report.Data{},
		Funding:    f,
	}
	err = bt.Reset()
	assert.NoError(t, err)

	if bt.Funding.IsUsingExchangeLevelFunding() {
		t.Error("expected false")
	}

	bt = nil
	err = bt.Reset()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestFullCycle(t *testing.T) {
	t.Parallel()
	e := testExchange
	cp := currency.NewBTCUSDT()
	a := asset.Spot
	tt := time.Now()

	stats := &statistics.Statistic{}
	stats.ExchangeAssetPairStatistics = make(map[key.ExchangeAssetPair]*statistics.CurrencyPairStatistic)
	port, err := portfolio.Setup(&size.Size{
		BuySide:  exchange.MinMax{},
		SellSide: exchange.MinMax{},
	}, &risk.Risk{}, decimal.Zero)
	assert.NoError(t, err)

	fx := &binance.Exchange{}
	fx.Name = testExchange
	err = port.SetCurrencySettingsMap(&exchange.Settings{Exchange: fx, Asset: a, Pair: cp})
	assert.NoError(t, err)

	f, err := funding.SetupFundingManager(&engine.ExchangeManager{}, false, true, false)
	assert.NoError(t, err)

	b, err := funding.CreateItem(e, a, cp.Base, decimal.Zero, decimal.Zero)
	assert.NoError(t, err)

	quote, err := funding.CreateItem(e, a, cp.Quote, decimal.NewFromInt(1337), decimal.Zero)
	assert.NoError(t, err)

	pair, err := funding.CreatePair(b, quote)
	assert.NoError(t, err)

	err = f.AddPair(pair)
	assert.NoError(t, err)

	bt := BackTest{
		DataHolder:               data.NewHandlerHolder(),
		Strategy:                 &dollarcostaverage.Strategy{},
		Portfolio:                port,
		Exchange:                 &exchange.Exchange{},
		Statistic:                stats,
		EventQueue:               &eventholder.Holder{},
		Reports:                  &report.Data{},
		hasProcessedDataAtOffset: make(map[int64]bool),
		Funding:                  f,
		shutdown:                 make(chan struct{}),
	}
	k := &kline.DataFromKline{
		Item: &gctkline.Item{
			Exchange: e,
			Pair:     cp,
			Asset:    a,
			Interval: gctkline.FifteenMin,
			Candles: []gctkline.Candle{{
				Time:   tt,
				Open:   1337,
				High:   1337,
				Low:    1337,
				Close:  1337,
				Volume: 1337,
			}},
		},
		Base: &data.Base{},
		RangeHolder: &gctkline.IntervalRangeHolder{
			Start: gctkline.CreateIntervalTime(tt),
			End:   gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
			Ranges: []gctkline.IntervalRange{
				{
					Start: gctkline.CreateIntervalTime(tt),
					End:   gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
					Intervals: []gctkline.IntervalData{
						{
							Start:   gctkline.CreateIntervalTime(tt),
							End:     gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
							HasData: true,
						},
					},
				},
			},
		},
	}
	err = k.Load()
	assert.NoError(t, err)

	err = bt.DataHolder.SetDataForCurrency(e, a, cp, k)
	assert.NoError(t, err)

	bt.MetaData.DateLoaded = time.Now()
	err = bt.Run()
	assert.NoError(t, err)
}

func TestStop(t *testing.T) {
	t.Parallel()
	bt := &BackTest{
		shutdown:  make(chan struct{}),
		Statistic: &fakeStats{},
		Reports:   &fakeReport{},
	}
	err := bt.Stop()
	require.NoError(t, err)

	tt := bt.MetaData.DateEnded

	err = bt.Stop()
	assert.ErrorIs(t, err, errAlreadyRan)

	if !tt.Equal(bt.MetaData.DateEnded) {
		t.Errorf("received '%v' expected '%v'", bt.MetaData.DateEnded, tt)
	}

	bt = nil
	err = bt.Stop()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestFullCycleMulti(t *testing.T) {
	t.Parallel()
	e := testExchange
	cp := currency.NewBTCUSDT()
	a := asset.Spot
	tt := time.Now()

	stats := &statistics.Statistic{}
	stats.ExchangeAssetPairStatistics = make(map[key.ExchangeAssetPair]*statistics.CurrencyPairStatistic)

	port, err := portfolio.Setup(&size.Size{
		BuySide:  exchange.MinMax{},
		SellSide: exchange.MinMax{},
	}, &risk.Risk{}, decimal.Zero)
	assert.NoError(t, err)

	err = port.SetCurrencySettingsMap(&exchange.Settings{Exchange: &binance.Exchange{}, Asset: a, Pair: cp})
	assert.NoError(t, err)

	f, err := funding.SetupFundingManager(&engine.ExchangeManager{}, false, true, false)
	assert.NoError(t, err)

	b, err := funding.CreateItem(e, a, cp.Base, decimal.Zero, decimal.Zero)
	assert.NoError(t, err)

	quote, err := funding.CreateItem(e, a, cp.Quote, decimal.NewFromInt(1337), decimal.Zero)
	assert.NoError(t, err)

	pair, err := funding.CreatePair(b, quote)
	assert.NoError(t, err)

	err = f.AddPair(pair)
	assert.NoError(t, err)

	bt := BackTest{
		DataHolder:               &data.HandlerHolder{},
		Portfolio:                port,
		Exchange:                 &exchange.Exchange{},
		Statistic:                stats,
		EventQueue:               &eventholder.Holder{},
		Reports:                  &report.Data{},
		Funding:                  f,
		hasProcessedDataAtOffset: make(map[int64]bool),
		shutdown:                 make(chan struct{}),
	}

	bt.Strategy, err = strategies.LoadStrategyByName(dollarcostaverage.Name, true)
	require.NoError(t, err)

	bt.DataHolder = data.NewHandlerHolder()
	k := &kline.DataFromKline{
		Item: &gctkline.Item{
			Exchange: e,
			Pair:     cp,
			Asset:    a,
			Interval: gctkline.FifteenMin,
			Candles: []gctkline.Candle{{
				Time:   tt,
				Open:   1337,
				High:   1337,
				Low:    1337,
				Close:  1337,
				Volume: 1337,
			}},
		},
		Base: &data.Base{},
		RangeHolder: &gctkline.IntervalRangeHolder{
			Start: gctkline.CreateIntervalTime(tt),
			End:   gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
			Ranges: []gctkline.IntervalRange{
				{
					Start: gctkline.CreateIntervalTime(tt),
					End:   gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
					Intervals: []gctkline.IntervalData{
						{
							Start:   gctkline.CreateIntervalTime(tt),
							End:     gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
							HasData: true,
						},
					},
				},
			},
		},
	}
	err = k.Load()
	assert.NoError(t, err)

	err = bt.DataHolder.SetDataForCurrency(e, a, cp, k)
	assert.NoError(t, err)

	err = bt.Run()
	assert.ErrorIs(t, err, errNotSetup)

	bt.MetaData.DateLoaded = time.Now()
	err = bt.Run()
	assert.NoError(t, err)
}

type portfolioOverride struct {
	Err error
	portfolio.Portfolio
}

func (p *portfolioOverride) CreateLiquidationOrdersForExchange(ev data.Event, _ funding.IFundingManager) ([]order.Event, error) {
	if p.Err != nil {
		return nil, p.Err
	}
	return []order.Event{
		&order.Order{
			Base:      ev.GetBase(),
			ID:        "1",
			Direction: gctorder.Short,
		},
	}, nil
}

func TestTriggerLiquidationsForExchange(t *testing.T) {
	t.Parallel()
	bt := BackTest{
		shutdown: make(chan struct{}),
	}
	err := bt.triggerLiquidationsForExchange(nil, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	cp := currency.NewBTCUSDT()
	a := asset.USDTMarginedFutures
	ev := &evkline.Kline{
		Base: &event.Base{
			Exchange:     testExchange,
			AssetType:    a,
			CurrencyPair: cp,
		},
	}
	err = bt.triggerLiquidationsForExchange(ev, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	bt.Portfolio = &portfolioOverride{}
	pnl := &portfolio.PNLSummary{}
	bt.DataHolder = &data.HandlerHolder{}
	d := &data.Base{}
	err = d.SetStream([]data.Event{&evkline.Kline{
		Base: &event.Base{
			Exchange:     testExchange,
			Time:         time.Now(),
			Interval:     gctkline.OneDay,
			CurrencyPair: cp,
			AssetType:    a,
		},
		Open:   leet,
		Close:  leet,
		Low:    leet,
		High:   leet,
		Volume: leet,
	}})
	assert.NoError(t, err)

	_, err = d.Next()
	assert.NoError(t, err)

	da := &kline.DataFromKline{
		Item: &gctkline.Item{
			Exchange: testExchange,
			Asset:    a,
			Pair:     cp,
		},
		Base:        d,
		RangeHolder: &gctkline.IntervalRangeHolder{},
	}
	bt.Statistic = &statistics.Statistic{}

	bt.EventQueue = &eventholder.Holder{}
	bt.Funding = &funding.FundManager{}
	err = bt.DataHolder.SetDataForCurrency(testExchange, a, cp, da)
	assert.NoError(t, err)

	err = bt.Statistic.SetEventForOffset(ev)
	assert.NoError(t, err, "SetEventForOffset should not error")

	pnl.Exchange = ev.Exchange
	pnl.Asset = ev.AssetType
	pnl.Pair = ev.CurrencyPair
	err = bt.triggerLiquidationsForExchange(ev, pnl)
	assert.NoError(t, err, "triggerLiquidationsForExchange should not error")

	ev2 := bt.EventQueue.NextEvent()
	ev2o, ok := ev2.(order.Event)
	require.True(t, ok, "NextEvent must return an order event")
	assert.Equal(t, gctorder.Short, ev2o.GetDirection())
}

func TestUpdateStatsForDataEvent(t *testing.T) {
	t.Parallel()
	bt := &BackTest{
		Statistic: &fakeStats{},
		Funding:   &funding.FundManager{},
		Portfolio: &fakeFolio{},
		shutdown:  make(chan struct{}),
	}

	err := bt.updateStatsForDataEvent(nil, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	cp := currency.NewBTCUSDT()
	a := asset.Futures
	ev := &evkline.Kline{
		Base: &event.Base{
			Exchange:     testExchange,
			AssetType:    a,
			CurrencyPair: cp,
		},
	}

	err = bt.updateStatsForDataEvent(ev, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	f, err := funding.SetupFundingManager(&engine.ExchangeManager{}, false, true, false)
	require.NoError(t, err, "SetupFundingManager must not error")

	b, err := funding.CreateItem(testExchange, a, cp.Base, decimal.Zero, decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")

	quote, err := funding.CreateItem(testExchange, a, cp.Quote, decimal.NewFromInt(1337), decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")

	pair, err := funding.CreateCollateral(b, quote)
	require.NoError(t, err, "CreateCollateral must not error")

	bt.Funding = f
	exch := &binance.Exchange{}
	exch.Name = testExchange
	ev.Time = time.Now()
	fl := &fill.Fill{
		Base:                ev.Base,
		Direction:           gctorder.Short,
		Amount:              decimal.NewFromInt(1),
		ClosePrice:          decimal.NewFromInt(1),
		VolumeAdjustedPrice: decimal.NewFromInt(1),
		PurchasePrice:       decimal.NewFromInt(1),
		Total:               decimal.NewFromInt(1),
		Slippage:            decimal.NewFromInt(1),
		Order: &gctorder.Detail{
			Exchange:  testExchange,
			AssetType: ev.AssetType,
			Pair:      cp,
			Amount:    1,
			Price:     1,
			Side:      gctorder.Short,
			OrderID:   "1",
			Date:      time.Now(),
		},
	}
	_, err = bt.Portfolio.TrackFuturesOrder(fl, pair)
	assert.NoError(t, err, "TrackFuturesOrder should not error")

	err = bt.updateStatsForDataEvent(ev, pair)
	assert.NoError(t, err, "updateStatsForDataEvent should not error")
}

func TestProcessSignalEvent(t *testing.T) {
	t.Parallel()
	bt := &BackTest{
		Statistic:  &fakeStats{},
		Funding:    &funding.FundManager{},
		Portfolio:  &fakeFolio{},
		Exchange:   &exchange.Exchange{},
		EventQueue: &eventholder.Holder{},
		shutdown:   make(chan struct{}),
	}
	cp := currency.NewBTCUSDT()
	a := asset.USDTMarginedFutures
	de := &evkline.Kline{
		Base: &event.Base{
			Exchange:     testExchange,
			AssetType:    a,
			CurrencyPair: cp,
		},
	}
	err := bt.Statistic.SetEventForOffset(de)
	require.NoError(t, err, "SetEventForOffset must not error")

	ev := &signal.Signal{
		Base: de.Base,
	}

	f, err := funding.SetupFundingManager(&engine.ExchangeManager{}, false, true, false)
	require.NoError(t, err, "SetupFundingManager must not error")

	b, err := funding.CreateItem(testExchange, a, cp.Base, decimal.Zero, decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")

	quote, err := funding.CreateItem(testExchange, a, cp.Quote, decimal.NewFromInt(1337), decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")

	pair, err := funding.CreateCollateral(b, quote)
	require.NoError(t, err, "CreateCollateral must not error")

	bt.Funding = f
	exch := &binance.Exchange{}
	exch.Name = testExchange
	bt.Exchange.SetExchangeAssetCurrencySettings(a, cp, &exchange.Settings{
		Exchange: exch,
		Pair:     cp,
		Asset:    a,
	})
	ev.Direction = gctorder.Short
	err = bt.Statistic.SetEventForOffset(ev)
	require.NoError(t, err, "SetEventForOffset must not error")

	err = bt.processSignalEvent(ev, pair)
	assert.NoError(t, err, "processSignalEvent should not error")
}

func TestProcessOrderEvent(t *testing.T) {
	t.Parallel()
	pt, err := portfolio.Setup(&size.Size{}, &risk.Risk{}, decimal.Zero)
	require.NoError(t, err, "Setup must not error")

	bt := &BackTest{
		Statistic:  &statistics.Statistic{},
		Funding:    &funding.FundManager{},
		Portfolio:  pt,
		Exchange:   &exchange.Exchange{},
		EventQueue: &eventholder.Holder{},
		DataHolder: &data.HandlerHolder{},
		shutdown:   make(chan struct{}),
	}
	cp := currency.NewBTCUSDT()
	a := asset.USDTMarginedFutures
	de := &evkline.Kline{
		Base: &event.Base{
			Exchange:     testExchange,
			AssetType:    a,
			CurrencyPair: cp,
		},
	}
	err = bt.Statistic.SetEventForOffset(de)
	require.NoError(t, err, "SetEventForOffset must not error")

	ev := &order.Order{
		Base: de.Base,
	}

	f, err := funding.SetupFundingManager(&engine.ExchangeManager{}, false, true, false)
	require.NoError(t, err, "SetupFundingManager must not error")

	b, err := funding.CreateItem(testExchange, a, cp.Base, decimal.Zero, decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")

	quote, err := funding.CreateItem(testExchange, a, cp.Quote, decimal.NewFromInt(1337), decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")

	pair, err := funding.CreateCollateral(b, quote)
	require.NoError(t, err, "CreateCollateral must not error")

	bt.Funding = f
	exch := &binance.Exchange{}
	exch.Name = testExchange
	err = pt.SetCurrencySettingsMap(&exchange.Settings{
		Exchange: exch,
		Pair:     cp,
		Asset:    a,
	})
	assert.ErrorIs(t, err, gctcommon.ErrNotYetImplemented)

	bt.Exchange.SetExchangeAssetCurrencySettings(a, cp, &exchange.Settings{
		Exchange: exch,
		Pair:     cp,
		Asset:    a,
	})
	ev.Direction = gctorder.Short
	err = bt.Statistic.SetEventForOffset(ev)
	require.NoError(t, err, "SetEventForOffset must not error")

	tt := time.Now()
	bt.DataHolder = data.NewHandlerHolder()
	k := &kline.DataFromKline{
		Item: &gctkline.Item{
			Exchange: testExchange,
			Pair:     cp,
			Asset:    a,
			Interval: gctkline.FifteenMin,
			Candles: []gctkline.Candle{{
				Time:   tt,
				Open:   1337,
				High:   1337,
				Low:    1337,
				Close:  1337,
				Volume: 1337,
			}},
		},
		Base: &data.Base{},
		RangeHolder: &gctkline.IntervalRangeHolder{
			Start: gctkline.CreateIntervalTime(tt),
			End:   gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
			Ranges: []gctkline.IntervalRange{
				{
					Start: gctkline.CreateIntervalTime(tt),
					End:   gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
					Intervals: []gctkline.IntervalData{
						{
							Start:   gctkline.CreateIntervalTime(tt),
							End:     gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
							HasData: true,
						},
					},
				},
			},
		},
	}
	err = k.Load()
	assert.NoError(t, err)

	err = bt.DataHolder.SetDataForCurrency(testExchange, a, cp, k)
	assert.NoError(t, err)

	err = bt.processOrderEvent(ev, pair)
	require.NoError(t, err, "processOrderEvent must not error")

	ev2 := bt.EventQueue.NextEvent()
	_, ok := ev2.(fill.Event)
	require.True(t, ok, "NextEvent must return a fill event")
}

func TestProcessFillEvent(t *testing.T) {
	t.Parallel()
	bt := &BackTest{
		Statistic:  &fakeStats{},
		Funding:    &fakeFunding{},
		Portfolio:  &fakeFolio{},
		Exchange:   &exchange.Exchange{},
		EventQueue: &eventholder.Holder{},
		DataHolder: &data.HandlerHolder{},
		shutdown:   make(chan struct{}),
	}
	cp := currency.NewBTCUSDT()
	a := asset.Futures
	tt := time.Now()
	de := &evkline.Kline{
		Base: &event.Base{
			Exchange:     testExchange,
			AssetType:    a,
			CurrencyPair: cp,
			Time:         tt,
		},
	}
	err := bt.Statistic.SetEventForOffset(de)
	assert.NoError(t, err)

	ev := &fill.Fill{
		Base: de.Base,
	}
	em := newExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	err = em.Add(exch)
	require.NoError(t, err)

	b, err := funding.CreateItem(testExchange, a, cp.Base, decimal.Zero, decimal.Zero)
	assert.NoError(t, err)

	quote, err := funding.CreateItem(testExchange, a, cp.Quote, decimal.NewFromInt(1337), decimal.Zero)
	assert.NoError(t, err)

	pair, err := funding.CreateCollateral(b, quote)
	assert.NoError(t, err)

	bt.Exchange.SetExchangeAssetCurrencySettings(a, cp, &exchange.Settings{
		Exchange: exch,
		Pair:     cp,
		Asset:    a,
	})
	ev.Direction = gctorder.Short
	err = bt.Statistic.SetEventForOffset(ev)
	assert.NoError(t, err)

	bt.DataHolder = data.NewHandlerHolder()
	k := &kline.DataFromKline{
		Item: &gctkline.Item{
			Exchange: testExchange,
			Pair:     cp,
			Asset:    a,
			Interval: gctkline.FifteenMin,
			Candles: []gctkline.Candle{{
				Time:   tt,
				Open:   1337,
				High:   1337,
				Low:    1337,
				Close:  1337,
				Volume: 1337,
			}},
		},
		Base: &data.Base{},
		RangeHolder: &gctkline.IntervalRangeHolder{
			Start: gctkline.CreateIntervalTime(tt),
			End:   gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
			Ranges: []gctkline.IntervalRange{
				{
					Start: gctkline.CreateIntervalTime(tt),
					End:   gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
					Intervals: []gctkline.IntervalData{
						{
							Start:   gctkline.CreateIntervalTime(tt),
							End:     gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
							HasData: true,
						},
					},
				},
			},
		},
	}
	err = k.Load()
	assert.NoError(t, err)

	err = bt.DataHolder.SetDataForCurrency(testExchange, a, cp, k)
	assert.NoError(t, err)

	err = bt.processFillEvent(ev, pair)
	assert.NoError(t, err)
}

func TestProcessFuturesFillEvent(t *testing.T) {
	t.Parallel()
	bt := &BackTest{
		Statistic:  &fakeStats{},
		Funding:    &funding.FundManager{},
		Portfolio:  &fakeFolio{},
		Exchange:   &exchange.Exchange{},
		EventQueue: &eventholder.Holder{},
		DataHolder: &data.HandlerHolder{},
		shutdown:   make(chan struct{}),
	}
	cp := currency.NewBTCUSDT()
	a := asset.Futures
	de := &evkline.Kline{
		Base: &event.Base{
			Exchange:     testExchange,
			AssetType:    a,
			CurrencyPair: cp,
		},
	}
	err := bt.Statistic.SetEventForOffset(de)
	require.NoError(t, err, "SetEventForOffset must note error")

	ev := &fill.Fill{
		Base: de.Base,
	}
	em := newExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err)
	exch.SetDefaults()
	err = em.Add(exch)
	require.NoError(t, err)

	b, err := funding.CreateItem(testExchange, a, cp.Base, decimal.Zero, decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")

	quote, err := funding.CreateItem(testExchange, a, cp.Quote, decimal.NewFromInt(1337), decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")

	pair, err := funding.CreateCollateral(b, quote)
	require.NoError(t, err, "CreateCollateral must not error")

	bt.exchangeManager = em
	bt.Exchange.SetExchangeAssetCurrencySettings(a, cp, &exchange.Settings{
		Exchange: exch,
		Pair:     cp,
		Asset:    a,
	})
	ev.Direction = gctorder.Short
	err = bt.Statistic.SetEventForOffset(ev)
	require.NoError(t, err, "SetEventForOffset must not error")

	tt := time.Now()
	bt.DataHolder = data.NewHandlerHolder()
	k := &kline.DataFromKline{
		Item: &gctkline.Item{
			Exchange: testExchange,
			Pair:     cp,
			Asset:    a,
			Interval: gctkline.FifteenMin,
			Candles: []gctkline.Candle{{
				Time:   tt,
				Open:   1337,
				High:   1337,
				Low:    1337,
				Close:  1337,
				Volume: 1337,
			}},
		},
		Base: &data.Base{},
		RangeHolder: &gctkline.IntervalRangeHolder{
			Start: gctkline.CreateIntervalTime(tt),
			End:   gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
			Ranges: []gctkline.IntervalRange{
				{
					Start: gctkline.CreateIntervalTime(tt),
					End:   gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
					Intervals: []gctkline.IntervalData{
						{
							Start:   gctkline.CreateIntervalTime(tt),
							End:     gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
							HasData: true,
						},
					},
				},
			},
		},
	}
	err = k.Load()
	require.NoError(t, err)

	ev.Order = &gctorder.Detail{
		Exchange:  testExchange,
		AssetType: ev.AssetType,
		Pair:      cp,
		Amount:    1,
		Price:     1,
		Side:      gctorder.Short,
		OrderID:   "1",
		Date:      time.Now(),
	}
	err = bt.DataHolder.SetDataForCurrency(testExchange, a, cp, k)
	require.NoError(t, err)

	err = bt.processFuturesFillEvent(ev, pair)
	assert.NoError(t, err, "processFuturesFillEvent should not error")
}

func TestCloseAllPositions(t *testing.T) {
	t.Parallel()
	bt, err := NewBacktester()
	assert.NoError(t, err)

	pt := &portfolio.Portfolio{}
	bt.Portfolio = pt
	bt.Strategy = &dollarcostaverage.Strategy{}

	err = bt.CloseAllPositions()
	assert.ErrorIs(t, err, errLiveOnly)

	bt.shutdown = make(chan struct{})
	dc := &dataChecker{
		realOrders: true,
		shutdown:   make(chan bool),
	}
	bt.LiveDataHandler = dc
	err = bt.CloseAllPositions()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	bt.shutdown = make(chan struct{})
	bt.Strategy = &binancecashandcarry.Strategy{}
	err = bt.CloseAllPositions()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	bt.shutdown = make(chan struct{})
	bt.Portfolio = &fakeFolio{}
	bt.Strategy = &fakeStrat{}
	bt.Exchange = &exchange.Exchange{}
	bt.Statistic = &fakeStats{}
	bt.Reports = &fakeReport{}
	bt.Funding = &fakeFunding{}
	bt.DataHolder = &fakeDataHolder{}
	dc.dataHolder = bt.DataHolder
	dc.report = &report.Data{}
	dc.funding = bt.Funding
	cp := currency.NewBTCUSD()
	dc.sourcesToCheck = append(dc.sourcesToCheck, &liveDataSourceDataHandler{
		exchange:                  &binance.Exchange{},
		exchangeName:              testExchange,
		asset:                     asset.Spot,
		pair:                      cp,
		underlyingPair:            cp,
		dataType:                  common.DataCandle,
		dataRequestRetryTolerance: 1,
		pairCandles: &kline.DataFromKline{
			Base: &data.Base{},
			Item: &gctkline.Item{
				Exchange:       testExchange,
				Pair:           cp,
				UnderlyingPair: cp,
				Asset:          asset.Spot,
				Interval:       gctkline.OneMin,
				Candles: []gctkline.Candle{
					{
						Time:   time.Now(),
						Open:   1337,
						High:   1337,
						Low:    1337,
						Close:  1337,
						Volume: 1337,
					},
				},
			},
		},
	})
	err = bt.CloseAllPositions()
	assert.NoError(t, err)
}

func TestRunLive(t *testing.T) {
	t.Parallel()
	bt, err := NewBacktester()
	assert.NoError(t, err)

	err = bt.RunLive()
	assert.ErrorIs(t, err, errLiveOnly)

	bt.Funding = &funding.FundManager{}
	bt.Reports = &report.Data{}

	dc := &dataChecker{
		exchangeManager:   bt.exchangeManager,
		eventTimeout:      defaultEventTimeout,
		dataCheckInterval: defaultDataCheckInterval,
		dataHolder:        bt.DataHolder,
		report:            bt.Reports,
		funding:           bt.Funding,
		shutdown:          make(chan bool),
	}
	bt.LiveDataHandler = dc
	err = bt.RunLive()
	assert.NoError(t, err)

	close(bt.shutdown)
	bt.wg.Wait()
	bt.shutdown = make(chan struct{})

	dc = &dataChecker{
		exchangeManager:   bt.exchangeManager,
		eventTimeout:      defaultEventTimeout,
		dataCheckInterval: defaultDataCheckInterval,
		dataHolder:        bt.DataHolder,
		report:            bt.Reports,
		shutdown:          make(chan bool),
		dataUpdated:       make(chan bool),
		shutdownErr:       make(chan bool),
		funding:           bt.Funding,
	}
	bt.LiveDataHandler = dc
	cp := currency.NewBTCUSD()
	i := &gctkline.Item{
		Pair:           cp,
		UnderlyingPair: cp,
		Asset:          asset.Spot,
		Interval:       gctkline.FifteenSecond,
	}
	// 	AppendDataSource(exchange gctexchange.IBotExchange, interval gctkline.Interval, asset asset.Asset, pair, underlyingPair currency.Pair, dataType int64) error
	setup := &liveDataSourceSetup{
		exchange:       &binance.Exchange{},
		interval:       i.Interval,
		asset:          i.Asset,
		pair:           i.Pair,
		underlyingPair: i.UnderlyingPair,
		dataType:       common.DataCandle,
	}
	err = dc.AppendDataSource(setup)
	assert.NoError(t, err)

	bt.Reports = &report.Data{}
	bt.Funding = &fakeFunding{}
	bt.Statistic = &fakeStats{}
	dc.started.Store(false)
	err = bt.RunLive()
	assert.NoError(t, err)
}

func TestLiveLoop(t *testing.T) {
	t.Parallel()
	bt, err := NewBacktester()
	assert.NoError(t, err)

	bt.Reports = &fakeReport{}
	bt.Funding = &fakeFunding{}
	bt.Statistic = &fakeStats{}

	dc := &dataChecker{
		dataUpdated: make(chan bool),
		shutdownErr: make(chan bool),
		shutdown:    make(chan bool),
	}
	bt.LiveDataHandler = dc

	// dataUpdated case
	liveCheckErr := make(chan error, 1)
	go func() {
		liveCheckErr <- bt.liveCheck()
	}()
	dc.dataUpdated <- true
	dc.shutdown <- true
	assert.NoError(t, <-liveCheckErr)

	// shutdown from error case
	dc.started.Store(false)
	liveCheckErr = make(chan error, 1)
	go func() {
		liveCheckErr <- bt.liveCheck()
	}()
	dc.shutdownErr <- true
	assert.NoError(t, <-liveCheckErr)

	// shutdown case
	dc.started.Store(true)
	bt.shutdown = make(chan struct{})
	liveCheckErr = make(chan error, 1)
	go func() {
		liveCheckErr <- bt.liveCheck()
	}()
	dc.shutdown <- true
	assert.NoError(t, <-liveCheckErr)

	// backtester has shutdown
	bt.shutdown = make(chan struct{})
	liveCheckErr = make(chan error, 1)
	go func() {
		liveCheckErr <- bt.liveCheck()
	}()
	close(bt.shutdown)
	assert.NoError(t, <-liveCheckErr)
}

func TestLiveCheckStopsDataCheckerWhenRunFails(t *testing.T) {
	t.Parallel()
	dc := &dataChecker{eventTimeout: time.Hour, dataCheckInterval: time.Millisecond}
	bt := &BackTest{shutdown: make(chan struct{}), LiveDataHandler: dc}
	require.NoError(t, dc.Start(), "Start must not error")
	checked := make(chan error, 1)
	go func() { checked <- bt.liveCheck() }()
	select {
	case err := <-checked:
		require.ErrorIs(t, err, errNotSetup, "liveCheck must return Run's error")
	case <-time.After(time.Second * 5):
		require.FailNow(t, "liveCheck must return when Run fails")
	}
	assert.False(t, dc.IsRunning(), "liveCheck should stop the data checker when Run fails")
}

func TestSetExchangeCredentials(t *testing.T) {
	t.Parallel()
	err := setExchangeCredentials(t.Context(), nil, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	cfg := &config.Config{}
	f := &binanceus.Exchange{}
	f.SetDefaults()
	b := f.GetBase()
	err = setExchangeCredentials(t.Context(), cfg, b)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	ld := &config.LiveData{}
	cfg.DataSettings = config.DataSettings{
		LiveData: ld,
	}
	err = setExchangeCredentials(t.Context(), cfg, b)
	assert.NoError(t, err)

	ld.RealOrders = true
	err = setExchangeCredentials(t.Context(), cfg, b)
	assert.ErrorIs(t, err, errIntervalUnset)

	cfg.DataSettings.Interval = gctkline.OneMin
	err = setExchangeCredentials(t.Context(), cfg, b)
	assert.ErrorIs(t, err, errNoCredsNoLive)

	cfg.DataSettings.LiveData.ExchangeCredentials = []config.Credentials{{}}
	err = setExchangeCredentials(t.Context(), cfg, b)
	assert.ErrorIs(t, err, gctexchange.ErrCredentialsAreEmpty)

	// requires valid credentials here to get complete coverage
	// enter them here
	cfg.DataSettings.LiveData.ExchangeCredentials = []config.Credentials{{
		Exchange: testExchange,
		Keys: accounts.Credentials{
			Key:    "test",
			Secret: "test",
		},
	}}
	err = setExchangeCredentials(t.Context(), cfg, b)
	assert.NoError(t, err)
}

func TestGetFees(t *testing.T) {
	t.Parallel()
	_, _, err := getFees(t.Context(), nil, currency.EMPTYPAIR)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	f := &binance.Exchange{}
	f.SetDefaults()
	_, _, err = getFees(t.Context(), f, currency.EMPTYPAIR)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	maker, taker, err := getFees(t.Context(), f, currency.NewBTCUSDT())
	assert.NoError(t, err, "getFees should not error")
	assert.NotZero(t, maker, "getFees should return a non-zero maker fee")
	assert.NotZero(t, taker, "getFees should return a non-zero taker fee")
}

func TestGenerateSummary(t *testing.T) {
	t.Parallel()
	bt := &BackTest{
		shutdown: make(chan struct{}),
	}
	sum, err := bt.GenerateSummary()
	assert.NoError(t, err)

	if sum.MetaData.ID != uuid.Nil() {
		t.Errorf("received '%v' expected '%v'", sum.MetaData.ID, "")
	}
	id := uuid.NewV4()

	bt.MetaData.ID = id
	sum, err = bt.GenerateSummary()
	assert.NoError(t, err)

	if sum.MetaData.ID != id {
		t.Errorf("received '%v' expected '%v'", sum.MetaData.ID, id)
	}

	bt = nil
	_, err = bt.GenerateSummary()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestSetupMetaData(t *testing.T) {
	t.Parallel()
	bt := &BackTest{
		shutdown: make(chan struct{}),
	}
	err := bt.SetupMetaData()
	assert.NoError(t, err)

	if bt.MetaData.ID == uuid.Nil() {
		t.Errorf("received '%v' expected '%v'", bt.MetaData.ID, "an ID")
	}
	firstID := bt.MetaData.ID
	err = bt.SetupMetaData()
	assert.NoError(t, err)

	if bt.MetaData.ID != firstID {
		t.Errorf("received '%v' expected '%v'", bt.MetaData.ID, firstID)
	}

	bt = nil
	err = bt.SetupMetaData()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestIsRunning(t *testing.T) {
	t.Parallel()
	bt := &BackTest{
		shutdown: make(chan struct{}),
	}
	if bt.IsRunning() {
		t.Errorf("received '%v' expected '%v'", true, false)
	}

	bt.m.Lock()
	bt.MetaData.DateStarted = time.Now()
	bt.m.Unlock()
	if !bt.IsRunning() {
		t.Errorf("received '%v' expected '%v'", false, true)
	}

	bt.m.Lock()
	bt.MetaData.Closed = true
	bt.m.Unlock()
	if bt.IsRunning() {
		t.Errorf("received '%v' expected '%v'", true, false)
	}

	bt = nil
	if bt.IsRunning() {
		t.Errorf("received '%v' expected '%v'", true, false)
	}
}

func TestHasRan(t *testing.T) {
	t.Parallel()
	bt := &BackTest{
		shutdown: make(chan struct{}),
	}
	if bt.HasRan() {
		t.Errorf("received '%v' expected '%v'", true, false)
	}

	bt.m.Lock()
	bt.MetaData.DateStarted = time.Now()
	bt.m.Unlock()
	if bt.HasRan() {
		t.Errorf("received '%v' expected '%v'", false, true)
	}

	bt.m.Lock()
	bt.MetaData.Closed = true
	bt.m.Unlock()
	if !bt.HasRan() {
		t.Errorf("received '%v' expected '%v'", true, false)
	}

	bt = nil
	if bt.HasRan() {
		t.Errorf("received '%v' expected '%v'", true, false)
	}
}

func TestEqual(t *testing.T) {
	t.Parallel()
	bt := &BackTest{}
	bt2 := &BackTest{}
	bt3 := &BackTest{}
	if !bt.Equal(bt2) {
		t.Errorf("received '%v' expected '%v'", false, true)
	}

	err := bt.SetupMetaData()
	assert.NoError(t, err)

	bt2.MetaData = bt.MetaData
	if !bt.Equal(bt2) {
		t.Errorf("received '%v' expected '%v'", false, true)
	}

	if bt.Equal(nil) {
		t.Errorf("received '%v' expected '%v'", true, false)
	}

	err = bt3.SetupMetaData()
	assert.NoError(t, err)

	if bt.Equal(bt3) {
		t.Errorf("received '%v' expected '%v'", true, false)
	}

	bt = nil
	if bt.Equal(bt2) {
		t.Errorf("received '%v' expected '%v'", true, false)
	}
}

func TestMatchesID(t *testing.T) {
	t.Parallel()
	bt := &BackTest{}
	if bt.MatchesID(uuid.Nil()) {
		t.Errorf("received '%v' expected '%v'", true, false)
	}

	err := bt.SetupMetaData()
	assert.NoError(t, err)

	if bt.MatchesID(uuid.Nil()) {
		t.Errorf("received '%v' expected '%v'", true, false)
	}

	if !bt.MatchesID(bt.MetaData.ID) {
		t.Errorf("received '%v' expected '%v'", false, true)
	}

	id := bt.MetaData.ID
	bt.MetaData.ID = uuid.Nil()
	if bt.MatchesID(id) {
		t.Errorf("received '%v' expected '%v'", true, false)
	}

	bt = nil
	if bt.MatchesID(id) {
		t.Errorf("received '%v' expected '%v'", true, false)
	}
}

func TestExecuteStrategy(t *testing.T) {
	t.Parallel()
	bt := &BackTest{
		DataHolder: &fakeDataHolder{},
		Strategy:   &fakeStrat{},
		Portfolio:  &fakeFolio{},
		Statistic:  &fakeStats{},
		Reports:    &fakeReport{},
		Funding:    &fakeFunding{},
		EventQueue: &eventholder.Holder{},
		shutdown:   make(chan struct{}),
	}
	err := bt.ExecuteStrategy(false)
	assert.ErrorIs(t, err, errNotSetup)

	id := uuid.NewV4()

	bt.m.Lock()
	bt.MetaData.ID = id
	bt.MetaData.DateLoaded = time.Now()
	bt.MetaData.DateStarted = time.Now()
	bt.m.Unlock()
	err = bt.ExecuteStrategy(false)
	assert.ErrorIs(t, err, errTaskIsRunning)

	err = bt.Stop()
	assert.NoError(t, err)

	err = bt.ExecuteStrategy(true)
	assert.ErrorIs(t, err, errAlreadyRan)

	bt.m.Lock()
	bt.MetaData.DateStarted = time.Time{}
	bt.MetaData.DateEnded = time.Time{}
	bt.MetaData.Closed = false
	bt.shutdown = make(chan struct{})
	bt.m.Unlock()

	err = bt.ExecuteStrategy(true)
	assert.NoError(t, err)

	bt.m.Lock()
	bt.MetaData.DateStarted = time.Time{}
	bt.MetaData.DateEnded = time.Time{}
	bt.MetaData.Closed = false
	bt.shutdown = make(chan struct{})
	bt.m.Unlock()
	err = bt.ExecuteStrategy(false)
	require.NoError(t, err)

	// Wait for the async goroutine to complete before proceeding
	// to avoid race condition where Stop() is called after we reset metadata
	require.Eventually(t, bt.HasRan, time.Second, 10*time.Millisecond, "async goroutine must complete")

	bt.m.Lock()
	bt.MetaData.LiveTesting = true
	bt.MetaData.DateStarted = time.Time{}
	bt.MetaData.DateEnded = time.Time{}
	bt.MetaData.Closed = false
	bt.shutdown = make(chan struct{})
	bt.m.Unlock()
	err = bt.ExecuteStrategy(true)
	assert.ErrorIs(t, err, errCannotHandleRequest)

	err = bt.ExecuteStrategy(false)
	assert.ErrorIs(t, err, errLiveOnly)

	bt = nil
	err = bt.ExecuteStrategy(false)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestRunStatistics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		closes          []string
		configure       func(*config.Config)
		buys            int64
		sharpe          float64
		geometricSharpe float64
		growth          float64
	}{
		{
			name:            "the CSV example",
			configure:       func(*config.Config) {},
			buys:            14,
			sharpe:          0.065093,
			geometricSharpe: 0.047491,
			growth:          90.782650,
		},
		{
			name: "coins held without an order",
			configure: func(c *config.Config) {
				c.CurrencySettings[0].SpotDetails.InitialBaseFunds = new(decimal.NewFromInt(1))
				c.CurrencySettings[0].SpotDetails.InitialQuoteFunds = new(decimal.NewFromInt(2000))
				c.CurrencySettings[0].BuySide.MinimumSize = decimal.NewFromInt(1)
			},
			sharpe:          0.055780,
			geometricSharpe: 0.041589,
			growth:          58.817815,
		},
		{
			name:   "all funds spent and too little left for another order",
			closes: []string{"0.6", "0.9", "0.6", "0.606"},
			configure: func(c *config.Config) {
				c.CurrencySettings[0].SpotDetails.InitialQuoteFunds = new(decimal.NewFromInt(10))
				c.CurrencySettings[0].TakerFee = new(decimal.Zero)
				c.CurrencySettings[0].BuySide = config.MinMax{}
				c.PortfolioSettings.BuySide = config.MinMax{}
			},
			buys:            1,
			sharpe:          0.171970,
			geometricSharpe: 0.009475,
			growth:          235.557649,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.ReadStrategyConfigFromFile(filepath.Join("..", "config", "strategyexamples", "dca-csv-candles.strat"))
			require.NoError(t, err, "ReadStrategyConfigFromFile must not error")
			cfg.StrategySettings.DisableUSDTracking = false
			cfg.CurrencySettings[0].ExchangeName = testExchange
			tc.configure(cfg)
			cfg.DataSettings.CSVData.FullPath = filepath.Join("..", "..", "testdata", "binance_BTCUSDT_24h_2019_01_01_2020_01_01.csv")
			if tc.closes != nil {
				var candles []byte
				for i, c := range tc.closes {
					candles = fmt.Appendf(candles, "%d,1000,%s,%s,%s,%s\n", time.Date(2025, 1, 1+i, 0, 0, 0, 0, time.UTC).Unix(), c, c, c, c)
				}
				cfg.DataSettings.CSVData.FullPath = filepath.Join(t.TempDir(), "candles.csv")
				require.NoError(t, os.WriteFile(cfg.DataSettings.CSVData.FullPath, candles, 0o600), "WriteFile must not error")
			}

			bt, err := NewBacktesterFromConfigs(t.Context(), cfg, &config.BacktesterConfig{})
			require.NoError(t, err, "NewBacktesterFromConfigs must not error")
			require.NoError(t, bt.ExecuteStrategy(true), "ExecuteStrategy must not error")
			stats, ok := bt.Statistic.(*statistics.Statistic)
			require.True(t, ok, "Statistic must be a *statistics.Statistic")
			pair := stats.ExchangeAssetPairStatistics[key.NewExchangeAssetPair(testExchange, asset.Spot, currency.NewBTCUSDT())]
			require.NotNil(t, pair, "the pair's statistics must be set")
			usd := stats.FundingStatistics.TotalUSDStatistics

			assert.Equal(t, tc.buys, pair.BuyOrders, "the run should place the expected orders")
			assert.InDelta(t, tc.sharpe, pair.ArithmeticRatios.SharpeRatio.InexactFloat64(), 1e-6, "arithmetic Sharpe ratio should be correct")
			assert.InDelta(t, tc.geometricSharpe, pair.GeometricRatios.SharpeRatio.InexactFloat64(), 1e-6, "geometric Sharpe ratio should be correct")
			assert.InDelta(t, usd.ArithmeticRatios.SharpeRatio.InexactFloat64(), pair.ArithmeticRatios.SharpeRatio.InexactFloat64(), 1e-6, "Sharpe ratio should match the USD totals'")
			assert.InDelta(t, tc.growth, pair.CompoundAnnualGrowthRate.InexactFloat64(), 1e-6, "yearly growth should be correct")
		})
	}
}

func TestNewBacktesterFromConfigs(t *testing.T) {
	t.Parallel()
	_, err := NewBacktesterFromConfigs(t.Context(), nil, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer, "NewBacktesterFromConfigs should error on nil for both configs")

	cfg, err := config.ReadStrategyConfigFromFile(filepath.Join("..", "config", "strategyexamples", "dca-api-candles.strat"))
	assert.NoError(t, err, "ReadStrategyConfigFromFile should not error")

	dc, err := config.GenerateDefaultConfig()
	assert.NoError(t, err, "GenerateDefaultConfig should not error")

	_, err = NewBacktesterFromConfigs(t.Context(), cfg, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer, "NewBacktesterFromConfigs should error on nil default config")

	_, err = NewBacktesterFromConfigs(t.Context(), nil, dc)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer, "NewBacktesterFromConfigs should error on nil config")

	bt, err := NewBacktesterFromConfigs(t.Context(), cfg, dc)
	if assert.NoError(t, err, "NewBacktesterFromConfigs should not error") {
		assert.False(t, bt.MetaData.DateLoaded.IsZero(), "DateLoaded should have a non-zero date")
	}
}

type cancelFeeExchange struct {
	*okx.Exchange
}

func (c *cancelFeeExchange) GetFeeByType(ctx context.Context, _ *gctexchange.FeeBuilder) (float64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return 0, nil
}

func TestProcessSingleDataEvent(t *testing.T) {
	t.Parallel()
	bt := &BackTest{
		Strategy:   &fakeStrat{},
		Portfolio:  &fakeFolio{},
		Statistic:  &fakeStats{},
		Reports:    &fakeReport{},
		Funding:    &fakeFunding{},
		DataHolder: &data.HandlerHolder{},
		EventQueue: &eventholder.Holder{},
	}

	err := bt.processSingleDataEvent(nil, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	cp := currency.NewBTCUSDT()
	a := asset.Spot
	ev := &evkline.Kline{
		Base: &event.Base{
			Exchange:     testExchange,
			Time:         time.Now(),
			Interval:     gctkline.FifteenMin,
			CurrencyPair: cp,
			AssetType:    a,
		},
	}
	err = bt.processSingleDataEvent(ev, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	f, err := funding.SetupFundingManager(&engine.ExchangeManager{}, false, true, false)
	assert.NoError(t, err)

	b, err := funding.CreateItem(testExchange, a, cp.Base, decimal.Zero, decimal.Zero)
	assert.NoError(t, err)

	quote, err := funding.CreateItem(testExchange, a, cp.Quote, decimal.NewFromInt(1337), decimal.Zero)
	assert.NoError(t, err)

	collateral, err := funding.CreateCollateral(b, quote)
	assert.NoError(t, err)

	bt.Funding = f
	tt := time.Now()
	bt.DataHolder = data.NewHandlerHolder()
	k := &kline.DataFromKline{
		Item: &gctkline.Item{
			Exchange: testExchange,
			Pair:     cp,
			Asset:    a,
			Interval: gctkline.FifteenMin,
			Candles: []gctkline.Candle{{
				Time:   tt,
				Open:   1337,
				High:   1337,
				Low:    1337,
				Close:  1337,
				Volume: 1337,
			}},
		},
		Base: &data.Base{},
		RangeHolder: &gctkline.IntervalRangeHolder{
			Start: gctkline.CreateIntervalTime(tt),
			End:   gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
			Ranges: []gctkline.IntervalRange{
				{
					Start: gctkline.CreateIntervalTime(tt),
					End:   gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
					Intervals: []gctkline.IntervalData{
						{
							Start:   gctkline.CreateIntervalTime(tt),
							End:     gctkline.CreateIntervalTime(tt.Add(gctkline.FifteenMin.Duration())),
							HasData: true,
						},
					},
				},
			},
		},
	}
	err = k.Load()
	assert.NoError(t, err)

	err = bt.DataHolder.SetDataForCurrency(testExchange, a, cp, k)
	assert.NoError(t, err)

	err = bt.processSingleDataEvent(ev, collateral)
	assert.NoError(t, err)
}

func TestEnableStrategyPair(t *testing.T) {
	t.Parallel()

	requestFormat := &currency.PairFormat{Uppercase: true}
	configFormat := &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}
	ltcusdt := currency.NewPair(currency.LTC, currency.USDT)
	newManager := func(t *testing.T, ps *currency.PairStore) *currency.PairsManager {
		t.Helper()
		pm := new(currency.PairsManager)
		require.NoError(t, pm.Store(asset.Spot, ps), "Store must not error")
		return pm
	}

	t.Run("adds a new pair", func(t *testing.T) {
		t.Parallel()
		pm := newManager(t, &currency.PairStore{Available: currency.Pairs{currency.NewBTCUSDT()}, RequestFormat: requestFormat, ConfigFormat: configFormat})
		require.NoError(t, enableStrategyPair(pm, asset.Spot, currency.NewPairWithDelimiter("ltc", "usdt", currency.DashDelimiter)), "enableStrategyPair must not error")
		assert.NoError(t, pm.IsAssetEnabled(asset.Spot), "enableStrategyPair should enable the asset")
		available, err := pm.GetPairs(asset.Spot, false)
		require.NoError(t, err, "GetPairs must not error for available pairs")
		assert.Equal(t, "BTCUSDT,LTCUSDT", available.Join(), "enableStrategyPair should add the pair in the request format")
		enabled, err := pm.GetPairs(asset.Spot, true)
		require.NoError(t, err, "GetPairs must not error for enabled pairs")
		assert.Equal(t, "LTCUSDT", enabled.Join(), "enableStrategyPair should enable the pair")
		matched, err := pm.Match("LTCUSDT", asset.Spot)
		require.NoError(t, err, "Match must find the strategy's pair")
		assert.Equal(t, "LTCUSDT", matched.String(), "Match should return the strategy's pair")
	})

	t.Run("enables an available pair once", func(t *testing.T) {
		t.Parallel()
		pm := newManager(t, &currency.PairStore{
			Available:     currency.Pairs{currency.NewBTCUSDT(), ltcusdt},
			Enabled:       currency.Pairs{ltcusdt},
			RequestFormat: requestFormat,
			ConfigFormat:  configFormat,
		})
		for range 2 {
			require.NoError(t, enableStrategyPair(pm, asset.Spot, currency.NewBTCUSDT()), "enableStrategyPair must not error")
		}
		assert.NoError(t, pm.IsAssetEnabled(asset.Spot), "enableStrategyPair should enable the asset")
		available, err := pm.GetPairs(asset.Spot, false)
		require.NoError(t, err, "GetPairs must not error for available pairs")
		assert.Equal(t, "BTCUSDT,LTCUSDT", available.Join(), "enableStrategyPair should leave the available pairs unchanged")
		enabled, err := pm.GetPairs(asset.Spot, true)
		require.NoError(t, err, "GetPairs must not error for enabled pairs")
		assert.Equal(t, "LTCUSDT,BTCUSDT", enabled.Join(), "enableStrategyPair should add the pair to the enabled pairs once")
	})

	t.Run("formats with the exchange's request format", func(t *testing.T) {
		t.Parallel()
		pm := &currency.PairsManager{
			UseGlobalFormat: true,
			RequestFormat:   &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter},
			ConfigFormat:    configFormat,
		}
		require.NoError(t, pm.Store(asset.Spot, &currency.PairStore{RequestFormat: requestFormat, ConfigFormat: configFormat}), "Store must not error")
		require.NoError(t, enableStrategyPair(pm, asset.Spot, ltcusdt), "enableStrategyPair must not error")
		available, err := pm.GetPairs(asset.Spot, false)
		require.NoError(t, err, "GetPairs must not error for available pairs")
		assert.Equal(t, "LTC_USDT", available.Join(), "enableStrategyPair should use the global request format")
	})

	t.Run("refuses an asset without a request format", func(t *testing.T) {
		t.Parallel()
		pm := newManager(t, &currency.PairStore{Available: currency.Pairs{currency.NewBTCUSDT()}})
		assert.ErrorIs(t, enableStrategyPair(pm, asset.Spot, ltcusdt), currency.ErrPairFormatIsNil, "enableStrategyPair should refuse an asset without a request format")
	})

	t.Run("refuses an asset without a pair store", func(t *testing.T) {
		t.Parallel()
		pm := newManager(t, &currency.PairStore{RequestFormat: requestFormat, ConfigFormat: configFormat})
		assert.ErrorIs(t, enableStrategyPair(pm, asset.Futures, ltcusdt), asset.ErrNotSupported, "enableStrategyPair should refuse an asset without a pair store")
		pm = &currency.PairsManager{Pairs: currency.FullStore{asset.Futures: nil}}
		assert.ErrorIs(t, enableStrategyPair(pm, asset.Futures, ltcusdt), asset.ErrNotSupported, "enableStrategyPair should refuse a nil pair store")
	})
}
