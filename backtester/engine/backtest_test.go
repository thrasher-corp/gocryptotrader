package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
		seedCandleDatabase(t, dataPath, &dbConfig, cp, start)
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
// tests run. The server answers every candle request with OKX's one-minute BTC-USDT candles from
// 2026-09-01 00:00 to 00:06 UTC; the exchange drops those outside the requested range.
func newMockOKX(t *testing.T) *okx.Exchange {
	t.Helper()
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v5/market/history-candles", r.URL.Path, "the request path should be candle history")
		assert.Equal(t, "BTC-USDT", r.URL.Query().Get("instId"), "instId should be the configured pair")
		assert.Equal(t, "1m", r.URL.Query().Get("bar"), "bar should be the configured interval")
		_, err := w.Write([]byte(`{"code":"0","msg":"","data":[
			["1788221160000","78676.7","78676.7","78618.7","78618.7","2.7867378","219156.404915931","219156.404915931","1"],
			["1788221100000","78645","78690.5","78645","78677.4","2.76639104","217637.28375909","217637.28375909","1"],
			["1788221040000","78628.9","78645.8","78615.1","78645.8","0.3852116","30290.504560427","30290.504560427","1"],
			["1788220980000","78602.5","78633.9","78601.7","78630.1","2.9811496","234361.292366974","234361.292366974","1"],
			["1788220920000","78584.1","78603.5","78572.4","78602.5","1.33334246","104796.487666947","104796.487666947","1"],
			["1788220860000","78560.1","78584.5","78560.1","78584.5","0.53752658","42233.722015053","42233.722015053","1"],
			["1788220800000","78582.2","78582.2","78552.9","78560.1","4.17043622","327637.068724681","327637.068724681","1"]
		]}`))
		assert.NoError(t, err, "writing the candles response should not error")
	}))
	ex := new(okx.Exchange)
	ex.SetDefaults()
	cfg, err := ex.GetStandardConfig()
	require.NoError(t, err, "GetStandardConfig must not error")
	require.NoError(t, ex.Setup(cfg), "Setup must not error")
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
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

	t.Run("cancelled context stops API data loading", func(t *testing.T) {
		t.Parallel()
		bt := BackTest{Reports: &report.Data{}}
		exch := newMockOKX(t)
		cp := currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter)
		b := exch.GetBase()
		b.CurrencyPairs.Pairs = map[asset.Item]*currency.PairStore{
			asset.Spot: {
				Available:     currency.Pairs{cp},
				Enabled:       currency.Pairs{cp},
				AssetEnabled:  true,
				ConfigFormat:  &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter},
				RequestFormat: &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter},
			},
		}
		start := time.Date(2026, time.September, 1, 0, 0, 0, 0, time.UTC)
		cfg := &config.Config{
			DataSettings: config.DataSettings{
				Interval: gctkline.OneMin,
				DataType: common.CandleStr,
				APIData: &config.APIData{
					StartDate: start,
					EndDate:   start.Add(gctkline.OneMin.Duration() * 5),
				},
			},
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := bt.loadData(ctx, cfg, exch, cp, asset.Spot, false)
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
	seedCandleDatabase(t, dataPath, &dbConfig, cp, start)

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

// seedCandleDatabase migrates the SQLite database cfg names in dataPath and stores one hourly candle at start
func seedCandleDatabase(t *testing.T, dataPath string, cfg *database.Config, pair currency.Pair, start time.Time) {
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
	_, err = gctkline.StoreInDatabase(&gctkline.Item{
		Exchange: testExchange,
		Pair:     pair,
		Asset:    asset.Spot,
		Interval: gctkline.OneHour,
		Candles:  []gctkline.Candle{{Time: start, Open: 1, High: 1, Low: 1, Close: 1, Volume: 1}},
	}, true)
	require.NoError(t, err, "StoreInDatabase must not error")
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

func TestBackTestReset(t *testing.T) {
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

		unraisedEvents: []signal.Event{&signal.Signal{}},
	}
	err = bt.Reset()
	assert.NoError(t, err)
	assert.Empty(t, bt.unraisedEvents, "Reset should forget the events that weren't raised")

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

func TestRun(t *testing.T) {
	t.Parallel()
	t.Run("an order that isn't placed leaves its linked pair without a fill", func(t *testing.T) {
		t.Parallel()
		p, err := portfolio.Setup(&size.Size{}, &risk.Risk{}, decimal.Zero)
		require.NoError(t, err, "Setup must not error")
		f, err := funding.SetupFundingManager(&engine.ExchangeManager{}, false, true, false)
		require.NoError(t, err, "SetupFundingManager must not error")
		stats := &statistics.Statistic{FundManager: f, CandleInterval: gctkline.OneHour}
		queue := &unraisedQueue{}
		bt := BackTest{
			MetaData:                 TaskMetaData{DateLoaded: time.Now()},
			DataHolder:               data.NewHandlerHolder(),
			Strategy:                 linkedStrat{},
			Portfolio:                p,
			Exchange:                 &exchange.Exchange{},
			Statistic:                stats,
			EventQueue:               queue,
			Funding:                  f,
			hasProcessedDataAtOffset: make(map[int64]bool),
		}
		queue.bt = &bt
		btc, eth := currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)
		for _, cp := range []currency.Pair{btc, eth, currency.NewPair(currency.LTC, currency.USDT)} {
			settings := &exchange.Settings{Exchange: &binance.Exchange{Name: testExchange}, Asset: asset.Spot, Pair: cp}
			require.NoError(t, p.SetCurrencySettingsMap(settings), "SetCurrencySettingsMap must not error")
			bt.Exchange.SetExchangeAssetCurrencySettings(asset.Spot, cp, settings)
			coins, err := funding.CreateItem(testExchange, asset.Spot, cp.Base, decimal.NewFromInt(2), decimal.Zero)
			require.NoError(t, err, "CreateItem must not error")
			quote, err := funding.CreateItem(testExchange, asset.Spot, cp.Quote, decimal.Zero, decimal.Zero)
			require.NoError(t, err, "CreateItem must not error")
			pair, err := funding.CreatePair(coins, quote)
			require.NoError(t, err, "CreatePair must not error")
			require.NoError(t, f.AddPair(pair), "AddPair must not error")
			k := &kline.DataFromKline{Base: &data.Base{}, Item: &gctkline.Item{
				Exchange: testExchange, Pair: cp, Asset: asset.Spot, Interval: gctkline.OneHour,
				Candles: []gctkline.Candle{{Time: time.Unix(0, 0), Close: 5}, {Time: time.Unix(3600, 0), Close: 6}},
			}}
			require.NoError(t, k.Load(), "Load must not error")
			require.NoError(t, bt.DataHolder.SetDataForCurrency(testExchange, asset.Spot, cp, k), "SetDataForCurrency must not error")
		}

		require.NoError(t, bt.Run(), "Run must not error")
		assert.Equal(t, []int{0, 1, 1}, queue.unraised, "a linked event should wait for the event queue to be empty, as an event in it can change what the pair holds")
		require.NoError(t, stats.CalculateAllResults(), "CalculateAllResults must not error")
		require.Len(t, filedEntries(t, stats, asset.Spot, eth), 2, "the linked pair must have an entry for each candle")
		for i, linked := range filedEntries(t, stats, asset.Spot, eth) {
			assert.Nil(t, linked.FillEvent, "the linked pair should not have a fill")
			refused := filedEntries(t, stats, asset.Spot, btc)[i]
			assert.NotNil(t, refused.SignalEvent, "the statistics should have the signal of the order that isn't placed")
			assert.NotNil(t, refused.FillEvent, "the statistics should have the fill of the order that isn't placed")
		}
		result := stats.ExchangeAssetPairStatistics[key.NewExchangeAssetPair(testExchange, asset.Spot, eth)]
		assert.Equal(t, "20", result.StrategyMovement.String(), "2 ETH going from 10 to 12 USDT should be a gain of 20 percent")
		assert.Equal(t, "0", result.Events[1].Holdings.ChangeInTotalValuePercent.String(), "a candle without a fill should count as a return of 0")
		held, err := p.ViewHoldingAtTimePeriod(result.Events[1].DataEvent)
		require.NoError(t, err, "ViewHoldingAtTimePeriod must not error")
		assert.Equal(t, "0.2", held.ChangeInTotalValuePercent.String(), "the portfolio's own holdings should keep their return")
	})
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
	stats := &statistics.Statistic{}
	bt.Statistic = stats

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
	assert.Same(t, ev2, filedEntries(t, stats, a, cp)[0].OrderEvent, "triggerLiquidationsForExchange should give the statistics the order")
}

// filedEntries returns the entries that the statistics have for a pair of the test exchange
func filedEntries(t *testing.T, stats *statistics.Statistic, a asset.Item, cp currency.Pair) []statistics.DataAtOffset {
	t.Helper()
	pair := stats.ExchangeAssetPairStatistics[key.NewExchangeAssetPair(testExchange, a, cp)]
	require.NotNil(t, pair, "the statistics must have the pair")
	return pair.Events
}

func TestQueueEvent(t *testing.T) {
	t.Parallel()
	for name, ev := range map[string]common.Event{"a nil event": nil, "a typed nil signal": (*signal.Signal)(nil), "a typed nil order": (*order.Order)(nil)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			queue := &eventholder.Holder{}
			bt := &BackTest{Statistic: &statistics.Statistic{}, EventQueue: queue}
			bt.queueEvent(ev)
			assert.Empty(t, queue.Queue, "queueEvent should not queue a nil event")
		})
	}

	t.Run("two signals for one candle", func(t *testing.T) {
		t.Parallel()
		stats := &statistics.Statistic{}
		queue := &eventholder.Holder{}
		bt := &BackTest{Statistic: stats, EventQueue: queue}
		cp := currency.NewBTCUSDT()
		signals := make([]*signal.Signal, 2)
		for i := range signals {
			signals[i] = &signal.Signal{Base: &event.Base{Exchange: testExchange, AssetType: asset.Spot, CurrencyPair: cp}, Direction: gctorder.DoNothing}
			bt.queueEvent(signals[i])
			assert.Same(t, signals[i], queue.NextEvent(), "queueEvent should queue an event, even one that does nothing or that the statistics refuse")
		}
		assert.Same(t, signals[0], filedEntries(t, stats, asset.Spot, cp)[0].SignalEvent, "the statistics should keep the first event of a candle")
	})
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

func TestRecordUnraisedEvents(t *testing.T) {
	t.Parallel()
	stats := &fakeStats{}
	bt := &BackTest{DataHolder: data.NewHandlerHolder(), Statistic: stats, Portfolio: &fakeFolio{}}
	bt.unraisedEvents = append(bt.unraisedEvents, &signal.Signal{Base: &event.Base{}}) // a pair without data shouldn't stop the others
	btc := currency.NewBTCUSDT()
	saved := make([]unfilledCandle, 4)
	for i, k := range []key.ExchangeAssetPair{
		key.NewExchangeAssetPair(testExchange, asset.Spot, btc),
		key.NewExchangeAssetPair("another exchange", asset.Spot, btc),
		key.NewExchangeAssetPair(testExchange, asset.USDTMarginedFutures, btc),
		key.NewExchangeAssetPair(testExchange, asset.Spot, currency.NewPair(currency.ETH, currency.USDT)),
	} {
		candle := &evkline.Kline{Base: &event.Base{Exchange: k.Exchange, AssetType: k.Asset, CurrencyPair: k.Pair(), Time: time.Unix(0, 0)}}
		stream := &data.Base{}
		require.NoError(t, stream.AppendStream(candle), "AppendStream must not error")
		require.NoError(t, bt.DataHolder.SetDataForCurrency(k.Exchange, k.Asset, k.Pair(), &kline.DataFromKline{Base: stream}), "SetDataForCurrency must not error")
		saved[i] = newUnfilledCandle(candle)
		bt.unraisedEvents = append(bt.unraisedEvents, &signal.Signal{Base: candle.Base})
	}
	bt.recordUnraisedEvents()
	assert.Equal(t, saved, stats.unfilled, "recordUnraisedEvents should save the candle of each exchange, asset and pair with data in order")
	assert.Empty(t, bt.unraisedEvents, "recordUnraisedEvents should clear the list, the pair without data included")
}

func TestRecordUnfilledCandle(t *testing.T) {
	t.Parallel()
	candle := &evkline.Kline{Base: &event.Base{Exchange: testExchange, AssetType: asset.Spot, CurrencyPair: currency.NewBTCUSDT(), Time: time.Unix(0, 0)}}
	linked := *candle.Base
	linked.Time, linked.Offset = time.Unix(60, 0), 5 // a strategy can date an event otherwise than its pair's candle, and a linked one gets the first pair's number
	ev := &signal.Signal{Base: &linked}
	stream := &data.Base{}
	require.NoError(t, stream.AppendStream(candle), "AppendStream must not error")
	handler := &kline.DataFromKline{Base: stream}
	saved := []unfilledCandle{newUnfilledCandle(candle)}
	own := &ownCandle{candle}
	for _, tc := range []struct {
		name     string
		handler  data.Handler
		folio    fakeFolio
		statsErr error
		err      error
		saved    []unfilledCandle
	}{
		{name: "no data handler", err: data.ErrHandlerNotFound},
		{name: "a data handler that can't be read", handler: &kline.DataFromKline{}, err: gctcommon.ErrNilPointer},
		{name: "no candle", handler: &kline.DataFromKline{Base: &data.Base{}}},
		{name: "a typed nil candle", handler: latestCandle{candle: (*ownCandle)(nil)}},
		{name: "holdings that can't be read", handler: handler, folio: fakeFolio{holdingsErr: errNilData}, err: errNilData},
		{name: "a snapshot that can't be read", handler: handler, folio: fakeFolio{snapshotErr: errNilData}, err: errNilData},
		{name: "a candle that can't be saved", handler: handler, statsErr: errNilData, err: errNilData, saved: saved},
		{name: "a candle", handler: handler, saved: saved},
		{name: "a candle of the handler's own kind", handler: latestCandle{candle: own}, saved: []unfilledCandle{newUnfilledCandle(own)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stats := &fakeStats{unfilledErr: tc.statsErr}
			bt := &BackTest{DataHolder: data.NewHandlerHolder(), Statistic: stats, Portfolio: &tc.folio}
			if tc.handler != nil {
				require.NoError(t, bt.DataHolder.SetDataForCurrency(testExchange, asset.Spot, ev.Pair(), tc.handler), "SetDataForCurrency must not error")
			}
			assert.ErrorIs(t, bt.recordUnfilledCandle(ev), tc.err, "recordUnfilledCandle should return the expected error")
			assert.Equal(t, tc.saved, stats.unfilled, "recordUnfilledCandle should pass on what it reads only when it can read all of it")
		})
	}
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

	for _, tc := range []struct {
		name     string
		order    *gctorder.Detail
		event    *signal.Signal
		expected string
	}{
		{name: "an event for the amount of an order that was placed", order: &gctorder.Detail{}, event: &signal.Signal{MatchesOrderAmount: true}, expected: "2"},
		{name: "an event with its own amount", order: &gctorder.Detail{}, event: &signal.Signal{}, expected: "5"},
		{name: "an event that depends on an order that was not placed", event: &signal.Signal{MatchesOrderAmount: true}},
		{name: "a nil event", order: &gctorder.Detail{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stats := &statistics.Statistic{}
			bt := &BackTest{Statistic: stats, Funding: &fakeFunding{}, Portfolio: &fakeFolio{}, EventQueue: &eventholder.Holder{}}
			spot := &event.Base{Exchange: testExchange, AssetType: asset.Spot, CurrencyPair: cp}
			if tc.event != nil {
				tc.event.Base, tc.event.Amount, tc.event.FillDependentEvent = spot, decimal.NewFromInt(5), &signal.Signal{Base: spot}
			}
			require.NoError(t, bt.processFillEvent(&fill.Fill{Base: spot, Amount: decimal.NewFromInt(2), Order: tc.order, FillDependentEvent: tc.event}, nil), "processFillEvent must not error")
			raised := bt.EventQueue.NextEvent()
			if tc.expected == "" {
				assert.Nil(t, raised, "processFillEvent should not raise the event")
				return
			}
			assert.Same(t, tc.event, raised, "processFillEvent should raise the event")
			assert.Same(t, tc.event, filedEntries(t, stats, asset.Spot, cp)[0].SignalEvent, "processFillEvent should give the statistics the event it raises")
			assert.Empty(t, bt.unraisedEvents, "processFillEvent should leave the event's own linked event to its fill")
			assert.Equal(t, tc.expected, tc.event.Amount.String(), "processFillEvent should give the event the order's amount only when it asks for it")
		})
	}

	for _, linked := range []int{99, 100, 101} {
		t.Run(strconv.Itoa(linked)+" linked events when the first isn't raised", func(t *testing.T) {
			t.Parallel()
			events := make([]signal.Event, linked)
			next := &signal.Signal{} // an event without a base ends a chain
			for i := range slices.Backward(events) {
				next = &signal.Signal{Base: &event.Base{}, MatchesOrderAmount: true, FillDependentEvent: next}
				events[i] = next
			}
			bt := &BackTest{Statistic: &fakeStats{}, Funding: &fakeFunding{}, Portfolio: &fakeFolio{}, EventQueue: &eventholder.Holder{}}
			for range 2 {
				require.NoError(t, bt.processFillEvent(&fill.Fill{Base: &event.Base{}, Direction: gctorder.DoNothing, FillDependentEvent: next}, nil), "processFillEvent must not error")
			}
			noted := min(linked, 100)
			require.Len(t, bt.unraisedEvents, 2*noted, "processFillEvent must note up to 100 events for each fill")
			for i, ev := range bt.unraisedEvents {
				expected := events[i%noted]
				assert.Same(t, expected, ev, "processFillEvent should note a chain's events in order")
			}
		})
	}

	t.Run("a linked event that depends on itself and can't be compared", func(t *testing.T) {
		t.Parallel()
		bt := &BackTest{Statistic: &fakeStats{}, Funding: &fakeFunding{}, Portfolio: &fakeFolio{}, EventQueue: &eventholder.Holder{}}
		reads := 0
		circular := circularEvent{Signal: &signal.Signal{Base: &event.Base{}}, read: func() {
			reads++
			require.LessOrEqual(t, reads, 100, "processFillEvent must stop reading a circular chain")
		}}
		require.NoError(t, bt.processFillEvent(&fill.Fill{Base: &event.Base{}, FillDependentEvent: circular}, nil), "processFillEvent must not error")
		assert.Len(t, bt.unraisedEvents, 100, "processFillEvent should note the event up to the limit")
	})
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
	stats, queue := &statistics.Statistic{}, &notedQueue{}
	bt.Statistic, bt.EventQueue = stats, queue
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
	assert.True(t, bt.hasProcessedAnEvent, "CloseAllPositions should have the closing signal processed")
	closing := filedEntries(t, stats, asset.Spot, cp)[0]
	assert.NotNil(t, closing.DataEvent, "CloseAllPositions should give the statistics the closing candle")
	assert.NotNil(t, closing.SignalEvent, "CloseAllPositions should give the statistics the closing signal, as AddUnfilledCandle would hide its failure without it")
	assert.Equal(t, []common.Event{closing.SignalEvent}, queue.added, "CloseAllPositions should queue the closing signal")

	t.Run("a pair that has a signal at the closing candle already", func(t *testing.T) {
		t.Parallel()
		stats, queue := &statistics.Statistic{}, &notedQueue{}
		// an event linked to another pair's order can be filed under the number that the closing candle gets
		require.NoError(t, stats.SetEventForOffset(&signal.Signal{Base: &event.Base{Offset: 1, Exchange: testExchange, AssetType: asset.Spot, CurrencyPair: cp}}), "SetEventForOffset must not error")
		bt := &BackTest{
			MetaData:        TaskMetaData{DateLoaded: time.Now()},
			Statistic:       stats,
			Portfolio:       &fakeFolio{},
			Strategy:        &fakeStrat{},
			Exchange:        &exchange.Exchange{},
			Funding:         &fakeFunding{},
			DataHolder:      &fakeDataHolder{},
			LiveDataHandler: dc,
			EventQueue:      queue,
		}
		assert.NoError(t, bt.CloseAllPositions(), "CloseAllPositions should not error")
		assert.True(t, bt.hasProcessedAnEvent, "CloseAllPositions should have the closing signal processed")
		require.Len(t, queue.added, 1, "CloseAllPositions must queue one event")
		assert.IsType(t, &signal.Signal{}, queue.added[0], "CloseAllPositions should queue the closing signal, even one the statistics refuse")
	})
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

	t.Run("a strategy's signal", func(t *testing.T) {
		t.Parallel()
		candle, err := k.Next()
		require.NoError(t, err, "Next must not error")
		stats := &statistics.Statistic{}
		withStrategy := &BackTest{
			Strategy:   &dollarcostaverage.Strategy{},
			Portfolio:  &fakeFolio{},
			Statistic:  stats,
			Funding:    f,
			DataHolder: bt.DataHolder,
			EventQueue: &eventholder.Holder{},
		}
		require.NoError(t, withStrategy.processSingleDataEvent(candle, collateral), "processSingleDataEvent must not error")
		assert.Same(t, withStrategy.EventQueue.NextEvent(), filedEntries(t, stats, a, cp)[0].SignalEvent, "processSingleDataEvent should queue the signal and give it to the statistics")
	})
}

func TestProcessSimultaneousDataEvents(t *testing.T) {
	t.Parallel()
	stats := &statistics.Statistic{}
	bt := &BackTest{
		Strategy:   linkedStrat{},
		Portfolio:  &fakeFolio{},
		Statistic:  stats,
		Funding:    &fakeFunding{},
		DataHolder: data.NewHandlerHolder(),
		EventQueue: &eventholder.Holder{},
	}
	pairs := []currency.Pair{currency.NewBTCUSDT(), currency.NewPair(currency.LTC, currency.USDT)}
	for _, cp := range pairs {
		stream := &data.Base{}
		require.NoError(t, stream.AppendStream(&evkline.Kline{Base: &event.Base{Exchange: testExchange, AssetType: asset.Spot, CurrencyPair: cp, Time: time.Unix(0, 0)}}), "AppendStream must not error")
		require.NoError(t, bt.DataHolder.SetDataForCurrency(testExchange, asset.Spot, cp, &kline.DataFromKline{Base: stream}), "SetDataForCurrency must not error")
	}
	require.NoError(t, bt.processSimultaneousDataEvents(), "processSimultaneousDataEvents must not error")
	for _, cp := range pairs {
		assert.Same(t, filedEntries(t, stats, asset.Spot, cp)[0].SignalEvent, bt.EventQueue.NextEvent(), "processSimultaneousDataEvents should queue each signal but a nil one, and give it to the statistics")
	}
	assert.Nil(t, bt.EventQueue.NextEvent(), "processSimultaneousDataEvents should queue each signal once")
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
