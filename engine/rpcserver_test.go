package engine

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/database/repository"
	dbexchange "github.com/thrasher-corp/gocryptotrader/database/repository/exchange"
	sqltrade "github.com/thrasher-corp/gocryptotrader/database/repository/trade"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/binance"
	"github.com/thrasher-corp/gocryptotrader/exchanges/collateral"
	"github.com/thrasher-corp/gocryptotrader/exchanges/currencystate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/portfolio/banking"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
	"github.com/thrasher-corp/gocryptotrader/utils"
	"github.com/thrasher-corp/goose"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	unexpectedLackOfError = "unexpected lack of error"
	migrationsFolder      = "migrations"
	databaseFolder        = "database"
	fakeExchangeName      = "fake"
)

var (
	errExpectedTestError = errors.New("expected test error")
	testExchangeCounter  common.Counter
)

func newUniqueFakeExchangeName() string {
	return fmt.Sprintf("%s-%d", fakeExchangeName, testExchangeCounter.IncrementAndGet())
}

// fExchange is a fake exchange with function overrides
// we're not testing an actual exchange's implemented functions
type fExchange struct {
	exchange.IBotExchange
}

func (f fExchange) GetFuturesPositionSummary(context.Context, *futures.PositionSummaryRequest) (*futures.PositionSummary, error) {
	leet := decimal.NewFromInt(1337)
	return &futures.PositionSummary{
		MaintenanceMarginRequirement: leet,
		InitialMarginRequirement:     leet,
		EstimatedLiquidationPrice:    leet,
		CollateralUsed:               leet,
		MarkPrice:                    leet,
		CurrentSize:                  leet,
		AverageOpenPrice:             leet,
		UnrealisedPNL:                leet,
		MaintenanceMarginFraction:    leet,
		FreeCollateral:               leet,
		TotalCollateral:              leet,
	}, nil
}

func (f fExchange) ChangePositionMargin(_ context.Context, req *margin.PositionChangeRequest) (*margin.PositionChangeResponse, error) {
	return &margin.PositionChangeResponse{
		Exchange:        f.GetName(),
		Pair:            req.Pair,
		Asset:           req.Asset,
		AllocatedMargin: req.NewAllocatedMargin,
		MarginType:      req.MarginType,
	}, nil
}

func (f fExchange) SetLeverage(_ context.Context, _ asset.Item, _ currency.Pair, _ margin.Type, _ float64, _ order.Side) error {
	return nil
}

func (f fExchange) GetLeverage(_ context.Context, _ asset.Item, _ currency.Pair, _ margin.Type, _ order.Side) (float64, error) {
	return 1337, nil
}

func (f fExchange) SetMarginType(_ context.Context, _ asset.Item, _ currency.Pair, _ margin.Type) error {
	return nil
}

func (f fExchange) SetCollateralMode(_ context.Context, _ asset.Item, _ collateral.Mode) error {
	return nil
}

func (f fExchange) GetOpenInterest(_ context.Context, k ...key.PairAsset) ([]futures.OpenInterest, error) {
	if len(k) > 0 {
		return []futures.OpenInterest{
			{
				Key:          key.NewExchangeAssetPair(f.GetName(), k[0].Asset, k[0].Pair()),
				OpenInterest: 1337,
			},
		}, nil
	}
	return nil, nil
}

func (f fExchange) GetCollateralMode(_ context.Context, _ asset.Item) (collateral.Mode, error) {
	return collateral.SingleMode, nil
}

func (f fExchange) GetFuturesPositionOrders(_ context.Context, req *futures.PositionsRequest) ([]futures.PositionResponse, error) {
	id := uuid.NewV4()
	resp := make([]futures.PositionResponse, len(req.Pairs))
	tt := time.Now()
	for i := range req.Pairs {
		resp[i] = futures.PositionResponse{
			Asset: req.Asset,
			Pair:  req.Pairs[i],
			Orders: []order.Detail{
				{
					Exchange:        f.GetName(),
					Price:           1337,
					Amount:          1337,
					Fee:             0.25,
					FeeAsset:        currency.USDT,
					InternalOrderID: id,
					OrderID:         "1337",
					ClientOrderID:   "1337",
					Type:            order.Market,
					Side:            order.Short,
					Status:          order.Open,
					AssetType:       req.Asset,
					Date:            tt,
					CloseTime:       tt,
					LastUpdated:     tt,
					Pair:            req.Pairs[i],
				},
			},
		}
	}
	return resp, nil
}

func (f fExchange) GetLatestFundingRates(_ context.Context, request *fundingrate.LatestRateRequest) ([]fundingrate.LatestRateResponse, error) {
	leet := decimal.NewFromInt(1337)
	return []fundingrate.LatestRateResponse{
		{
			Exchange: f.GetName(),
			Asset:    request.Asset,
			Pair:     request.Pair,
			LatestRate: fundingrate.Rate{
				Time:    time.Now(),
				Rate:    leet,
				Payment: leet,
			},
			PredictedUpcomingRate: fundingrate.Rate{
				Time:    time.Now(),
				Rate:    leet,
				Payment: leet,
			},
			TimeOfNextRate: time.Now(),
		},
	}, nil
}

func (f fExchange) GetHistoricalFundingRates(_ context.Context, request *fundingrate.HistoricalRatesRequest) (*fundingrate.HistoricalRates, error) {
	leet := decimal.NewFromInt(1337)
	return &fundingrate.HistoricalRates{
		Exchange:  f.GetName(),
		Asset:     request.Asset,
		Pair:      request.Pair,
		StartDate: request.StartDate,
		EndDate:   request.EndDate,
		LatestRate: fundingrate.Rate{
			Time:    request.EndDate,
			Rate:    leet,
			Payment: leet,
		},
		PredictedUpcomingRate: fundingrate.Rate{
			Time:    request.EndDate,
			Rate:    leet,
			Payment: leet,
		},
		FundingRates: []fundingrate.Rate{
			{
				Time:    request.EndDate,
				Rate:    leet,
				Payment: leet,
			},
		},
		PaymentSum: leet,
	}, nil
}

func (f fExchange) GetHistoricCandles(_ context.Context, p currency.Pair, a asset.Item, interval kline.Interval, timeStart, _ time.Time) (*kline.Item, error) {
	return &kline.Item{
		Exchange: fakeExchangeName,
		Pair:     p,
		Asset:    a,
		Interval: interval,
		Candles: []kline.Candle{
			{
				Time:   timeStart,
				Open:   1337,
				High:   1337,
				Low:    1337,
				Close:  1337,
				Volume: 1337,
			},
		},
	}, nil
}

func generateCandles(amount int, timeStart time.Time, interval kline.Interval) []kline.Candle {
	candy := make([]kline.Candle, amount)
	for x := range amount {
		candy[x] = kline.Candle{
			Time:   timeStart,
			Open:   1337,
			High:   1337,
			Low:    1337,
			Close:  1337,
			Volume: 1337,
		}
		timeStart = timeStart.Add(interval.Duration())
	}
	return candy
}

func (f fExchange) GetHistoricCandlesExtended(_ context.Context, p currency.Pair, a asset.Item, interval kline.Interval, timeStart, _ time.Time) (*kline.Item, error) {
	if interval == 0 {
		return nil, errExpectedTestError
	}
	return &kline.Item{
		Exchange: fakeExchangeName,
		Pair:     p,
		Asset:    a,
		Interval: interval,
		Candles:  generateCandles(33, timeStart, interval),
	}, nil
}

func (f fExchange) GetCurrencyTradeURL(_ context.Context, _ asset.Item, _ currency.Pair) (string, error) {
	return "https://google.com", nil
}

func (f fExchange) GetMarginRatesHistory(context.Context, *margin.RateHistoryRequest) (*margin.RateHistoryResponse, error) {
	leet := decimal.NewFromInt(1337)
	rates := []margin.Rate{
		{
			Time:             time.Now(),
			MarketBorrowSize: leet,
			HourlyRate:       leet,
			HourlyBorrowRate: leet,
			LendingPayment: margin.LendingPayment{
				Payment: leet,
				Size:    leet,
			},
			BorrowCost: margin.BorrowCost{
				Cost: leet,
				Size: leet,
			},
		},
	}
	resp := &margin.RateHistoryResponse{
		Rates:              rates,
		SumBorrowCosts:     leet,
		AverageBorrowSize:  leet,
		SumLendingPayments: leet,
		AverageLendingSize: leet,
		PredictedRate:      rates[0],
		TakerFeeRate:       leet,
	}

	return resp, nil
}

func (f fExchange) GetCachedTicker(p currency.Pair, a asset.Item) (*ticker.Price, error) {
	return &ticker.Price{
		Last:         1337,
		High:         1337,
		Low:          1337,
		Bid:          1337,
		Ask:          1337,
		BaseVolume:   1337,
		QuoteVolume:  1337,
		Open:         1337,
		Close:        1337,
		Pair:         p,
		ExchangeName: f.GetName(),
		AssetType:    a,
		LastUpdated:  time.Now(),
	}, nil
}

// GetCachedSubAccounts overrides testExchange's fetch account info function to do the bare minimum required with no API calls or credentials required
// Only returns balances for creds with a SubAccount populated
func (f fExchange) GetCachedSubAccounts(ctx context.Context, a asset.Item) (accounts.SubAccounts, error) {
	creds, err := f.GetCredentials(ctx)
	if err != nil {
		return nil, err
	}
	if creds.SubAccount == "" {
		return nil, fmt.Errorf("%w for %s credentials %s asset %s", accounts.ErrNoBalances, f.GetName(), creds, a)
	}
	return accounts.SubAccounts{{
		ID: creds.SubAccount,
		Balances: accounts.CurrencyBalances{
			currency.USD: {Currency: currency.USD, Total: 1337},
			currency.BTC: {Currency: currency.BTC, Total: 13337},
		},
	}}, nil
}

// GetCachedCurrencyBalances overrides testExchange's fetch account info function to do the bare minimum required with no API calls or credentials required
// Only returns balances for creds with a SubAccount populated
func (f fExchange) GetCachedCurrencyBalances(ctx context.Context, a asset.Item) (accounts.CurrencyBalances, error) {
	subAccts, err := f.GetCachedSubAccounts(ctx, a)
	if err != nil {
		return nil, err
	}
	return subAccts[0].Balances, nil
}

// CalculateTotalCollateral overrides testExchange's CalculateTotalCollateral function
func (f fExchange) CalculateTotalCollateral(context.Context, *futures.TotalCollateralCalculator) (*futures.TotalCollateralResponse, error) {
	return &futures.TotalCollateralResponse{
		CollateralCurrency:             currency.USD,
		AvailableMaintenanceCollateral: decimal.NewFromInt(1338),
		AvailableCollateral:            decimal.NewFromInt(1337),
		UsedBreakdown: &collateral.UsedBreakdown{
			LockedInStakes:                  decimal.NewFromInt(3),
			LockedInNFTBids:                 decimal.NewFromInt(3),
			LockedInFeeVoucher:              decimal.NewFromInt(3),
			LockedInSpotMarginFundingOffers: decimal.NewFromInt(3),
			LockedInSpotOrders:              decimal.NewFromInt(3),
			LockedAsCollateral:              decimal.NewFromInt(3),
		},
		BreakdownByCurrency: []collateral.ByCurrency{
			{
				Currency:               currency.USD,
				TotalFunds:             decimal.NewFromInt(1330),
				CollateralContribution: decimal.NewFromInt(1330),
				ScaledCurrency:         currency.USD,
			},
			{
				Currency:   currency.DOGE,
				TotalFunds: decimal.NewFromInt(1000),
				ScaledUsed: decimal.NewFromInt(6),
				ScaledUsedBreakdown: &collateral.UsedBreakdown{
					LockedInStakes:                  decimal.NewFromInt(1),
					LockedInNFTBids:                 decimal.NewFromInt(1),
					LockedInFeeVoucher:              decimal.NewFromInt(1),
					LockedInSpotMarginFundingOffers: decimal.NewFromInt(1),
					LockedInSpotOrders:              decimal.NewFromInt(1),
					LockedAsCollateral:              decimal.NewFromInt(1),
				},
				CollateralContribution: decimal.NewFromInt(4),
				ScaledCurrency:         currency.USD,
			},
			{
				Currency:               currency.XRP,
				TotalFunds:             decimal.NewFromInt(1333333333333337),
				CollateralContribution: decimal.NewFromInt(-3),
				ScaledCurrency:         currency.USD,
			},
		},
	}, nil
}

// UpdateAccountBalances overrides testExchange's update account info function
// to do the bare minimum required with no API calls or credentials required
func (f fExchange) UpdateAccountBalances(_ context.Context, a asset.Item) (accounts.SubAccounts, error) {
	if a == asset.Futures {
		return accounts.SubAccounts{}, asset.ErrNotSupported
	}
	return accounts.SubAccounts{accounts.NewSubAccount(a, "1337")}, nil
}

// GetCurrencyStateSnapshot overrides interface function
func (f fExchange) GetCurrencyStateSnapshot() ([]currencystate.Snapshot, error) {
	return []currencystate.Snapshot{
		{
			Code:  currency.BTC,
			Asset: asset.Spot,
		},
	}, nil
}

// CanTradePair overrides interface function
func (f fExchange) CanTradePair(_ currency.Pair, _ asset.Item) error {
	return nil
}

// CanTrade overrides interface function
func (f fExchange) CanTrade(_ currency.Code, _ asset.Item) error {
	return nil
}

// CanWithdraw overrides interface function
func (f fExchange) CanWithdraw(_ currency.Code, _ asset.Item) error {
	return nil
}

// CanDeposit overrides interface function
func (f fExchange) CanDeposit(_ currency.Code, _ asset.Item) error {
	return nil
}

// RPCTestSetup sets up everything required to run any function inside rpcserver
// Only use if you require a database, this makes tests slow
func RPCTestSetup(t *testing.T) *Engine {
	t.Helper()
	var err error
	dbConf := database.Config{
		Enabled:  true,
		Driver:   database.DBSQLite3,
		Host:     "localhost",
		Database: "test123.db",
	}
	engerino := new(Engine)
	dbm, err := SetupDatabaseConnectionManager(&dbConf)
	if err != nil {
		t.Fatal(err)
	}
	dbm.dbConn.DataPath = t.TempDir()
	engerino.DatabaseManager = dbm
	var wg sync.WaitGroup
	err = dbm.Start(&wg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		err = dbm.Stop()
		if err != nil {
			t.Fatal(err)
		}
	})

	engerino.Config = &config.Config{}
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	cp := currency.NewBTCUSD()
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Uppercase: true},
		RequestFormat: &currency.PairFormat{Uppercase: true},
	}
	err = em.Add(testexch.OfflineIfMocked(exch))
	require.NoError(t, err)

	exch, err = em.NewExchangeByName("Binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b = exch.GetBase()
	cp = currency.NewBTCUSDT()
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Uppercase: true},
		RequestFormat: &currency.PairFormat{Uppercase: true},
	}
	err = em.Add(testexch.OfflineIfMocked(exch))
	require.NoError(t, err)

	engerino.ExchangeManager = em

	engerino.Config.Database = dbConf
	engerino.DatabaseManager, err = SetupDatabaseConnectionManager(&engerino.Config.Database)
	if err != nil {
		log.Fatal(err)
	}
	err = engerino.DatabaseManager.Start(&engerino.ServicesWG)
	if err != nil {
		log.Fatal(err)
	}
	path := filepath.Join("..", databaseFolder, migrationsFolder)
	err = goose.Run("up", database.DB.SQL, repository.GetSQLDialect(), path, "")
	if err != nil {
		t.Fatalf("failed to run migrations %v", err)
	}
	uuider := uuid.NewV4()
	uuider2 := uuid.NewV4()
	err = dbexchange.InsertMany([]dbexchange.Details{{Name: testExchange, UUID: uuider}, {Name: "Binance", UUID: uuider2}})
	if err != nil {
		t.Fatalf("failed to insert exchange %v", err)
	}

	return engerino
}

func CleanRPCTest(t *testing.T, engerino *Engine) {
	t.Helper()
	err := engerino.DatabaseManager.Stop()
	if err != nil {
		t.Error(err)
		return
	}
	err = os.Remove(filepath.Join(engerino.DatabaseManager.dbConn.DataPath, engerino.DatabaseManager.cfg.Database))
	if err != nil {
		t.Error(err)
	}
}

func TestGetSavedTrades(t *testing.T) {
	engerino := RPCTestSetup(t)
	defer CleanRPCTest(t, engerino)
	s := RPCServer{Engine: engerino}
	_, err := s.GetSavedTrades(t.Context(), &gctrpc.GetSavedTradesRequest{})
	assert.ErrorIs(t, err, errInvalidArguments)

	_, err = s.GetSavedTrades(t.Context(), &gctrpc.GetSavedTradesRequest{
		Exchange: fakeExchangeName,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType: asset.Spot.String(),
		Start:     time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:       time.Date(2020, 1, 1, 1, 1, 1, 1, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
	})
	assert.ErrorIs(t, err, ErrExchangeNotFound)

	_, err = s.GetSavedTrades(t.Context(), &gctrpc.GetSavedTradesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType: asset.Spot.String(),
		Start:     time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:       time.Date(2020, 1, 1, 1, 1, 1, 1, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
	})
	if err == nil {
		t.Error(unexpectedLackOfError)
		return
	}
	if err.Error() != "request for Bitstamp spot trade data between 2019-11-30 00:00:00 UTC and 2020-01-01 01:01:01 UTC and returned no results" {
		t.Error(err)
	}
	err = sqltrade.Insert(sqltrade.Data{
		Timestamp: time.Date(2020, 0, 0, 0, 0, 1, 0, time.UTC),
		Exchange:  testExchange,
		Base:      currency.BTC.String(),
		Quote:     currency.USD.String(),
		AssetType: asset.Spot.String(),
		Price:     1337,
		Amount:    1337,
		Side:      order.Buy.String(),
	})
	if err != nil {
		t.Error(err)
		return
	}
	_, err = s.GetSavedTrades(t.Context(), &gctrpc.GetSavedTradesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType: asset.Spot.String(),
		Start:     time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:       time.Date(2020, 1, 1, 1, 1, 1, 1, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
	})
	if err != nil {
		t.Error(err)
	}
}

func TestConvertTradesToCandles(t *testing.T) {
	engerino := RPCTestSetup(t)
	defer CleanRPCTest(t, engerino)
	s := RPCServer{Engine: engerino}
	// bad param test
	_, err := s.ConvertTradesToCandles(t.Context(), &gctrpc.ConvertTradesToCandlesRequest{})
	assert.ErrorIs(t, err, errInvalidArguments)

	// bad exchange test
	_, err = s.ConvertTradesToCandles(t.Context(), &gctrpc.ConvertTradesToCandlesRequest{
		Exchange: "faker",
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType:    asset.Spot.String(),
		Start:        time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:          time.Date(2020, 0, 0, 1, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		TimeInterval: int64(kline.OneHour.Duration()),
	})
	assert.ErrorIs(t, err, ErrExchangeNotFound)

	// no trades test
	_, err = s.ConvertTradesToCandles(t.Context(), &gctrpc.ConvertTradesToCandlesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType:    asset.Spot.String(),
		Start:        time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:          time.Date(2020, 0, 0, 1, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		TimeInterval: int64(kline.OneHour.Duration()),
	})
	assert.ErrorIs(t, err, errNoTrades)

	// add a trade
	err = sqltrade.Insert(sqltrade.Data{
		Timestamp: time.Date(2020, 0, 0, 0, 30, 0, 0, time.UTC),
		Exchange:  testExchange,
		Base:      currency.BTC.String(),
		Quote:     currency.USD.String(),
		AssetType: asset.Spot.String(),
		Price:     1337,
		Amount:    1337,
		Side:      order.Buy.String(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// get candle from one trade
	var candles *gctrpc.GetHistoricCandlesResponse
	candles, err = s.ConvertTradesToCandles(t.Context(), &gctrpc.ConvertTradesToCandlesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType:    asset.Spot.String(),
		Start:        time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:          time.Date(2020, 0, 0, 1, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		TimeInterval: int64(kline.OneHour.Duration()),
	})
	if err != nil {
		t.Error(err)
	}
	if len(candles.Candle) == 0 {
		t.Error("no candles returned")
	}

	// save generated candle to database
	_, err = s.ConvertTradesToCandles(t.Context(), &gctrpc.ConvertTradesToCandlesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType:    asset.Spot.String(),
		Start:        time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:          time.Date(2020, 0, 0, 1, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		TimeInterval: int64(kline.OneHour.Duration()),
		Sync:         true,
	})
	if err != nil {
		t.Error(err)
	}

	// forcefully remove previous candle and insert a new one
	_, err = s.ConvertTradesToCandles(t.Context(), &gctrpc.ConvertTradesToCandlesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType:    asset.Spot.String(),
		Start:        time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:          time.Date(2020, 0, 0, 1, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		TimeInterval: int64(kline.OneHour.Duration()),
		Sync:         true,
		Force:        true,
	})
	if err != nil {
		t.Error(err)
	}

	// load the saved candle to verify that it was overwritten
	candles, err = s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType:    asset.Spot.String(),
		Start:        time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:          time.Date(2020, 0, 0, 1, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		TimeInterval: int64(kline.OneHour.Duration()),
		UseDb:        true,
	})
	if err != nil {
		t.Error(err)
	}

	if len(candles.Candle) != 1 {
		t.Error("expected only one candle")
	}
}

func TestGetHistoricCandles(t *testing.T) {
	engerino := RPCTestSetup(t)
	defer CleanRPCTest(t, engerino)
	s := RPCServer{Engine: engerino}
	// error checks
	defaultStart := time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC)
	defaultEnd := time.Date(2020, 0, 0, 1, 0, 0, 0, time.UTC)
	cp := currency.NewBTCUSD()
	_, err := s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
		Exchange: "",
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		Start:     defaultStart.Format(common.SimpleTimeFormatWithTimezone),
		End:       defaultEnd.Format(common.SimpleTimeFormatWithTimezone),
		AssetType: asset.Spot.String(),
	})
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	_, err = s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
		Exchange: "bruh",
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		Start:     defaultStart.Format(common.SimpleTimeFormatWithTimezone),
		End:       defaultEnd.Format(common.SimpleTimeFormatWithTimezone),
		AssetType: asset.Spot.String(),
	})
	assert.ErrorIs(t, err, ErrExchangeNotFound)

	_, err = s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
		Exchange:  testExchange,
		Start:     defaultStart.Format(common.SimpleTimeFormatWithTimezone),
		End:       defaultEnd.Format(common.SimpleTimeFormatWithTimezone),
		Pair:      nil,
		AssetType: asset.Spot.String(),
	})
	assert.ErrorIs(t, err, errCurrencyPairUnset)

	_, err = s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Base:  currency.BTC.String(),
			Quote: currency.USD.String(),
		},
		Start: "2020-01-02 15:04:05 UTC",
		End:   "2020-01-02 15:04:05 UTC",
	})
	assert.ErrorIs(t, err, common.ErrStartEqualsEnd)

	var results *gctrpc.GetHistoricCandlesResponse
	// default run
	results, err = s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		Start:        defaultStart.Format(common.SimpleTimeFormatWithTimezone),
		End:          defaultEnd.Format(common.SimpleTimeFormatWithTimezone),
		AssetType:    asset.Spot.String(),
		TimeInterval: int64(kline.OneHour.Duration()),
	})
	require.NoError(t, err)
	if len(results.Candle) == 0 {
		t.Error("expected results")
	}

	// sync run
	results, err = s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		AssetType:    asset.Spot.String(),
		Start:        defaultStart.Format(common.SimpleTimeFormatWithTimezone),
		End:          defaultEnd.Format(common.SimpleTimeFormatWithTimezone),
		TimeInterval: int64(kline.OneHour.Duration()),
		Sync:         true,
		ExRequest:    true,
	})
	require.NoError(t, err)
	if len(results.Candle) == 0 {
		t.Error("expected results")
	}

	// db run
	results, err = s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		AssetType:    asset.Spot.String(),
		Start:        defaultStart.Format(common.SimpleTimeFormatWithTimezone),
		End:          defaultEnd.Format(common.SimpleTimeFormatWithTimezone),
		TimeInterval: int64(kline.OneHour.Duration()),
		UseDb:        true,
	})
	require.NoError(t, err)
	if len(results.Candle) == 0 {
		t.Error("expected results")
	}
	err = trade.SaveTradesToDatabase(trade.Data{
		TID:          "test123",
		Exchange:     testExchange,
		CurrencyPair: cp,
		AssetType:    asset.Spot,
		Price:        1337,
		Amount:       1337,
		Side:         order.Buy,
		Timestamp:    time.Date(2020, 0, 0, 2, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Error(err)
		return
	}
	// db run including trades
	results, err = s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		AssetType:             asset.Spot.String(),
		Start:                 defaultStart.Format(common.SimpleTimeFormatWithTimezone),
		End:                   time.Date(2020, 0, 0, 3, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		TimeInterval:          int64(kline.OneHour.Duration()),
		UseDb:                 true,
		FillMissingWithTrades: true,
	})
	require.NoError(t, err)
	if results.Candle[len(results.Candle)-1].Close != 1337 {
		t.Error("expected fancy new candle based off fancy new trade data")
	}
}

func TestFindMissingSavedTradeIntervals(t *testing.T) {
	engerino := RPCTestSetup(t)
	defer CleanRPCTest(t, engerino)
	s := RPCServer{Engine: engerino}
	// bad request checks
	_, err := s.FindMissingSavedTradeIntervals(t.Context(), &gctrpc.FindMissingTradePeriodsRequest{})
	if err == nil {
		t.Error("expected error")
		return
	}
	require.ErrorIs(t, err, errInvalidArguments)
	cp := currency.NewBTCUSD()
	// no data found response
	defaultStart := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).UTC()
	defaultEnd := time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC).UTC()
	var resp *gctrpc.FindMissingIntervalsResponse
	resp, err = s.FindMissingSavedTradeIntervals(t.Context(), &gctrpc.FindMissingTradePeriodsRequest{
		ExchangeName: testExchange,
		AssetType:    asset.Spot.String(),
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		Start: defaultStart.UTC().Format(common.SimpleTimeFormatWithTimezone),
		End:   defaultEnd.UTC().Format(common.SimpleTimeFormatWithTimezone),
	})
	if err != nil {
		t.Error(err)
	}
	if resp.Status == "" {
		t.Errorf("expected a status message")
	}
	// one trade response
	err = trade.SaveTradesToDatabase(trade.Data{
		TID:          "test1234",
		Exchange:     testExchange,
		CurrencyPair: cp,
		AssetType:    asset.Spot,
		Price:        1337,
		Amount:       1337,
		Side:         order.Buy,
		Timestamp:    time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Error(err)
		return
	}

	resp, err = s.FindMissingSavedTradeIntervals(t.Context(), &gctrpc.FindMissingTradePeriodsRequest{
		ExchangeName: testExchange,
		AssetType:    asset.Spot.String(),
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		Start: defaultStart.In(time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:   defaultEnd.In(time.UTC).Format(common.SimpleTimeFormatWithTimezone),
	})
	if err != nil {
		t.Error(err)
	}
	if len(resp.MissingPeriods) != 2 {
		t.Errorf("expected 2 missing period, received: %v", len(resp.MissingPeriods))
	}

	// two trades response
	err = trade.SaveTradesToDatabase(trade.Data{
		TID:          "test123",
		Exchange:     testExchange,
		CurrencyPair: cp,
		AssetType:    asset.Spot,
		Price:        1337,
		Amount:       1337,
		Side:         order.Buy,
		Timestamp:    time.Date(2020, 1, 1, 13, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Error(err)
		return
	}

	resp, err = s.FindMissingSavedTradeIntervals(t.Context(), &gctrpc.FindMissingTradePeriodsRequest{
		ExchangeName: testExchange,
		AssetType:    asset.Spot.String(),
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		Start: defaultStart.In(time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:   defaultEnd.In(time.UTC).Format(common.SimpleTimeFormatWithTimezone),
	})
	if err != nil {
		t.Error(err)
	}
	if len(resp.MissingPeriods) != 2 {
		t.Errorf("expected 2 missing periods, received: %v", len(resp.MissingPeriods))
	}
}

func TestFindMissingSavedCandleIntervals(t *testing.T) {
	engerino := RPCTestSetup(t)
	defer CleanRPCTest(t, engerino)
	s := RPCServer{Engine: engerino}
	// bad request checks
	_, err := s.FindMissingSavedCandleIntervals(t.Context(), &gctrpc.FindMissingCandlePeriodsRequest{})
	if err == nil {
		t.Error("expected error")
		return
	}
	require.ErrorIs(t, err, errInvalidArguments)
	cp := currency.NewBTCUSD()
	// no data found response
	defaultStart := time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC)
	defaultEnd := time.Date(2020, 0, 0, 4, 0, 0, 0, time.UTC)
	var resp *gctrpc.FindMissingIntervalsResponse
	_, err = s.FindMissingSavedCandleIntervals(t.Context(), &gctrpc.FindMissingCandlePeriodsRequest{
		ExchangeName: testExchange,
		AssetType:    asset.Spot.String(),
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		Interval: int64(time.Hour),
		Start:    defaultStart.Format(common.SimpleTimeFormatWithTimezone),
		End:      defaultEnd.Format(common.SimpleTimeFormatWithTimezone),
	})
	if err != nil && err.Error() != "no candle data found: Bitstamp BTC USD 3600 spot" {
		t.Error(err)
		return
	}

	// one candle missing periods response
	_, err = kline.StoreInDatabase(&kline.Item{
		Exchange: testExchange,
		Pair:     cp,
		Asset:    asset.Spot,
		Interval: kline.OneHour,
		Candles: []kline.Candle{
			{
				Time:   time.Date(2020, 0, 0, 0, 30, 0, 0, time.UTC),
				Open:   1337,
				High:   1337,
				Low:    1337,
				Close:  1337,
				Volume: 1337,
			},
		},
	}, false)
	if err != nil {
		t.Error(err)
		return
	}

	_, err = s.FindMissingSavedCandleIntervals(t.Context(), &gctrpc.FindMissingCandlePeriodsRequest{
		ExchangeName: testExchange,
		AssetType:    asset.Spot.String(),
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		Interval: int64(time.Hour),
		Start:    defaultStart.Format(common.SimpleTimeFormatWithTimezone),
		End:      defaultEnd.Format(common.SimpleTimeFormatWithTimezone),
	})
	if err != nil {
		t.Error(err)
	}

	// two candle missing periods response
	_, err = kline.StoreInDatabase(&kline.Item{
		Exchange: testExchange,
		Pair:     cp,
		Asset:    asset.Spot,
		Interval: kline.OneHour,
		Candles: []kline.Candle{
			{
				Time:   time.Date(2020, 0, 0, 2, 45, 0, 0, time.UTC),
				Open:   1337,
				High:   1337,
				Low:    1337,
				Close:  1337,
				Volume: 1337,
			},
		},
	}, false)
	if err != nil {
		t.Error(err)
		return
	}

	resp, err = s.FindMissingSavedCandleIntervals(t.Context(), &gctrpc.FindMissingCandlePeriodsRequest{
		ExchangeName: testExchange,
		AssetType:    asset.Spot.String(),
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		Interval: int64(time.Hour),
		Start:    defaultStart.Format(common.SimpleTimeFormatWithTimezone),
		End:      defaultEnd.Format(common.SimpleTimeFormatWithTimezone),
	})
	if err != nil {
		t.Error(err)
	}
	if len(resp.MissingPeriods) != 2 {
		t.Errorf("expected 2 missing periods, received: %v", len(resp.MissingPeriods))
	}
}

func TestSetExchangeTradeProcessing(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Config = &config.Exchange{
		Features: &config.FeaturesConfig{Enabled: config.FeaturesEnabledConfig{SaveTradeData: false}},
	}
	err = em.Add(exch)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	_, err = s.SetExchangeTradeProcessing(t.Context(), &gctrpc.SetExchangeTradeProcessingRequest{Exchange: testExchange, Status: true})
	if err != nil {
		t.Error(err)
		return
	}
	if !b.IsSaveTradeDataEnabled() {
		t.Error("expected true")
	}
	_, err = s.SetExchangeTradeProcessing(t.Context(), &gctrpc.SetExchangeTradeProcessingRequest{Exchange: testExchange, Status: false})
	if err != nil {
		t.Error(err)
		return
	}
	if b.IsSaveTradeDataEnabled() {
		t.Error("expected false")
	}
}

func TestGetRecentTrades(t *testing.T) {
	engerino := RPCTestSetup(t)
	defer CleanRPCTest(t, engerino)
	s := RPCServer{Engine: engerino}
	_, err := s.GetRecentTrades(t.Context(), &gctrpc.GetSavedTradesRequest{})
	assert.ErrorIs(t, err, errInvalidArguments)

	_, err = s.GetRecentTrades(t.Context(), &gctrpc.GetSavedTradesRequest{
		Exchange: fakeExchangeName,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType: asset.Spot.String(),
		Start:     time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:       time.Date(2020, 0, 0, 1, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
	})
	assert.ErrorIs(t, err, ErrExchangeNotFound)

	_, err = s.GetRecentTrades(t.Context(), &gctrpc.GetSavedTradesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType: asset.Spot.String(),
	})
	if err != nil {
		t.Error(err)
	}
}

// dummyServer implements a basic RPC server interface for deployment in a test
// when streaming occurs, so we can deliver a context value.
type dummyServer struct{}

func (d *dummyServer) Send(*gctrpc.SavedTradesResponse) error { return nil }
func (d *dummyServer) SetHeader(metadata.MD) error            { return nil }
func (d *dummyServer) SendHeader(metadata.MD) error           { return nil }
func (d *dummyServer) SetTrailer(metadata.MD)                 {}
func (d *dummyServer) Context() context.Context               { return context.Background() }
func (d *dummyServer) SendMsg(_ any) error                    { return nil }
func (d *dummyServer) RecvMsg(_ any) error                    { return nil }

func TestGetHistoricTrades(t *testing.T) {
	engerino := RPCTestSetup(t)
	defer CleanRPCTest(t, engerino)
	s := RPCServer{Engine: engerino}
	err := s.GetHistoricTrades(&gctrpc.GetSavedTradesRequest{}, nil)
	assert.ErrorIs(t, err, errInvalidArguments)

	err = s.GetHistoricTrades(&gctrpc.GetSavedTradesRequest{
		Exchange: fakeExchangeName,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType: asset.Spot.String(),
		Start:     time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:       time.Date(2020, 0, 0, 1, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
	}, nil)
	assert.ErrorIs(t, err, ErrExchangeNotFound)

	err = s.GetHistoricTrades(&gctrpc.GetSavedTradesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
		},
		AssetType: asset.Spot.String(),
		Start:     time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		End:       time.Date(2020, 0, 0, 1, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
	}, &dummyServer{})
	if err != common.ErrFunctionNotSupported {
		t.Error(err)
	}
}

func TestGetAccountBalances(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err)
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{AssetEnabled: true}
	fakeExchange := fExchange{IBotExchange: exch}
	err = em.Add(fakeExchange)
	require.NoError(t, err)
	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "fakerino", Secret: "supafake", SubAccount: "42"})
	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	_, err = s.GetAccountBalances(ctx, &gctrpc.GetAccountBalancesRequest{Exchange: fakeExchangeName, AssetType: asset.Spot.String()})
	assert.NoError(t, err)
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err)
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{AssetEnabled: true}
	fakeExchange := fExchange{IBotExchange: exch}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "fakerino", Secret: "supafake", SubAccount: "42"})
	_, err = s.GetAccountBalances(ctx, &gctrpc.GetAccountBalancesRequest{Exchange: fakeExchangeName, AssetType: asset.Spot.String()})
	assert.NoError(t, err)

	_, err = s.UpdateAccountBalances(ctx, &gctrpc.GetAccountBalancesRequest{Exchange: fakeExchangeName, AssetType: asset.Futures.String()})
	assert.ErrorIs(t, err, currency.ErrAssetNotFound)

	_, err = s.UpdateAccountBalances(ctx, &gctrpc.GetAccountBalancesRequest{Exchange: fakeExchangeName, AssetType: asset.Spot.String()})
	assert.NoError(t, err)
}

func TestAccountBalanceResp(t *testing.T) {
	t.Parallel()

	now := time.Now()
	subAccts := accounts.SubAccounts{
		{
			ID: "sub1",
			Balances: accounts.CurrencyBalances{
				currency.BTC: {
					Total:     1.5,
					Free:      1.0,
					Hold:      0.5,
					UpdatedAt: now,
				},
				currency.ETH: {
					Total:                  0,
					Hold:                   0,
					Free:                   0,
					AvailableWithoutBorrow: 0,
					Borrowed:               0,
					UpdatedAt:              now,
				},
				currency.USDT: {
					Borrowed:  50,
					UpdatedAt: now,
				},
				currency.DOGE: {
					AvailableWithoutBorrow: 10,
					UpdatedAt:              now,
				},
			},
		},
		{
			ID: "sub2",
			Balances: accounts.CurrencyBalances{
				currency.LTC: {
					Total: 0,
				},
			},
		},
	}

	resp := accountBalanceResp("Binance", subAccts)
	require.NotNil(t, resp)
	assert.Equal(t, "Binance", resp.Exchange)
	require.Len(t, resp.Accounts, 2)

	assert.Equal(t, "sub1", resp.Accounts[0].Id)
	require.Len(t, resp.Accounts[0].Currencies, 3)
	currencies := make(map[string]*gctrpc.AccountCurrencyInfo)
	for _, c := range resp.Accounts[0].Currencies {
		currencies[c.Currency] = c
	}
	require.Contains(t, currencies, "BTC", "BTC must be kept")
	assert.Equal(t, 1.5, currencies["BTC"].TotalValue)
	assert.Equal(t, 1.0, currencies["BTC"].Free)
	assert.Equal(t, 0.5, currencies["BTC"].Hold)

	require.Contains(t, currencies, "USDT", "USDT must be kept")
	assert.Equal(t, 50.0, currencies["USDT"].Borrowed)

	require.Contains(t, currencies, "DOGE", "DOGE must be kept")
	assert.Equal(t, 10.0, currencies["DOGE"].FreeWithoutBorrow)

	assert.NotContains(t, currencies, "ETH")

	assert.Equal(t, "sub2", resp.Accounts[1].Id)
	assert.Empty(t, resp.Accounts[1].Currencies)

	updatedAt := time.Date(2026, 11, 16, 1, 2, 3, 4, time.UTC)
	for _, tc := range []struct {
		name    string
		balance accounts.Balance
		kept    bool
	}{
		{name: "total only is kept", balance: accounts.Balance{Total: 2}, kept: true},
		{name: "hold only is kept", balance: accounts.Balance{Hold: 3}, kept: true},
		{name: "free only is kept", balance: accounts.Balance{Free: 4}, kept: true},
		{name: "available without borrow only is kept", balance: accounts.Balance{AvailableWithoutBorrow: 5}, kept: true},
		{name: "borrowed only is kept", balance: accounts.Balance{Borrowed: 6}, kept: true},
		{name: "negative total only is kept", balance: accounts.Balance{Total: -2}, kept: true},
		{name: "negative hold only is kept", balance: accounts.Balance{Hold: -3}, kept: true},
		{name: "negative free only is kept", balance: accounts.Balance{Free: -4}, kept: true},
		{name: "negative available without borrow only is kept", balance: accounts.Balance{AvailableWithoutBorrow: -5}, kept: true},
		{name: "negative borrowed only is kept", balance: accounts.Balance{Borrowed: -6}, kept: true},
		{name: "all zero amounts are left out", balance: accounts.Balance{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.balance.Currency = currency.XRP
			tc.balance.UpdatedAt = updatedAt
			resp := accountBalanceResp("Binance", accounts.SubAccounts{{Balances: accounts.CurrencyBalances{currency.XRP: tc.balance}}})
			require.Len(t, resp.Accounts, 1, "response must hold one account")
			if !tc.kept {
				assert.Empty(t, resp.Accounts[0].Currencies, "a balance with only zero amounts should be left out")
				return
			}
			require.Len(t, resp.Accounts[0].Currencies, 1, "a balance with a non-zero amount must be kept")
			c := resp.Accounts[0].Currencies[0]
			assert.Equal(t, "XRP", c.Currency, "currency should be XRP")
			assert.Equal(t, tc.balance.Total, c.TotalValue, "total should be mapped")
			assert.Equal(t, tc.balance.Hold, c.Hold, "hold should be mapped")
			assert.Equal(t, tc.balance.Free, c.Free, "free should be mapped")
			assert.Equal(t, tc.balance.AvailableWithoutBorrow, c.FreeWithoutBorrow, "available without borrow should be mapped")
			assert.Equal(t, tc.balance.Borrowed, c.Borrowed, "borrowed should be mapped")
			require.NoError(t, c.UpdatedAt.CheckValid(), "updated at must be a valid timestamp")
			assert.Equal(t, updatedAt, c.UpdatedAt.AsTime(), "updated at should be mapped")
		})
	}

	t.Run("each account keeps its own balances", func(t *testing.T) {
		t.Parallel()
		resp := accountBalanceResp("Binance", accounts.SubAccounts{
			{ID: "first", Balances: accounts.CurrencyBalances{currency.XRP: {Currency: currency.XRP, Total: 7, UpdatedAt: updatedAt}}},
			{ID: "second", Balances: accounts.CurrencyBalances{currency.XRP: {Currency: currency.XRP, Total: 8, UpdatedAt: updatedAt}}},
		})
		require.Len(t, resp.Accounts, 2, "response must hold both accounts")
		for i, total := range []float64{7, 8} {
			require.Lenf(t, resp.Accounts[i].Currencies, 1, "account %d must hold one currency", i)
			assert.Equalf(t, total, resp.Accounts[i].Currencies[0].TotalValue, "account %d total should be its own", i)
		}
	})
}

func TestGetOrders(t *testing.T) {
	t.Parallel()
	exchName := "Binance"
	engerino := &Engine{}
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(exchName)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	cp := currency.NewBTCUSDT()
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Uppercase: true},
		RequestFormat: &currency.PairFormat{Uppercase: true},
	}
	err = em.Add(exch)
	require.NoError(t, err)

	var wg sync.WaitGroup
	om, err := SetupOrderManager(em, engerino.CommunicationsManager, &wg, &config.OrderManager{})
	assert.NoError(t, err)

	om.started.Store(true)
	s := RPCServer{Engine: &Engine{ExchangeManager: em, OrderManager: om}}

	p := &gctrpc.CurrencyPair{
		Delimiter: "-",
		Base:      currency.BTC.String(),
		Quote:     currency.USDT.String(),
	}

	_, err = s.GetOrders(t.Context(), nil)
	assert.ErrorIs(t, err, errInvalidArguments)

	_, err = s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
		AssetType: asset.Spot.String(),
		Pair:      p,
	})
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	_, err = s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange:  "bruh",
		AssetType: asset.Spot.String(),
		Pair:      p,
	})
	assert.ErrorIs(t, err, ErrExchangeNotFound)

	_, err = s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange:  exchName,
		AssetType: asset.Spot.String(),
	})
	assert.ErrorIs(t, err, errCurrencyPairUnset)

	_, err = s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange: exchName,
		Pair:     p,
	})
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange:  exchName,
		AssetType: asset.Spot.String(),
		Pair:      p,
		StartDate: time.Now().UTC().Add(time.Second).Format(common.SimpleTimeFormatWithTimezone),
		EndDate:   time.Now().UTC().Add(-time.Hour).Format(common.SimpleTimeFormatWithTimezone),
	})
	assert.ErrorIs(t, err, common.ErrStartAfterEnd)

	_, err = s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange:  exchName,
		AssetType: asset.Spot.String(),
		Pair:      p,
		StartDate: time.Now().UTC().Add(-time.Hour).Format(common.SimpleTimeFormatWithTimezone),
		EndDate:   time.Now().UTC().Add(time.Hour).Format(common.SimpleTimeFormatWithTimezone),
	})
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty)

	b.SetCredentials(&accounts.Credentials{Key: "test", Secret: "test"})
	b.API.AuthenticatedSupport = true

	_, err = s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange:  exchName,
		AssetType: asset.Spot.String(),
		Pair:      p,
	})
	if err == nil {
		t.Error("expected error")
	}
}

func TestGetOrder(t *testing.T) {
	t.Parallel()
	exchName := "Binance"
	engerino := &Engine{}
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(exchName)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	cp := currency.NewBTCUSDT()
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Uppercase: true},
		RequestFormat: &currency.PairFormat{Uppercase: true},
	}
	err = em.Add(exch)
	require.NoError(t, err)

	var wg sync.WaitGroup
	om, err := SetupOrderManager(em, engerino.CommunicationsManager, &wg, &config.OrderManager{})
	assert.NoError(t, err)

	om.started.Store(true)
	assert.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em, OrderManager: om}}
	p := &gctrpc.CurrencyPair{
		Delimiter: "-",
		Base:      "BTC",
		Quote:     "USDT",
	}

	_, err = s.GetOrder(t.Context(), nil)
	assert.ErrorIs(t, err, errInvalidArguments)

	_, err = s.GetOrder(t.Context(), &gctrpc.GetOrderRequest{
		Exchange: "test123",
		OrderId:  "",
		Pair:     p,
		Asset:    "spot",
	})
	assert.ErrorIs(t, err, ErrExchangeNotFound)

	_, err = s.GetOrder(t.Context(), &gctrpc.GetOrderRequest{
		Exchange: exchName,
		OrderId:  "",
		Pair:     nil,
		Asset:    "",
	})
	assert.ErrorIs(t, err, errCurrencyPairUnset)

	_, err = s.GetOrder(t.Context(), &gctrpc.GetOrderRequest{
		Exchange: exchName,
		OrderId:  "",
		Pair:     p,
		Asset:    "",
	})
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = s.GetOrder(t.Context(), &gctrpc.GetOrderRequest{
		Exchange: exchName,
		OrderId:  "",
		Pair:     p,
		Asset:    asset.Spot.String(),
	})
	assert.ErrorIs(t, err, ErrOrderIDCannotBeEmpty)

	_, err = s.GetOrder(t.Context(), &gctrpc.GetOrderRequest{
		Exchange: exchName,
		OrderId:  "1234",
		Pair:     p,
		Asset:    asset.Spot.String(),
	})
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty)
}

func TestCheckVars(t *testing.T) {
	t.Parallel()
	var e exchange.IBotExchange
	err := checkParams("Binance", e, asset.Spot, currency.NewBTCUSDT())
	assert.ErrorIs(t, err, errExchangeNotLoaded, "checkParams should error correctly")

	e = &binance.Exchange{}
	err = checkParams("Binance", e, asset.Spot, currency.NewBTCUSDT())
	assert.ErrorIs(t, err, errExchangeNotEnabled, "checkParams should error correctly")

	e.SetEnabled(true)

	err = checkParams("Binance", e, asset.Spot, currency.NewBTCUSDT())
	assert.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "checkParams should error correctly")

	b := e.GetBase()

	for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.CoinMarginedFutures, asset.USDTMarginedFutures} {
		ps := currency.PairStore{
			AssetEnabled:  true,
			RequestFormat: &currency.PairFormat{Uppercase: true},
			ConfigFormat:  &currency.PairFormat{Delimiter: currency.DashDelimiter, Uppercase: true},
		}
		switch a {
		case asset.CoinMarginedFutures:
			ps.RequestFormat = &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter}
			ps.ConfigFormat = &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter}
		case asset.USDTMarginedFutures:
			ps.ConfigFormat = &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}
		}
		require.NoError(t, b.SetAssetPairStore(a, ps), "SetAssetPairStore must not error")
	}

	err = checkParams("Binance", e, asset.Spot, currency.NewBTCUSDT())
	assert.ErrorIs(t, err, errCurrencyPairInvalid, "checkParams should error correctly")

	data := []currency.Pair{
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.USDT},
	}

	err = b.CurrencyPairs.StorePairs(asset.Spot, data, false)
	require.NoError(t, err, "StorePairs must not error")

	err = checkParams("Binance", e, asset.Spot, currency.NewBTCUSDT())
	require.ErrorIs(t, err, errCurrencyNotEnabled, "checkParams must error correctly")

	err = b.CurrencyPairs.EnablePair(asset.Spot, currency.Pair{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.USDT})
	require.NoError(t, err, "EnablePair must not error")

	err = checkParams("Binance", e, asset.Spot, currency.NewBTCUSDT())
	require.NoError(t, err, "checkParams must not error")
}

func TestParseEvents(t *testing.T) {
	t.Parallel()
	exchangeName := "Binance"
	testData := make([]*withdraw.Response, 5)
	for x := range 5 {
		test := fmt.Sprintf("test-%v", x)
		resp := &withdraw.Response{
			ID: withdraw.DryRunID,
			Exchange: withdraw.ExchangeResponse{
				Name:   test,
				ID:     test,
				Status: test,
			},
			RequestDetails: withdraw.Request{
				Exchange:    test,
				Description: test,
				Amount:      1.0,
			},
		}
		if x%2 == 0 {
			resp.RequestDetails.Currency = currency.AUD
			resp.RequestDetails.Type = 1
			resp.RequestDetails.Fiat = withdraw.FiatRequest{
				Bank: banking.Account{
					Enabled:             false,
					ID:                  fmt.Sprintf("test-%v", x),
					BankName:            fmt.Sprintf("test-%v-bank", x),
					AccountName:         "hello",
					AccountNumber:       fmt.Sprintf("test-%v", x),
					BSBNumber:           "123456",
					SupportedCurrencies: "BTC-AUD",
					SupportedExchanges:  exchangeName,
				},
			}
		} else {
			resp.RequestDetails.Currency = currency.BTC
			resp.RequestDetails.Type = 0
			resp.RequestDetails.Crypto.Address = test
			resp.RequestDetails.Crypto.FeeAmount = 0
			resp.RequestDetails.Crypto.AddressTag = test
		}
		testData[x] = resp
	}
	v := parseMultipleEvents(testData)
	require.NotNil(t, v, "parseMultipleEvents must not return nil")
	require.Len(t, v.Event, 5, "parseMultipleEvents must return 5 events")

	v = parseSingleEvents(testData[0])
	require.NotNil(t, v, "parseSingleEvents must not return nil")
	require.NotEmpty(t, v.Event, "parseSingleEvents must return an event")
	assert.Equal(t, int64(1), v.Event[0].Request.Type, "parseSingleEvents should return an event with the correct request type")

	v = parseSingleEvents(testData[1])
	require.NotNil(t, v, "parseSingleEvents must not return nil")
	require.NotEmpty(t, v.Event, "parseSingleEvents must return an event")
	assert.Zero(t, v.Event[0].Request.Type, "parseSingleEvents should return an event with the correct request type")
}

func TestRPCServerUpsertDataHistoryJob(t *testing.T) {
	t.Parallel()
	m, _ := createDHM(t)
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	cp := currency.NewBTCUSD()
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		Available:    currency.Pairs{cp},
		Enabled:      currency.Pairs{cp},
		AssetEnabled: true,
	}
	err = em.Add(exch)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{dataHistoryManager: m, ExchangeManager: em}}
	_, err = s.UpsertDataHistoryJob(t.Context(), nil)
	assert.ErrorIs(t, err, errNilRequestData)

	_, err = s.UpsertDataHistoryJob(t.Context(), &gctrpc.UpsertDataHistoryJobRequest{})
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	job := &gctrpc.UpsertDataHistoryJobRequest{
		Nickname: "hellomoto",
		Exchange: testExchange,
		Asset:    asset.Spot.String(),
		Pair: &gctrpc.CurrencyPair{
			Delimiter: "-",
			Base:      "BTC",
			Quote:     "USD",
		},
		StartDate:        time.Now().Add(-time.Hour * 24).Format(common.SimpleTimeFormatWithTimezone),
		EndDate:          time.Now().Format(common.SimpleTimeFormatWithTimezone),
		Interval:         int64(kline.OneHour.Duration()),
		RequestSizeLimit: 10,
		DataType:         int64(dataHistoryCandleDataType),
		MaxRetryAttempts: 3,
		BatchSize:        500,
	}

	_, err = s.UpsertDataHistoryJob(t.Context(), job)
	assert.NoError(t, err)
}

func TestGetDataHistoryJobDetails(t *testing.T) {
	t.Parallel()
	m, _ := createDHM(t)
	s := RPCServer{Engine: &Engine{dataHistoryManager: m}}

	dhj := &DataHistoryJob{
		Nickname:  "TestGetDataHistoryJobDetails",
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSD(),
		StartDate: time.Now().UTC().Add(-time.Minute * 2),
		EndDate:   time.Now().UTC(),
		Interval:  kline.OneMin,
	}
	err := m.UpsertJob(dhj, false)
	assert.NoError(t, err)

	_, err = s.GetDataHistoryJobDetails(t.Context(), nil)
	assert.ErrorIs(t, err, errNilRequestData)

	_, err = s.GetDataHistoryJobDetails(t.Context(), &gctrpc.GetDataHistoryJobDetailsRequest{})
	assert.ErrorIs(t, err, errNicknameIDUnset)

	_, err = s.GetDataHistoryJobDetails(t.Context(), &gctrpc.GetDataHistoryJobDetailsRequest{Id: "123", Nickname: "123"})
	assert.ErrorIs(t, err, errOnlyNicknameOrID)

	_, err = s.GetDataHistoryJobDetails(t.Context(), &gctrpc.GetDataHistoryJobDetailsRequest{Nickname: "TestGetDataHistoryJobDetails"})
	assert.NoError(t, err)

	_, err = s.GetDataHistoryJobDetails(t.Context(), &gctrpc.GetDataHistoryJobDetailsRequest{Id: dhj.ID.String()})
	assert.NoError(t, err)

	resp, err := s.GetDataHistoryJobDetails(t.Context(), &gctrpc.GetDataHistoryJobDetailsRequest{Nickname: "TestGetDataHistoryJobDetails", FullDetails: true})
	require.NoError(t, err)

	if resp == nil { //nolint:staticcheck,nolintlint // SA5011 Ignore the nil warnings
		t.Fatal("expected job")
	}
	if !strings.EqualFold(resp.Nickname, "TestGetDataHistoryJobDetails") { //nolint:nolintlint,staticcheck // SA5011 Ignore the nil warnings
		t.Errorf("received %v, expected %v", resp.Nickname, "TestGetDataHistoryJobDetails")
	}
}

func TestSetDataHistoryJobStatus(t *testing.T) {
	t.Parallel()
	m, j := createDHM(t)
	s := RPCServer{Engine: &Engine{dataHistoryManager: m}}

	dhj := &DataHistoryJob{
		Nickname:  "TestDeleteDataHistoryJob",
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSD(),
		StartDate: time.Now().UTC().Add(-time.Minute * 2),
		EndDate:   time.Now().UTC(),
		Interval:  kline.OneMin,
	}
	err := m.UpsertJob(dhj, false)
	require.NoError(t, err)

	_, err = s.SetDataHistoryJobStatus(t.Context(), nil)
	assert.ErrorIs(t, err, errNilRequestData)

	_, err = s.SetDataHistoryJobStatus(t.Context(), &gctrpc.SetDataHistoryJobStatusRequest{})
	assert.ErrorIs(t, err, errNicknameIDUnset)

	_, err = s.SetDataHistoryJobStatus(t.Context(), &gctrpc.SetDataHistoryJobStatusRequest{Id: "123", Nickname: "123"})
	assert.ErrorIs(t, err, errOnlyNicknameOrID)

	id := dhj.ID
	_, err = s.SetDataHistoryJobStatus(t.Context(), &gctrpc.SetDataHistoryJobStatusRequest{Nickname: "TestDeleteDataHistoryJob", Status: int64(dataHistoryStatusRemoved)})
	assert.NoError(t, err)

	dhj.ID = id
	j.Status = int64(dataHistoryStatusActive)
	_, err = s.SetDataHistoryJobStatus(t.Context(), &gctrpc.SetDataHistoryJobStatusRequest{Id: id.String(), Status: int64(dataHistoryStatusRemoved)})
	assert.NoError(t, err)

	_, err = s.SetDataHistoryJobStatus(t.Context(), &gctrpc.SetDataHistoryJobStatusRequest{Id: id.String(), Status: int64(dataHistoryStatusActive)})
	assert.ErrorIs(t, err, errBadStatus)

	j.Status = int64(dataHistoryStatusActive)
	_, err = s.SetDataHistoryJobStatus(t.Context(), &gctrpc.SetDataHistoryJobStatusRequest{Id: id.String(), Status: int64(dataHistoryStatusPaused)})
	assert.NoError(t, err)

	if j.Status != int64(dataHistoryStatusPaused) {
		t.Errorf("received %v, expected %v", dataHistoryStatus(j.Status), dataHistoryStatusPaused)
	}
}

func TestGetActiveDataHistoryJobs(t *testing.T) {
	t.Parallel()
	m, _ := createDHM(t)
	s := RPCServer{Engine: &Engine{dataHistoryManager: m}}

	dhj := &DataHistoryJob{
		Nickname:  "TestGetActiveDataHistoryJobs",
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSD(),
		StartDate: time.Now().UTC().Add(-time.Minute * 2),
		EndDate:   time.Now().UTC(),
		Interval:  kline.OneMin,
	}
	require.NoError(t, m.UpsertJob(dhj, false))

	r, err := s.GetActiveDataHistoryJobs(t.Context(), nil)
	require.NoError(t, err)

	if len(r.Results) != 1 {
		t.Fatalf("received %v, expected %v", len(r.Results), 1)
	}
}

func TestGetDataHistoryJobsBetween(t *testing.T) {
	t.Parallel()
	m, _ := createDHM(t)
	s := RPCServer{Engine: &Engine{dataHistoryManager: m}}

	dhj := &DataHistoryJob{
		Nickname:  "GetDataHistoryJobsBetween",
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSD(),
		StartDate: time.Now().UTC().Add(-time.Minute * 2),
		EndDate:   time.Now().UTC(),
		Interval:  kline.OneMin,
	}

	_, err := s.GetDataHistoryJobsBetween(t.Context(), nil)
	require.ErrorIs(t, err, errNilRequestData)

	_, err = s.GetDataHistoryJobsBetween(t.Context(), &gctrpc.GetDataHistoryJobsBetweenRequest{
		StartDate: time.Now().UTC().Add(time.Minute).Format(common.SimpleTimeFormatWithTimezone),
		EndDate:   time.Now().UTC().Format(common.SimpleTimeFormatWithTimezone),
	})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	err = m.UpsertJob(dhj, false)
	require.NoError(t, err)

	r, err := s.GetDataHistoryJobsBetween(t.Context(), &gctrpc.GetDataHistoryJobsBetweenRequest{
		StartDate: time.Now().Add(-time.Minute).UTC().Format(common.SimpleTimeFormatWithTimezone),
		EndDate:   time.Now().Add(time.Minute).UTC().Format(common.SimpleTimeFormatWithTimezone),
	})
	assert.NoError(t, err)

	if len(r.Results) != 1 {
		t.Errorf("received %v, expected %v", len(r.Results), 1)
	}
}

func TestGetDataHistoryJobSummary(t *testing.T) {
	t.Parallel()
	m, _ := createDHM(t)
	s := RPCServer{Engine: &Engine{dataHistoryManager: m}}

	dhj := &DataHistoryJob{
		Nickname:  "TestGetDataHistoryJobSummary",
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSD(),
		StartDate: time.Now().UTC().Add(-time.Minute * 2),
		EndDate:   time.Now().UTC(),
		Interval:  kline.OneMin,
	}
	assert.NoError(t, m.UpsertJob(dhj, false), "UpsertJob should not error")
	_, err := s.GetDataHistoryJobSummary(t.Context(), nil)
	assert.ErrorIs(t, err, errNilRequestData)

	_, err = s.GetDataHistoryJobSummary(t.Context(), &gctrpc.GetDataHistoryJobDetailsRequest{})
	assert.ErrorIs(t, err, errNicknameUnset)

	resp, err := s.GetDataHistoryJobSummary(t.Context(), &gctrpc.GetDataHistoryJobDetailsRequest{Nickname: "TestGetDataHistoryJobSummary"})
	assert.NoError(t, err, "GetDataHistoryJobSummary should not error")
	require.NotNil(t, resp)
	assert.NotEmpty(t, resp.Nickname)
	assert.NotEmpty(t, resp.ResultSummaries)
}

func TestGetManagedOrders(t *testing.T) {
	exchName := "Binance"
	engerino := &Engine{}
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(exchName)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	cp := currency.NewBTCUSDT()
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Uppercase: true},
		RequestFormat: &currency.PairFormat{Uppercase: true},
	}
	err = em.Add(exch)
	require.NoError(t, err)

	var wg sync.WaitGroup
	om, err := SetupOrderManager(em, engerino.CommunicationsManager, &wg, &config.OrderManager{})
	assert.NoError(t, err)

	om.started.Store(true)
	s := RPCServer{Engine: &Engine{ExchangeManager: em, OrderManager: om}}

	p := &gctrpc.CurrencyPair{
		Delimiter: "-",
		Base:      currency.BTC.String(),
		Quote:     currency.USDT.String(),
	}

	_, err = s.GetManagedOrders(t.Context(), nil)
	assert.ErrorIs(t, err, errInvalidArguments)

	_, err = s.GetManagedOrders(t.Context(), &gctrpc.GetOrdersRequest{
		AssetType: asset.Spot.String(),
		Pair:      p,
	})
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	_, err = s.GetManagedOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange:  "bruh",
		AssetType: asset.Spot.String(),
		Pair:      p,
	})
	assert.ErrorIs(t, err, ErrExchangeNotFound)

	_, err = s.GetManagedOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange:  exchName,
		AssetType: asset.Spot.String(),
	})
	assert.ErrorIs(t, err, errCurrencyPairUnset)

	_, err = s.GetManagedOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange: exchName,
		Pair:     p,
	})
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	tradeTime := time.Unix(1_643_640_186, 123_456_789).UTC()
	o := order.Detail{
		Price:     100000,
		Amount:    0.002,
		Fee:       0.25,
		FeeAsset:  currency.USDT,
		Exchange:  "Binance",
		Type:      order.Limit,
		Side:      order.Sell,
		Status:    order.New,
		AssetType: asset.Spot,
		Pair:      currency.NewBTCUSDT(),
		Trades:    []order.TradeHistory{{Timestamp: tradeTime}},
	}
	err = om.Add(&o)
	if err != nil {
		t.Errorf("Error: %v", err)
	}

	oo, err := s.GetManagedOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange:  exchName,
		AssetType: "spot",
		Pair:      p,
	})
	require.NoError(t, err, "GetManagedOrders must not error")
	require.NotNil(t, oo, "GetManagedOrders must return a response")
	require.Len(t, oo.GetOrders(), 1, "GetManagedOrders must return the stored order")
	require.Len(t, oo.GetOrders()[0].GetTrades(), 1, "GetManagedOrders must return the stored trade")
	creationTime := oo.GetOrders()[0].GetTrades()[0].GetCreationTime()
	require.NotNil(t, creationTime, "GetManagedOrders must return the trade timestamp")
	assert.Equal(t, tradeTime, creationTime.AsTime(), "GetManagedOrders should preserve trade timestamp nanoseconds")
	got := oo.GetOrders()[0]
	assert.InDelta(t, 0.25, got.GetFee(), 1e-9, "the managed order should carry its fee")
	assert.Equal(t, "USDT", got.GetFeeCurrency(), "the managed order should carry its fee currency from the stored order")
}

func TestTickerResponse(t *testing.T) {
	t.Parallel()

	pair := currency.NewBTCUSD()
	price := &ticker.Price{
		Pair:                       pair,
		ExchangeName:               "Bitstamp",
		AssetType:                  asset.Spot,
		LastUpdated:                time.Unix(1643640186, 123456789),
		Last:                       1,
		LastSize:                   2,
		VolumeWeightedAveragePrice: 3,
		High:                       4,
		Low:                        5,
		Bid:                        7,
		BidSize:                    8,
		Ask:                        10,
		AskSize:                    11,
		BaseVolume:                 12,
		QuoteVolume:                13,
		Open:                       14,
		Open24Hour:                 15,
		PercentChange24Hour:        16,
		Close:                      17,
		OpenInterest:               18,
		OpenInterestValue:          19,
		MarkPrice:                  20,
		IndexPrice:                 21,
		FlashReturnRate:            22,
		BidPeriod:                  23,
		AskPeriod:                  24,
		FlashReturnRateAmount:      25,
	}

	want := &gctrpc.TickerResponse{
		Pair: &gctrpc.CurrencyPair{
			Base:  "BTC",
			Quote: "USD",
		},
		LastUpdated:                timestamppb.New(price.LastUpdated),
		CurrencyPair:               "BTCUSD",
		Last:                       1,
		LastSize:                   2,
		VolumeWeightedAveragePrice: 3,
		High:                       4,
		Low:                        5,
		Bid:                        7,
		BidSize:                    8,
		Ask:                        10,
		AskSize:                    11,
		Volume:                     12,
		BaseVolume:                 12,
		QuoteVolume:                13,
		Open:                       14,
		Open24Hour:                 15,
		PercentChange24Hour:        16,
		Close:                      17,
		OpenInterest:               18,
		OpenInterestValue:          19,
		MarkPrice:                  20,
		IndexPrice:                 21,
		ExchangeName:               "Bitstamp",
		AssetType:                  asset.Spot.String(),
		FlashReturnRate:            22,
		BidPeriod:                  23,
		AskPeriod:                  24,
		FlashReturnRateAmount:      25,
	}
	got := tickerResponse(price)
	assert.Equal(t, want, got, "ticker RPC response should contain every stored price field")

	encoded, err := proto.Marshal(got)
	require.NoError(t, err, "ticker RPC response must marshal")
	var decoded gctrpc.TickerResponse
	require.NoError(t, proto.Unmarshal(encoded, &decoded), "ticker RPC response must unmarshal")
	assert.True(t, proto.Equal(want, &decoded), "ticker RPC fields should survive a wire round trip")
}

func TestRPCServer_GetTicker(t *testing.T) {
	t.Parallel()
	// Make a dummy pair we'll be using for this test.
	pair := currency.NewPairWithDelimiter("XXXXX", "YYYYY", "")

	// Create a mock-up RPCServer and add our newly made pair to its list of
	// available and enabled pairs.
	server := RPCServer{Engine: RPCTestSetup(t)}
	exch, err := server.GetExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	b := exch.GetBase()
	b.CurrencyPairs.Pairs[asset.Spot].Available = append(
		b.CurrencyPairs.Pairs[asset.Spot].Available,
		pair,
	)
	b.CurrencyPairs.Pairs[asset.Spot].Enabled = append(
		b.CurrencyPairs.Pairs[asset.Spot].Enabled,
		pair,
	)

	// Push a mock-up ticker.
	now := time.Now()
	err = ticker.ProcessTicker(&ticker.Price{
		ExchangeName: testExchange,
		Pair:         pair,
		AssetType:    asset.Spot,
		LastUpdated:  now,

		Open:  69,
		High:  96,
		Low:   169,
		Close: 196,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Prepare a ticker request.
	request := &gctrpc.GetTickerRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: "-",
			Base:      pair.Base.String(),
			Quote:     pair.Quote.String(),
		},
		AssetType: asset.Spot.String(),
	}

	response, err := server.GetTicker(t.Context(), request)
	require.NoError(t, err, "GetTicker must not error")
	require.NotNil(t, response.LastUpdated, "LastUpdated must be populated")
	assert.Equal(t, now.UTC(), response.LastUpdated.AsTime(), "LastUpdated should preserve nanosecond precision")
	assert.Equal(t, request.Pair, response.Pair, "GetTicker should echo the requested pair")
	assert.Equal(t, "XXXXX-YYYYY", response.CurrencyPair, "GetTicker should echo the requested pair format")
	request.Pair.Base = "changed"
	assert.Equal(t, "XXXXX", response.Pair.Base, "response pair should not alias the request")
}

func TestRPCServer_GetOrderbook(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	require.NoError(t, err, "NewExchangeByName must not error")
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = newUniqueFakeExchangeName()
	b.Enabled = true
	require.NoError(t, em.Add(fExchange{IBotExchange: exch}), "Add must not error")

	pair := currency.NewPair(currency.BTC, currency.METAL)
	depth, err := orderbook.DeployDepth(b.Name, pair, asset.Spot)
	require.NoError(t, err, "DeployDepth must not error")
	lastUpdated := time.Unix(1759200000, 123456789)
	err = depth.LoadSnapshot(&orderbook.Book{
		Bids:         []orderbook.Level{{Price: 10, Amount: 1}},
		Asks:         []orderbook.Level{{Price: 11, Amount: 1}},
		LastUpdated:  lastUpdated,
		LastPushed:   lastUpdated,
		RestSnapshot: true,
	})
	require.NoError(t, err, "LoadSnapshot must not error")

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	response, err := s.GetOrderbook(t.Context(), &gctrpc.GetOrderbookRequest{
		Exchange:  b.Name,
		Pair:      &gctrpc.CurrencyPair{Base: pair.Base.String(), Quote: pair.Quote.String()},
		AssetType: asset.Spot.String(),
	})
	require.NoError(t, err, "GetOrderbook must not error")
	require.NotNil(t, response.LastUpdated, "LastUpdated must be populated")
	assert.Equal(t, lastUpdated.UTC(), response.LastUpdated.AsTime(), "LastUpdated should preserve nanosecond precision")
}

// tradeTimeExchange serves orders to the order RPCs without API calls or credentials
type tradeTimeExchange struct {
	exchange.IBotExchange
	orders []order.Detail
}

func (f tradeTimeExchange) GetActiveOrders(context.Context, *order.MultiOrderRequest) (order.FilteredOrders, error) {
	resp := make(order.FilteredOrders, len(f.orders))
	for i := range f.orders {
		resp[i] = f.orders[i].Copy()
	}
	return resp, nil
}

func (f tradeTimeExchange) GetOrderInfo(_ context.Context, orderID string, _ currency.Pair, _ asset.Item) (*order.Detail, error) {
	for i := range f.orders {
		if f.orders[i].OrderID == orderID {
			return f.orders[i].CopyToPointer(), nil
		}
	}
	return nil, order.ErrOrderNotFound
}

// orderFillTimes returns distinct sub-second trade times for two orders, keyed by order ID. The second
// order's trades fall after 2038, beyond 32-bit Unix seconds
func orderFillTimes() map[string][]time.Time {
	return map[string][]time.Time{
		"1": {time.Unix(1_643_640_186, 123_456_789).UTC(), time.Unix(1_643_640_187, 987_654_321).UTC()},
		"2": {time.Unix(2_243_640_188, 246_813_579).UTC(), time.Unix(2_243_640_189, 864_202_468).UTC()},
	}
}

// partiallyFilledOrder returns an open order holding one trade at each of the given times
func partiallyFilledOrder(t *testing.T, exchangeName, orderID string, pair currency.Pair, a asset.Item, tradeTimes []time.Time) order.Detail {
	t.Helper()
	require.NotEmpty(t, tradeTimes, "a partially filled order must have at least one trade time")
	trades := make([]order.TradeHistory, len(tradeTimes))
	for i := range tradeTimes {
		trades[i] = order.TradeHistory{TID: orderID + "-" + strconv.Itoa(i), Timestamp: tradeTimes[i], Type: order.Limit}
	}
	return order.Detail{
		Exchange:       exchangeName,
		OrderID:        orderID,
		Pair:           pair,
		AssetType:      a,
		Side:           order.Buy,
		Type:           order.Limit,
		Status:         order.PartiallyFilled,
		Amount:         2,
		ExecutedAmount: 1,
		Date:           tradeTimes[0].Add(-time.Minute),
		LastUpdated:    tradeTimes[len(tradeTimes)-1].Add(time.Minute),
		Trades:         trades,
	}
}

// tradeCreationTimes returns each trade's creation time
func tradeCreationTimes(t *testing.T, trades []*gctrpc.TradeHistory) []time.Time {
	t.Helper()
	times := make([]time.Time, len(trades))
	for i, trade := range trades {
		require.NotNilf(t, trade.GetCreationTime(), "trade %d must have a creation time", i)
		require.NoErrorf(t, trade.GetCreationTime().CheckValid(), "trade %d must have a valid creation time", i)
		times[i] = trade.GetCreationTime().AsTime()
	}
	return times
}

// orderTradeCreationTimes returns each order's trade creation times, keyed by order ID
func orderTradeCreationTimes(t *testing.T, orders []*gctrpc.OrderDetails) map[string][]time.Time {
	t.Helper()
	times := make(map[string][]time.Time, len(orders))
	for _, o := range orders {
		require.NotContainsf(t, times, o.GetId(), "order %s must be returned once", o.GetId())
		times[o.GetId()] = tradeCreationTimes(t, o.GetTrades())
	}
	return times
}

func TestRPCServer_OrderTrades_CreationTime(t *testing.T) {
	t.Parallel()
	for name, reportedAsset := range map[string]asset.Item{"populated_asset": asset.Spot, "omitted_asset": asset.Empty} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			em := NewExchangeManager()
			exch, err := em.NewExchangeByName("binance")
			require.NoError(t, err, "NewExchangeByName must not error")
			exch.SetDefaults()
			b := exch.GetBase()
			b.Name = newUniqueFakeExchangeName()
			b.Enabled = true
			cp := currency.NewBTCUSDT()
			b.CurrencyPairs.Pairs = map[asset.Item]*currency.PairStore{
				asset.Spot: {
					Available:     currency.Pairs{cp},
					Enabled:       currency.Pairs{cp},
					AssetEnabled:  true,
					ConfigFormat:  &currency.PairFormat{Uppercase: true},
					RequestFormat: &currency.PairFormat{Uppercase: true},
				},
				asset.Futures: {
					Available: currency.Pairs{cp}, Enabled: currency.Pairs{cp}, AssetEnabled: true,
					ConfigFormat: &currency.PairFormat{Uppercase: true}, RequestFormat: &currency.PairFormat{Uppercase: true},
				},
			}
			fills := orderFillTimes()
			require.NoError(t, em.Add(tradeTimeExchange{
				IBotExchange: exch,
				orders: []order.Detail{
					partiallyFilledOrder(t, b.Name, "1", cp, reportedAsset, fills["1"]),
					partiallyFilledOrder(t, b.Name, "2", cp, reportedAsset, fills["2"]),
				},
			}), "Add must not error")

			var wg sync.WaitGroup
			om, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{})
			require.NoError(t, err, "SetupOrderManager must not error")
			om.started.Store(true)
			s := RPCServer{Engine: &Engine{ExchangeManager: em, OrderManager: om}}
			p := &gctrpc.CurrencyPair{Delimiter: "-", Base: cp.Base.String(), Quote: cp.Quote.String()}

			// The wrapper looks up the order by ID, independently of the requested market.
			for _, requestedAsset := range []asset.Item{asset.Spot, asset.Futures, asset.All} {
				// Each lookup enriches the same managed order, so keep these cases serial.
				t.Run(requestedAsset.String(), func(t *testing.T) {
					requestPair := p
					if requestedAsset == asset.All {
						requestPair = &gctrpc.CurrencyPair{}
					}
					detail, err := s.GetOrder(t.Context(), &gctrpc.GetOrderRequest{Exchange: b.Name, OrderId: "2", Pair: requestPair, Asset: requestedAsset.String()})
					require.NoError(t, err, "GetOrder must not error")
					assert.Equal(t, reportedAsset.String(), detail.GetAssetType(), "GetOrder should preserve the reported asset rather than infer it from the request")
					assert.Equal(t, fills["2"], tradeCreationTimes(t, detail.GetTrades()), "GetOrder should preserve each trade's timestamp nanoseconds")
					for _, trade := range detail.GetTrades() {
						assert.Equal(t, reportedAsset.String(), trade.GetAssetType(), "GetOrder should report the fill's asset type, not its order type or the requested asset")
					}
				})
			}

			orders, err := s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
				Exchange:  b.Name,
				AssetType: asset.Spot.String(),
				Pair:      p,
				StartDate: fills["1"][0].Add(-time.Hour).Format(common.SimpleTimeFormatWithTimezone),
				EndDate:   fills["2"][1].Add(time.Hour).Format(common.SimpleTimeFormatWithTimezone),
			})
			require.NoError(t, err, "GetOrders must not error")
			assert.Equal(t, fills, orderTradeCreationTimes(t, orders.GetOrders()), "GetOrders should preserve each trade's timestamp nanoseconds")
			for _, detail := range orders.GetOrders() {
				for _, trade := range detail.GetTrades() {
					assert.Equal(t, asset.Spot.String(), trade.GetAssetType(), "GetOrders should report the fill's asset type, not its order type")
				}
			}
		})
	}
}

func TestRPCServer_GetOrderbooks(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	pair := currency.NewBTCUSDT()
	want := make(map[string]time.Time)
	for i := range 2 {
		exch, err := em.NewExchangeByName("binance")
		require.NoError(t, err, "NewExchangeByName must not error")
		exch.SetDefaults()
		b := exch.GetBase()
		b.Name = newUniqueFakeExchangeName()
		b.Enabled = true
		b.CurrencyPairs.Pairs = map[asset.Item]*currency.PairStore{
			asset.Spot: {
				Available: currency.Pairs{pair}, Enabled: currency.Pairs{pair}, AssetEnabled: true,
				ConfigFormat: &currency.PairFormat{Uppercase: true}, RequestFormat: &currency.PairFormat{Uppercase: true},
			},
		}
		require.NoError(t, em.Add(fExchange{IBotExchange: exch}), "Add must register each exchange independently")
		lastUpdated := time.Unix(2_243_640_188+int64(i), 123_456_789).UTC()
		want[b.Name] = lastUpdated
		depth, err := orderbook.DeployDepth(b.Name, pair, asset.Spot)
		require.NoError(t, err, "DeployDepth must register each exchange's book")
		require.NoError(t, depth.LoadSnapshot(&orderbook.Book{
			Exchange: b.Name, Pair: pair, Asset: asset.Spot, LastUpdated: lastUpdated,
			Bids: orderbook.Levels{{Price: 100, Amount: 1}}, Asks: orderbook.Levels{{Price: 101, Amount: 1}},
			RestSnapshot: true,
		}), "LoadSnapshot must cache each exchange's book")
	}
	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	response, err := s.GetOrderbooks(t.Context(), &gctrpc.GetOrderbooksRequest{})
	require.NoError(t, err, "GetOrderbooks must not error")
	require.Len(t, response.GetOrderbooks(), len(want), "GetOrderbooks must return both exchanges")
	seen := make(common.Seen[string], len(want))
	for _, entry := range response.GetOrderbooks() {
		require.Contains(t, want, entry.GetExchange(), "GetOrderbooks must return a registered exchange")
		assert.False(t, seen.CheckAndRecord(entry.GetExchange()), "GetOrderbooks should not repeat an exchange")
		require.Len(t, entry.GetOrderbooks(), 1, "each exchange must contain only its own book")
		book := entry.GetOrderbooks()[0]
		assert.Equal(t, pair.Base.String(), book.GetPair().GetBase(), "book should retain its base currency")
		assert.Equal(t, asset.Spot.String(), book.GetAssetType(), "book should retain its asset type")
		require.NotNil(t, book.GetLastUpdated(), "book must have an update timestamp")
		require.NoError(t, book.GetLastUpdated().CheckValid(), "book timestamp must be valid")
		assert.Equal(t, want[entry.GetExchange()], book.GetLastUpdated().AsTime(), "book should retain its own exchange's nanosecond timestamp")
	}
}

func TestRPCServer_buildFuturePosition(t *testing.T) {
	t.Parallel()
	fills := orderFillTimes()
	cp := currency.NewBTCUSDT()
	position := &futures.Position{
		Exchange: fakeExchangeName,
		Asset:    asset.Futures,
		Pair:     cp,
		Status:   order.Open,
		Orders: []order.Detail{
			partiallyFilledOrder(t, fakeExchangeName, "1", cp, asset.Futures, fills["1"]),
			partiallyFilledOrder(t, fakeExchangeName, "2", cp, asset.Futures, fills["2"]),
		},
	}
	response := new(RPCServer).buildFuturePosition(position, false, false, true, false)
	assert.Equal(t, fills, orderTradeCreationTimes(t, response.GetOrders()), "buildFuturePosition should preserve each trade's timestamp nanoseconds")

	t.Run("order amount differs from cost", func(t *testing.T) {
		t.Parallel()
		position := &futures.Position{Orders: []order.Detail{{Amount: 2, Cost: 52}}}
		response := new(RPCServer).buildFuturePosition(position, false, false, true, false)
		require.Len(t, response.GetOrders(), 1, "position must include its order")
		assert.Equal(t, 2.0, response.GetOrders()[0].GetAmount(), "order amount should retain its quantity")
		assert.Equal(t, 52.0, response.GetOrders()[0].GetCost(), "order cost should retain its separate value")
	})
}

func TestUpdateDataHistoryJobPrerequisite(t *testing.T) {
	t.Parallel()
	m, _ := createDHM(t)
	s := RPCServer{Engine: &Engine{dataHistoryManager: m}}
	_, err := s.UpdateDataHistoryJobPrerequisite(t.Context(), nil)
	assert.ErrorIs(t, err, errNilRequestData)

	_, err = s.UpdateDataHistoryJobPrerequisite(t.Context(), &gctrpc.UpdateDataHistoryJobPrerequisiteRequest{})
	assert.ErrorIs(t, err, errNicknameUnset)

	_, err = s.UpdateDataHistoryJobPrerequisite(t.Context(), &gctrpc.UpdateDataHistoryJobPrerequisiteRequest{
		Nickname: "test456",
	})
	assert.NoError(t, err)

	_, err = s.UpdateDataHistoryJobPrerequisite(t.Context(), &gctrpc.UpdateDataHistoryJobPrerequisiteRequest{
		Nickname:                "test456",
		PrerequisiteJobNickname: "test123",
	})
	assert.NoError(t, err)
}

func TestCurrencyStateGetAll(t *testing.T) {
	t.Parallel()
	_, err := (&RPCServer{Engine: &Engine{}}).CurrencyStateGetAll(t.Context(),
		&gctrpc.CurrencyStateGetAllRequest{Exchange: fakeExchangeName})
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)
}

func TestCurrencyStateWithdraw(t *testing.T) {
	t.Parallel()
	_, err := (&RPCServer{
		Engine: &Engine{},
	}).CurrencyStateWithdraw(t.Context(),
		&gctrpc.CurrencyStateWithdrawRequest{
			Exchange: "wow", Asset: "meow",
		})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = (&RPCServer{
		Engine: &Engine{},
	}).CurrencyStateWithdraw(t.Context(),
		&gctrpc.CurrencyStateWithdrawRequest{
			Exchange: "wow", Asset: "spot",
		})
	require.ErrorIs(t, err, ErrSubSystemNotStarted)
}

func TestCurrencyStateDeposit(t *testing.T) {
	t.Parallel()
	_, err := (&RPCServer{
		Engine: &Engine{},
	}).CurrencyStateDeposit(t.Context(),
		&gctrpc.CurrencyStateDepositRequest{Exchange: "wow", Asset: "meow"})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = (&RPCServer{
		Engine: &Engine{},
	}).CurrencyStateDeposit(t.Context(),
		&gctrpc.CurrencyStateDepositRequest{Exchange: "wow", Asset: "spot"})
	require.ErrorIs(t, err, ErrSubSystemNotStarted)
}

func TestCurrencyStateTrading(t *testing.T) {
	t.Parallel()
	_, err := (&RPCServer{
		Engine: &Engine{},
	}).CurrencyStateTrading(t.Context(),
		&gctrpc.CurrencyStateTradingRequest{Exchange: "wow", Asset: "meow"})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = (&RPCServer{
		Engine: &Engine{},
	}).CurrencyStateTrading(t.Context(),
		&gctrpc.CurrencyStateTradingRequest{Exchange: "wow", Asset: "spot"})
	require.ErrorIs(t, err, ErrSubSystemNotStarted)
}

func TestCurrencyStateTradingPair(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-usd")
	if err != nil {
		t.Fatal(err)
	}

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		AssetEnabled: true,
		ConfigFormat: &currency.EMPTYFORMAT,
		Available:    currency.Pairs{cp},
		Enabled:      currency.Pairs{cp},
	}
	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{
		ExchangeManager:      em,
		currencyStateManager: getDummyStateManager(em),
	}}

	_, err = s.CurrencyStateTradingPair(t.Context(),
		&gctrpc.CurrencyStateTradingPairRequest{
			Exchange: fakeExchangeName,
			Pair:     "btc-usd",
			Asset:    "spot",
		})
	require.NoError(t, err)
}

func getDummyStateManager(em *ExchangeManager) *CurrencyStateManager {
	csm := &CurrencyStateManager{iExchangeManager: em}
	csm.started.Store(true)
	return csm
}

func TestGetFuturesPositionsOrders(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-perp")
	if err != nil {
		t.Fatal(err)
	}
	cp.Delimiter = ""

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Futures] = &currency.PairStore{
		AssetEnabled:  true,
		RequestFormat: &currency.PairFormat{Delimiter: "-"},
		ConfigFormat:  &currency.PairFormat{Delimiter: "-"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	}
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	}
	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	var wg sync.WaitGroup
	om, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{FuturesTrackingSeekDuration: time.Hour})
	assert.NoError(t, err)

	om.started.Store(true)
	s := RPCServer{
		Engine: &Engine{
			ExchangeManager:      em,
			currencyStateManager: getDummyStateManager(em),
			OrderManager:         om,
		},
	}

	resp, err := s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{
		Exchange: fakeExchangeName,
		Asset:    asset.Futures.String(),
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      cp.Base.String(),
			Quote:     cp.Quote.String(),
		},
	})
	require.NoError(t, err)
	require.NotEmpty(t, resp.GetPositions(), "positions must be returned")
	require.NotEmpty(t, resp.GetPositions()[0].GetOrders(), "position orders must be returned")
	assert.Equal(t, "USDT", resp.GetPositions()[0].GetOrders()[0].GetFeeCurrency(), "the position order should carry its fee currency")

	_, err = s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{
		Exchange: fakeExchangeName,
		Asset:    asset.Spot.String(),
		Pair: &gctrpc.CurrencyPair{
			Delimiter: currency.DashDelimiter,
			Base:      cp.Base.String(),
			Quote:     cp.Quote.String(),
		},
	})
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)
}

func TestGetCollateral(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true
	b.Accounts, err = accounts.GetStore().GetExchangeAccounts(b)
	require.NoError(t, err, "GetExchangeAccounts must not error")

	cp, err := currency.NewPairFromString("btc-usd")
	require.NoError(t, err)

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Futures] = &currency.PairStore{
		AssetEnabled: true,
		ConfigFormat: &currency.EMPTYFORMAT,
		Available:    currency.Pairs{cp},
		Enabled:      currency.Pairs{cp},
	}
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		AssetEnabled: true,
		ConfigFormat: &currency.EMPTYFORMAT,
		Available:    currency.Pairs{cp},
		Enabled:      currency.Pairs{cp},
	}
	b.Features.Supports.FuturesCapabilities.Collateral = true
	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{
		Engine: &Engine{
			ExchangeManager:      em,
			currencyStateManager: getDummyStateManager(em),
		},
	}

	_, err = s.GetCollateral(t.Context(), &gctrpc.GetCollateralRequest{
		Exchange: fakeExchangeName,
		Asset:    asset.Futures.String(),
	})
	require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty)

	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "fakerino", Secret: "supafake"})

	_, err = s.GetCollateral(ctx, &gctrpc.GetCollateralRequest{
		Exchange: fakeExchangeName,
		Asset:    asset.Futures.String(),
	})
	require.ErrorIs(t, err, accounts.ErrNoBalances)

	ctx = accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "fakerino", Secret: "supafake", SubAccount: "1337"})

	r, err := s.GetCollateral(ctx, &gctrpc.GetCollateralRequest{
		Exchange:         fakeExchangeName,
		Asset:            asset.Futures.String(),
		IncludeBreakdown: true,
	})
	require.NoError(t, err)

	if len(r.CurrencyBreakdown) != 3 {
		t.Errorf("expected 3 currencies, received '%v'", len(r.CurrencyBreakdown))
	}
	if r.AvailableCollateral != "1337 USD" {
		t.Errorf("received '%v' expected '1337 USD'", r.AvailableCollateral)
	}

	_, err = s.GetCollateral(ctx, &gctrpc.GetCollateralRequest{
		Exchange:         fakeExchangeName,
		Asset:            asset.Spot.String(),
		IncludeBreakdown: true,
	})
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	_, err = s.GetCollateral(ctx, &gctrpc.GetCollateralRequest{
		Exchange:         fakeExchangeName,
		Asset:            asset.Futures.String(),
		IncludeBreakdown: true,
		CalculateOffline: true,
	})
	assert.NoError(t, err)
}

func TestShutdown(t *testing.T) {
	t.Parallel()
	s := RPCServer{Engine: &Engine{}}
	_, err := s.Shutdown(t.Context(), &gctrpc.ShutdownRequest{})
	require.ErrorIs(t, err, errShutdownNotAllowed)

	s.Engine.Settings.EnableGRPCShutdown = true
	_, err = s.Shutdown(t.Context(), &gctrpc.ShutdownRequest{})
	require.ErrorIs(t, err, errGRPCShutdownSignalIsNil)

	s.Engine.GRPCShutdownSignal = make(chan struct{}, 1)
	_, err = s.Shutdown(t.Context(), &gctrpc.ShutdownRequest{})
	require.NoError(t, err)
}

func TestShutdownConcurrentRequestsDoNotBlock(t *testing.T) {
	t.Parallel()
	s := RPCServer{Engine: &Engine{
		Settings: Settings{CoreSettings: CoreSettings{
			EnableGRPCShutdown: true,
		}},
		GRPCShutdownSignal: make(chan struct{}, 1),
	}}

	const callers = 2
	errCh := make(chan error, callers)
	var wg sync.WaitGroup
	wg.Add(callers)
	for range callers {
		go func() {
			defer wg.Done()
			_, err := s.Shutdown(t.Context(), &gctrpc.ShutdownRequest{})
			errCh <- err
		}()
	}

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent Shutdown calls blocked")
	}

	for range callers {
		require.NoError(t, <-errCh)
	}
	assert.LessOrEqual(t, len(s.Engine.GRPCShutdownSignal), 1)
}

func TestGetTechnicalAnalysis(t *testing.T) {
	t.Parallel()

	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-usd")
	require.NoError(t, err)

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Futures] = &currency.PairStore{
		AssetEnabled: true,
		ConfigFormat: &currency.PairFormat{},
		Available:    currency.Pairs{cp},
		Enabled:      currency.Pairs{cp},
	}
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		AssetEnabled: true,
		ConfigFormat: &currency.PairFormat{},
		Available:    currency.Pairs{cp},
		Enabled:      currency.Pairs{cp},
	}

	b.Features.Enabled.Kline.Intervals = kline.DeployExchangeIntervals(kline.IntervalCapacity{Interval: kline.OneDay})
	err = em.Add(fExchange{IBotExchange: exch})
	require.NoError(t, err)

	s := RPCServer{
		Engine: &Engine{
			ExchangeManager:      em,
			currencyStateManager: getDummyStateManager(em),
		},
	}

	_, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{})
	require.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	_, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange: fakeExchangeName,
	})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:  fakeExchangeName,
		AssetType: "upsideprofitcontract",
		Pair:      &gctrpc.CurrencyPair{},
	})
	require.ErrorIs(t, err, errExpectedTestError)

	_, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:  fakeExchangeName,
		AssetType: "spot",
		Pair:      &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:  int64(kline.OneDay),
	})
	require.ErrorIs(t, err, errInvalidStrategy)

	resp, err := s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:      fakeExchangeName,
		AssetType:     "spot",
		Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:      int64(kline.OneDay),
		AlgorithmType: "twap",
	})
	require.NoError(t, err)

	if resp.Signals["TWAP"].Signals[0] != 1337 {
		t.Fatalf("received: '%v' but expected: '%v'", resp.Signals["TWAP"].Signals[0], 1337)
	}

	resp, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:      fakeExchangeName,
		AssetType:     "spot",
		Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:      int64(kline.OneDay),
		AlgorithmType: "vwap",
	})
	require.NoError(t, err)

	if len(resp.Signals["VWAP"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["VWAP"].Signals), 33)
	}

	resp, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:      fakeExchangeName,
		AssetType:     "spot",
		Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:      int64(kline.OneDay),
		AlgorithmType: "atr",
		Period:        9,
	})
	require.NoError(t, err)

	if len(resp.Signals["ATR"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["ATR"].Signals), 33)
	}

	resp, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:              fakeExchangeName,
		AssetType:             "spot",
		Pair:                  &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:              int64(kline.OneDay),
		AlgorithmType:         "bbands",
		Period:                9,
		StandardDeviationUp:   0.5,
		StandardDeviationDown: 0.5,
	})
	require.NoError(t, err)

	if len(resp.Signals["UPPER"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["UPPER"].Signals), 33)
	}

	if len(resp.Signals["MIDDLE"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["MIDDLE"].Signals), 33)
	}

	if len(resp.Signals["LOWER"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["LOWER"].Signals), 33)
	}

	resp, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:      fakeExchangeName,
		AssetType:     "spot",
		Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		OtherPair:     &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:      int64(kline.OneDay),
		AlgorithmType: "COCO",
		Period:        9,
	})
	require.NoError(t, err)

	if len(resp.Signals["COCO"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["COCO"].Signals), 33)
	}

	resp, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:      fakeExchangeName,
		AssetType:     "spot",
		Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:      int64(kline.OneDay),
		AlgorithmType: "sma",
		Period:        9,
	})
	require.NoError(t, err)

	if len(resp.Signals["SMA"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["SMA"].Signals), 33)
	}

	resp, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:      fakeExchangeName,
		AssetType:     "spot",
		Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:      int64(kline.OneDay),
		AlgorithmType: "ema",
		Period:        9,
	})
	require.NoError(t, err)

	if len(resp.Signals["EMA"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["EMA"].Signals), 33)
	}

	resp, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:      fakeExchangeName,
		AssetType:     "spot",
		Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:      int64(kline.OneDay),
		AlgorithmType: "macd",
		Period:        9,
		FastPeriod:    12,
		SlowPeriod:    26,
	})
	require.NoError(t, err)

	if len(resp.Signals["MACD"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["MACD"].Signals), 33)
	}

	if len(resp.Signals["SIGNAL"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["SIGNAL"].Signals), 33)
	}

	if len(resp.Signals["HISTOGRAM"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["HISTOGRAM"].Signals), 33)
	}

	resp, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:      fakeExchangeName,
		AssetType:     "spot",
		Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:      int64(kline.OneDay),
		AlgorithmType: "mfi",
		Period:        9,
	})
	require.NoError(t, err)

	if len(resp.Signals["MFI"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["MFI"].Signals), 33)
	}

	resp, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:      fakeExchangeName,
		AssetType:     "spot",
		Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:      int64(kline.OneDay),
		AlgorithmType: "obv",
		Period:        9,
	})
	require.NoError(t, err)

	if len(resp.Signals["OBV"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["OBV"].Signals), 33)
	}

	resp, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:      fakeExchangeName,
		AssetType:     "spot",
		Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:      int64(kline.OneDay),
		AlgorithmType: "rsi",
		Period:        9,
	})
	require.NoError(t, err)

	if len(resp.Signals["RSI"].Signals) != 33 {
		t.Fatalf("received: '%v' but expected: '%v'", len(resp.Signals["RSI"].Signals), 33)
	}
}

func TestGetMarginRatesHistory(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-usd")
	require.NoError(t, err)

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		AssetEnabled: true,
		ConfigFormat: &currency.PairFormat{},
		Available:    currency.Pairs{cp},
		Enabled:      currency.Pairs{cp},
	}
	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{
		Engine: &Engine{
			ExchangeManager:      em,
			currencyStateManager: getDummyStateManager(em),
		},
	}
	_, err = s.GetMarginRatesHistory(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	request := &gctrpc.GetMarginRatesHistoryRequest{}
	_, err = s.GetMarginRatesHistory(t.Context(), request)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	request.Exchange = fakeExchangeName
	_, err = s.GetMarginRatesHistory(t.Context(), request)
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	request.Asset = asset.Spot.String()
	_, err = s.GetMarginRatesHistory(t.Context(), request)
	assert.ErrorIs(t, err, currency.ErrCurrencyNotFound)

	request.Currency = "usd"
	_, err = s.GetMarginRatesHistory(t.Context(), request)
	assert.NoError(t, err)

	request.GetBorrowRates = true
	request.GetLendingPayments = true
	request.GetBorrowCosts = true
	request.GetPredictedRate = true
	request.IncludeAllRates = true
	resp, err := s.GetMarginRatesHistory(t.Context(), request)
	assert.NoError(t, err)

	if len(resp.Rates) == 0 {
		t.Errorf("received '%v' expected '%v'", len(resp.Rates), 1)
	}
	if resp.PredictedRate == nil {
		t.Errorf("received '%v' expected '%v'", nil, "not nil")
	}
	if resp.TakerFeeRate != "1337" {
		t.Errorf("received '%v' expected '%v'", resp.TakerFeeRate, "1337")
	}
	if resp.SumLendingPayments != "1337" {
		t.Errorf("received '%v' expected '%v'", resp.SumLendingPayments, "1337")
	}
	if resp.AvgBorrowSize != "1337" {
		t.Errorf("received '%v' expected '%v'", resp.AvgBorrowSize, "1337")
	}
	if resp.AvgLendingSize != "1337" {
		t.Errorf("received '%v' expected '%v'", resp.AvgLendingSize, "1337")
	}
	if resp.SumBorrowCosts != "1337" {
		t.Errorf("received '%v' expected '%v'", resp.SumBorrowCosts, "1337")
	}

	request.CalculateOffline = true
	_, err = s.GetMarginRatesHistory(t.Context(), request)
	assert.ErrorIs(t, err, common.ErrCannotCalculateOffline)

	request.TakerFeeRate = "-1337"
	_, err = s.GetMarginRatesHistory(t.Context(), request)
	assert.ErrorIs(t, err, common.ErrCannotCalculateOffline)

	request.TakerFeeRate = "1337"
	_, err = s.GetMarginRatesHistory(t.Context(), request)
	assert.ErrorIs(t, err, common.ErrCannotCalculateOffline)

	request.Rates = []*gctrpc.MarginRate{
		{
			Time:       time.Now().Format(common.SimpleTimeFormatWithTimezone),
			HourlyRate: "1337",
		},
	}
	_, err = s.GetMarginRatesHistory(t.Context(), request)
	assert.NoError(t, err)

	request.Rates = []*gctrpc.MarginRate{
		{
			Time:           time.Now().Format(common.SimpleTimeFormatWithTimezone),
			HourlyRate:     "1337",
			LendingPayment: &gctrpc.LendingPayment{Size: "1337"},
			BorrowCost:     &gctrpc.BorrowCost{Size: "1337"},
		},
	}
	_, err = s.GetMarginRatesHistory(t.Context(), request)
	assert.NoError(t, err)
}

func TestGetFundingRates(t *testing.T) {
	t.Parallel()

	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-perp")
	if err != nil {
		t.Fatal(err)
	}

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	err = b.CurrencyPairs.Store(asset.Futures, &currency.PairStore{
		AssetEnabled:  true,
		RequestFormat: &currency.PairFormat{Delimiter: "-"},
		ConfigFormat:  &currency.PairFormat{Delimiter: "-"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	})
	if err != nil {
		t.Fatal(err)
	}

	err = b.CurrencyPairs.Store(asset.Spot, &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	})
	if err != nil {
		t.Fatal(err)
	}
	b.Features.Supports.FuturesCapabilities.FundingRates = true
	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	var wg sync.WaitGroup
	om, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{FuturesTrackingSeekDuration: time.Hour})
	assert.NoError(t, err)

	om.started.Store(true)
	s := RPCServer{
		Engine: &Engine{
			ExchangeManager:      em,
			currencyStateManager: getDummyStateManager(em),
			OrderManager:         om,
		},
	}

	_, err = s.GetFundingRates(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	request := &gctrpc.GetFundingRatesRequest{
		Exchange:         "",
		Asset:            "",
		Pair:             nil,
		StartDate:        "",
		EndDate:          "",
		IncludePredicted: false,
		IncludePayments:  false,
	}
	_, err = s.GetFundingRates(t.Context(), request)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	request.Exchange = exch.GetName()
	_, err = s.GetFundingRates(t.Context(), request)
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	request.Asset = asset.Spot.String()
	_, err = s.GetFundingRates(t.Context(), request)
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	request.Asset = asset.Futures.String()
	request.Pair = &gctrpc.CurrencyPair{
		Delimiter: cp.Delimiter,
		Base:      cp.Base.String(),
		Quote:     cp.Quote.String(),
	}
	request.IncludePredicted = true
	request.IncludePayments = true
	_, err = s.GetFundingRates(t.Context(), request)
	assert.NoError(t, err)
}

func TestGetLatestFundingRate(t *testing.T) {
	t.Parallel()

	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-perp")
	if err != nil {
		t.Fatal(err)
	}

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	err = b.CurrencyPairs.Store(asset.Futures, &currency.PairStore{
		AssetEnabled:  true,
		RequestFormat: &currency.PairFormat{Delimiter: "-"},
		ConfigFormat:  &currency.PairFormat{Delimiter: "-"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = b.CurrencyPairs.Store(asset.Spot, &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	})
	if err != nil {
		t.Fatal(err)
	}
	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	var wg sync.WaitGroup
	om, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{FuturesTrackingSeekDuration: time.Hour})
	assert.NoError(t, err)

	om.started.Store(true)
	s := RPCServer{
		Engine: &Engine{
			ExchangeManager:      em,
			currencyStateManager: getDummyStateManager(em),
			OrderManager:         om,
		},
	}

	_, err = s.GetLatestFundingRate(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	request := &gctrpc.GetLatestFundingRateRequest{
		Exchange:         "",
		Asset:            "",
		Pair:             nil,
		IncludePredicted: false,
	}
	_, err = s.GetLatestFundingRate(t.Context(), request)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	request.Exchange = exch.GetName()
	_, err = s.GetLatestFundingRate(t.Context(), request)
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	request.Asset = asset.Spot.String()
	_, err = s.GetLatestFundingRate(t.Context(), request)
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	request.Asset = asset.Futures.String()
	request.Pair = &gctrpc.CurrencyPair{
		Delimiter: cp.Delimiter,
		Base:      cp.Base.String(),
		Quote:     cp.Quote.String(),
	}
	request.IncludePredicted = true
	_, err = s.GetLatestFundingRate(t.Context(), request)
	assert.NoError(t, err)
}

func TestGetManagedPosition(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-perp")
	if err != nil {
		t.Fatal(err)
	}
	cp2, err := currency.NewPairFromString("btc-usd")
	if err != nil {
		t.Fatal(err)
	}

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Futures] = &currency.PairStore{
		AssetEnabled:  true,
		RequestFormat: &currency.PairFormat{Delimiter: "-"},
		ConfigFormat:  &currency.PairFormat{Delimiter: "-"},
		Available:     currency.Pairs{cp, cp2},
		Enabled:       currency.Pairs{cp, cp2},
	}
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp, cp2},
		Enabled:       currency.Pairs{cp, cp2},
	}
	b.Features.Supports.FuturesCapabilities.OrderManagerPositionTracking = true
	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	var wg sync.WaitGroup
	om, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{FuturesTrackingSeekDuration: time.Hour})
	assert.NoError(t, err)

	om.started.Store(true)
	s := RPCServer{
		Engine: &Engine{
			ExchangeManager:      em,
			currencyStateManager: getDummyStateManager(em),
			OrderManager:         om,
		},
	}
	_, err = s.GetManagedPosition(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	request := &gctrpc.GetManagedPositionRequest{}
	_, err = s.GetManagedPosition(t.Context(), request)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	request.Pair = &gctrpc.CurrencyPair{
		Delimiter: "-",
		Base:      "BTC",
		Quote:     "USD",
	}
	_, err = s.GetManagedPosition(t.Context(), request)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	request.Exchange = fakeExchangeName
	_, err = s.GetManagedPosition(t.Context(), request)
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	request.Asset = asset.Spot.String()
	_, err = s.GetManagedPosition(t.Context(), request)
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	request.Asset = asset.Futures.String()
	s.OrderManager, err = SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{FuturesTrackingSeekDuration: time.Hour})
	assert.NoError(t, err)

	s.OrderManager.started.Store(true)
	s.OrderManager.activelyTrackFuturesPositions = true
	_, err = s.GetManagedPosition(t.Context(), request)
	assert.ErrorIs(t, err, futures.ErrPositionNotFound)

	err = s.OrderManager.orderStore.futuresPositionController.TrackNewOrder(&order.Detail{
		Leverage:             1337,
		Price:                1337,
		Amount:               1337,
		LimitPriceUpper:      1337,
		LimitPriceLower:      1337,
		TriggerPrice:         1337,
		AverageExecutedPrice: 1337,
		QuoteAmount:          1337,
		ExecutedAmount:       1337,
		RemainingAmount:      1337,
		Cost:                 1337,
		Exchange:             fakeExchangeName,
		OrderID:              "1337",
		Type:                 order.Market,
		Side:                 order.Buy,
		Status:               order.Filled,
		AssetType:            asset.Futures,
		Date:                 time.Now(),
		LastUpdated:          time.Now(),
		Pair:                 cp2,
		Trades: []order.TradeHistory{
			{
				Timestamp: time.Now(),
				Side:      order.Buy,
			},
		},
	})
	assert.NoError(t, err)

	_, err = s.GetManagedPosition(t.Context(), request)
	assert.NoError(t, err)
}

func TestGetAllManagedPositions(t *testing.T) {
	t.Parallel()

	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-perp")
	if err != nil {
		t.Fatal(err)
	}
	cp2, err := currency.NewPairFromString("btc-usd")
	if err != nil {
		t.Fatal(err)
	}

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Futures] = &currency.PairStore{
		AssetEnabled:  true,
		RequestFormat: &currency.PairFormat{Delimiter: "-"},
		ConfigFormat:  &currency.PairFormat{Delimiter: "-"},
		Available:     currency.Pairs{cp, cp2},
		Enabled:       currency.Pairs{cp, cp2},
	}
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp, cp2},
		Enabled:       currency.Pairs{cp, cp2},
	}
	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	var wg sync.WaitGroup
	om, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{FuturesTrackingSeekDuration: time.Hour})
	assert.NoError(t, err)

	om.started.Store(true)
	s := RPCServer{
		Engine: &Engine{
			ExchangeManager:      em,
			currencyStateManager: getDummyStateManager(em),
			OrderManager:         om,
		},
	}
	_, err = s.GetAllManagedPositions(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	request := &gctrpc.GetAllManagedPositionsRequest{}
	s.OrderManager, err = SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{FuturesTrackingSeekDuration: time.Hour, ActivelyTrackFuturesPositions: true})
	assert.NoError(t, err)

	s.OrderManager.started.Store(true)
	_, err = s.GetAllManagedPositions(t.Context(), request)
	assert.ErrorIs(t, err, futures.ErrNoPositionsFound)

	err = s.OrderManager.orderStore.futuresPositionController.TrackNewOrder(&order.Detail{
		Leverage:             1337,
		Price:                1337,
		Amount:               1337,
		LimitPriceUpper:      1337,
		LimitPriceLower:      1337,
		TriggerPrice:         1337,
		AverageExecutedPrice: 1337,
		QuoteAmount:          1337,
		ExecutedAmount:       1337,
		RemainingAmount:      1337,
		Cost:                 1337,
		Fee:                  1.5,
		FeeAsset:             currency.USDT,
		Exchange:             fakeExchangeName,
		OrderID:              "1337",
		Type:                 order.Market,
		Side:                 order.Buy,
		Status:               order.Filled,
		AssetType:            asset.Futures,
		Date:                 time.Now(),
		LastUpdated:          time.Now(),
		Pair:                 cp2,
	})
	assert.NoError(t, err)

	request.IncludePredictedRate = true
	request.GetFundingPayments = true
	request.IncludeFullFundingRates = true
	request.IncludeFullOrderData = true
	resp, err := s.GetAllManagedPositions(t.Context(), request)
	require.NoError(t, err)
	require.NotEmpty(t, resp.GetPositions(), "positions must be returned")
	require.NotEmpty(t, resp.GetPositions()[0].GetOrders(), "position orders must be returned")
	assert.Equal(t, "USDT", resp.GetPositions()[0].GetOrders()[0].GetFeeCurrency(), "the managed position's order should carry its fee currency")
}

func TestOrderbookItems(t *testing.T) {
	t.Parallel()
	levels := orderbook.Levels{
		{Price: 1.234567891234567, Amount: 0.00000000123, StrPrice: "1.234567891234567890", StrAmount: "0.0000000012300", ID: 17},
		{Price: 1, Amount: 2, ID: 18},
	}
	for _, tc := range []struct {
		name       string
		levels     orderbook.Levels
		includeIDs bool
		want       []*gctrpc.OrderbookItem
	}{
		{name: "nil", want: []*gctrpc.OrderbookItem{}},
		{name: "empty", levels: orderbook.Levels{}, includeIDs: true, want: []*gctrpc.OrderbookItem{}},
		{
			name: "single level", levels: levels[:1],
			want: []*gctrpc.OrderbookItem{
				{Price: 1.234567891234567, Amount: 0.00000000123, StrPrice: "1.234567891234567890", StrAmount: "0.0000000012300"},
			},
		},
		{
			name: "snapshot levels", levels: levels,
			want: []*gctrpc.OrderbookItem{
				{Price: 1.234567891234567, Amount: 0.00000000123, StrPrice: "1.234567891234567890", StrAmount: "0.0000000012300"},
				{Price: 1, Amount: 2},
			},
		},
		{
			name: "stream levels", levels: levels, includeIDs: true,
			want: []*gctrpc.OrderbookItem{
				{Price: 1.234567891234567, Amount: 0.00000000123, StrPrice: "1.234567891234567890", StrAmount: "0.0000000012300", Id: 17},
				{Price: 1, Amount: 2, Id: 18},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := orderbookItems(tc.levels, tc.includeIDs)
			require.Len(t, got, len(tc.want), "conversion must retain every level")
			assert.NotNil(t, got, "empty inputs should retain the existing empty-slice response")
			for i := range tc.want {
				assert.True(t, proto.Equal(tc.want[i], got[i]), "conversion should preserve level values and ordering with IDs only for streams")
			}
		})
	}
}

func TestGetOrderbookMovement(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	require.NoError(t, err, "NewExchangeByName must not error")

	exch.SetDefaults()
	b := exch.GetBase()
	uniqueFakeExchangeName := newUniqueFakeExchangeName()
	b.Name = uniqueFakeExchangeName
	b.Enabled = true

	cp := currency.NewPairWithDelimiter("btc", "metal", "-")

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	}

	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}

	req := &gctrpc.GetOrderbookMovementRequest{}
	_, err = s.GetOrderbookMovement(t.Context(), req)
	require.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	req.Exchange = uniqueFakeExchangeName
	_, err = s.GetOrderbookMovement(t.Context(), req)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	req.Asset = asset.Spot.String()
	req.Pair = &gctrpc.CurrencyPair{}
	_, err = s.GetOrderbookMovement(t.Context(), req)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	req.Pair = &gctrpc.CurrencyPair{
		Base:  currency.BTC.String(),
		Quote: currency.METAL.String(),
	}
	_, err = s.GetOrderbookMovement(t.Context(), req)
	if !strings.Contains(err.Error(), "cannot find orderbook") {
		t.Fatalf("received: '%+v' but expected: '%v'", err, "cannot find orderbook")
	}

	depth, err := orderbook.DeployDepth(req.Exchange, currency.NewPair(currency.BTC, currency.METAL), asset.Spot)
	require.NoError(t, err, "orderbook.DeployDepth must not error")

	bid := []orderbook.Level{
		{Price: 10, Amount: 1},
		{Price: 9, Amount: 1},
		{Price: 8, Amount: 1},
		{Price: 7, Amount: 1},
	}
	ask := []orderbook.Level{
		{Price: 11, Amount: 1},
		{Price: 12, Amount: 1},
		{Price: 13, Amount: 1},
		{Price: 14, Amount: 1},
	}
	err = depth.LoadSnapshot(&orderbook.Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	require.NoError(t, err, "depth.LoadSnapshot must not error")

	_, err = s.GetOrderbookMovement(t.Context(), req)
	if err.Error() != "quote amount invalid" {
		t.Fatalf("received: '%+v' but expected: '%v'", err, "quote amount invalid")
	}

	req.Amount = 11
	move, err := s.GetOrderbookMovement(t.Context(), req)
	require.NoError(t, err)

	if move.Bought != 1 {
		t.Fatalf("received: '%v' but expected: '%v'", move.Bought, 1)
	}

	req.Sell = true
	req.Amount = 1
	move, err = s.GetOrderbookMovement(t.Context(), req)
	require.NoError(t, err)

	if move.Bought != 10 {
		t.Fatalf("received: '%v' but expected: '%v'", move.Bought, 10)
	}
}

func TestGetOrderbookAmountByNominal(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	require.NoError(t, err, "NewExchangeByName must not error")

	exch.SetDefaults()
	b := exch.GetBase()
	uniqueFakeExchangeName := newUniqueFakeExchangeName()
	b.Name = uniqueFakeExchangeName
	b.Enabled = true

	cp := currency.NewPairWithDelimiter("btc", "meme", "-")

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	}

	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}

	req := &gctrpc.GetOrderbookAmountByNominalRequest{}
	_, err = s.GetOrderbookAmountByNominal(t.Context(), req)
	require.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	req.Exchange = uniqueFakeExchangeName
	_, err = s.GetOrderbookAmountByNominal(t.Context(), req)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	req.Asset = asset.Spot.String()
	req.Pair = &gctrpc.CurrencyPair{}
	_, err = s.GetOrderbookAmountByNominal(t.Context(), req)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	req.Pair = &gctrpc.CurrencyPair{
		Base:  currency.BTC.String(),
		Quote: currency.MEME.String(),
	}
	_, err = s.GetOrderbookAmountByNominal(t.Context(), req)
	require.ErrorIs(t, err, orderbook.ErrOrderbookNotFound)

	depth, err := orderbook.DeployDepth(req.Exchange, currency.NewPair(currency.BTC, currency.MEME), asset.Spot)
	require.NoError(t, err, "orderbook.DeployDepth must not error")

	bid := []orderbook.Level{
		{Price: 10, Amount: 1},
		{Price: 9, Amount: 1},
		{Price: 8, Amount: 1},
		{Price: 7, Amount: 1},
	}
	ask := []orderbook.Level{
		{Price: 11, Amount: 1},
		{Price: 12, Amount: 1},
		{Price: 13, Amount: 1},
		{Price: 14, Amount: 1},
	}
	err = depth.LoadSnapshot(&orderbook.Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	require.NoError(t, err, "depth.LoadSnapshot must not error")

	nominal, err := s.GetOrderbookAmountByNominal(t.Context(), req)
	require.NoError(t, err)

	if nominal.AmountRequired != 11 {
		t.Fatalf("received: '%v' but expected: '%v'", nominal.AmountRequired, 11)
	}

	req.Sell = true
	nominal, err = s.GetOrderbookAmountByNominal(t.Context(), req)
	require.NoError(t, err)

	if nominal.AmountRequired != 1 {
		t.Fatalf("received: '%v' but expected: '%v'", nominal.AmountRequired, 1)
	}
}

func TestGetOrderbookAmountByImpact(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	require.NoError(t, err, "NewExchangeByName must not error")

	exch.SetDefaults()
	b := exch.GetBase()
	uniqueFakeExchangeName := newUniqueFakeExchangeName()
	b.Name = uniqueFakeExchangeName
	b.Enabled = true

	cp := currency.NewPairWithDelimiter("btc", "mad", "-")

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	}

	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}

	req := &gctrpc.GetOrderbookAmountByImpactRequest{}
	_, err = s.GetOrderbookAmountByImpact(t.Context(), req)
	require.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	req.Exchange = uniqueFakeExchangeName
	_, err = s.GetOrderbookAmountByImpact(t.Context(), req)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	req.Asset = asset.Spot.String()
	req.Pair = &gctrpc.CurrencyPair{}
	_, err = s.GetOrderbookAmountByImpact(t.Context(), req)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	req.Pair = &gctrpc.CurrencyPair{
		Base:  currency.BTC.String(),
		Quote: currency.MAD.String(),
	}
	_, err = s.GetOrderbookAmountByImpact(t.Context(), req)
	require.ErrorIs(t, err, orderbook.ErrOrderbookNotFound)

	depth, err := orderbook.DeployDepth(req.Exchange, currency.NewPair(currency.BTC, currency.MAD), asset.Spot)
	require.NoError(t, err, "orderbook.DeployDepth must not error")

	bid := []orderbook.Level{
		{Price: 10, Amount: 1},
		{Price: 9, Amount: 1},
		{Price: 8, Amount: 1},
		{Price: 7, Amount: 1},
	}
	ask := []orderbook.Level{
		{Price: 11, Amount: 1},
		{Price: 12, Amount: 1},
		{Price: 13, Amount: 1},
		{Price: 14, Amount: 1},
	}
	err = depth.LoadSnapshot(&orderbook.Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	require.NoError(t, err, "depth.LoadSnapshot must not error")

	req.ImpactPercentage = 9.090909090909092
	impact, err := s.GetOrderbookAmountByImpact(t.Context(), req)
	require.NoError(t, err)

	if impact.AmountRequired != 11 {
		t.Fatalf("received: '%v' but expected: '%v'", impact.AmountRequired, 11)
	}

	req.Sell = true
	req.ImpactPercentage = 10
	impact, err = s.GetOrderbookAmountByImpact(t.Context(), req)
	require.NoError(t, err)

	if impact.AmountRequired != 1 {
		t.Fatalf("received: '%v' but expected: '%v'", impact.AmountRequired, 1)
	}
}

func TestChangePositionMargin(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-mad")
	if err != nil {
		t.Fatal(err)
	}

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.USDTMarginedFutures] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	}

	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	_, err = s.ChangePositionMargin(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	req := &gctrpc.ChangePositionMarginRequest{}
	_, err = s.ChangePositionMargin(t.Context(), req)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	req.Exchange = fakeExchangeName
	req.Pair = &gctrpc.CurrencyPair{
		Delimiter: "-",
		Base:      cp.Base.String(),
		Quote:     cp.Quote.String(),
	}
	req.Asset = asset.USDTMarginedFutures.String()
	req.MarginSide = "BOTH"
	req.OriginalAllocatedMargin = 1337
	req.NewAllocatedMargin = 1338
	req.MarginType = "isolated"
	_, err = s.ChangePositionMargin(t.Context(), req)
	assert.NoError(t, err)
}

func TestSetLeverage(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-mad")
	if err != nil {
		t.Fatal(err)
	}

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.USDTMarginedFutures] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	}

	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	_, err = s.SetLeverage(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	req := &gctrpc.SetLeverageRequest{}
	_, err = s.SetLeverage(t.Context(), req)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	req.Exchange = fakeExchangeName
	req.Pair = &gctrpc.CurrencyPair{
		Delimiter: "-",
		Base:      cp.Base.String(),
		Quote:     cp.Quote.String(),
	}
	req.UnderlyingPair = &gctrpc.CurrencyPair{
		Delimiter: "-",
		Base:      cp.Base.String(),
		Quote:     cp.Quote.String(),
	}
	req.Asset = asset.USDTMarginedFutures.String()
	req.MarginType = "isolated"
	req.Leverage = 1337
	_, err = s.SetLeverage(t.Context(), req)
	assert.NoError(t, err)

	req.OrderSide = "lol"
	_, err = s.SetLeverage(t.Context(), req)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid)

	req.OrderSide = order.Long.String()
	_, err = s.SetLeverage(t.Context(), req)
	assert.NoError(t, err)
}

func TestGetLeverage(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-mad")
	if err != nil {
		t.Fatal(err)
	}

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.USDTMarginedFutures] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	}

	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	_, err = s.GetLeverage(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	req := &gctrpc.GetLeverageRequest{}
	_, err = s.GetLeverage(t.Context(), req)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	req.Exchange = fakeExchangeName
	req.Pair = &gctrpc.CurrencyPair{
		Delimiter: "-",
		Base:      cp.Base.String(),
		Quote:     cp.Quote.String(),
	}
	req.UnderlyingPair = &gctrpc.CurrencyPair{
		Delimiter: "-",
		Base:      cp.Base.String(),
		Quote:     cp.Quote.String(),
	}
	req.Asset = asset.USDTMarginedFutures.String()
	req.MarginType = "isolated"
	lev, err := s.GetLeverage(t.Context(), req)
	assert.NoError(t, err)

	if lev.Leverage != 1337 {
		t.Errorf("received '%v' expected '%v'", lev, 1337)
	}

	req.OrderSide = "lol"
	_, err = s.GetLeverage(t.Context(), req)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid)

	req.OrderSide = order.Long.String()
	_, err = s.GetLeverage(t.Context(), req)
	assert.NoError(t, err)
}

func TestSetMarginType(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-mad")
	if err != nil {
		t.Fatal(err)
	}

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.USDTMarginedFutures] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	}

	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	_, err = s.SetMarginType(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	req := &gctrpc.SetMarginTypeRequest{}
	_, err = s.SetMarginType(t.Context(), req)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	req.Exchange = fakeExchangeName
	req.Pair = &gctrpc.CurrencyPair{
		Delimiter: "-",
		Base:      cp.Base.String(),
		Quote:     cp.Quote.String(),
	}
	req.Asset = asset.USDTMarginedFutures.String()
	req.MarginType = "isolated"
	_, err = s.SetMarginType(t.Context(), req)
	assert.NoError(t, err)
}

func TestSetCollateralMode(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-mad")
	if err != nil {
		t.Fatal(err)
	}

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.USDTMarginedFutures] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	}

	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	_, err = s.SetCollateralMode(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	req := &gctrpc.SetCollateralModeRequest{}
	_, err = s.SetCollateralMode(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	req.Exchange = fakeExchangeName
	req.Asset = asset.USDTMarginedFutures.String()
	req.CollateralMode = "single"
	_, err = s.SetCollateralMode(t.Context(), req)
	assert.NoError(t, err)
}

func TestGetCollateralMode(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.USDTMarginedFutures] = &currency.PairStore{
		AssetEnabled: true,
	}

	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	_, err = s.GetCollateralMode(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	req := &gctrpc.GetCollateralModeRequest{}
	_, err = s.GetCollateralMode(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	req.Exchange = fakeExchangeName
	req.Asset = asset.USDTMarginedFutures.String()
	_, err = s.GetCollateralMode(t.Context(), req)
	assert.NoError(t, err)
}

func TestGetOpenInterest(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	assert.NoError(t, err)

	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.USDTMarginedFutures] = &currency.PairStore{
		AssetEnabled: true,
	}

	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	assert.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	_, err = s.GetOpenInterest(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	req := &gctrpc.GetOpenInterestRequest{}
	_, err = s.GetOpenInterest(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	req.Exchange = fakeExchangeName
	_, err = s.GetOpenInterest(t.Context(), req)
	assert.NoError(t, err)

	req.Data = append(req.Data, &gctrpc.OpenInterestDataRequest{
		Asset: asset.USDTMarginedFutures.String(),
		Pair:  &gctrpc.CurrencyPair{Base: currency.BTC.String(), Quote: currency.USDT.String()},
	})
	_, err = s.GetOpenInterest(t.Context(), req)
	assert.NoError(t, err)
}

// reservedPorts holds the ports reserveAddress has handed to tests that are still running
var reservedPorts sync.Map

// reserveAddress returns an address on host with a free port for a server the test starts
// Ports below the ephemeral range are never assigned to listeners on port 0 or to outgoing connections. That range starts
// at 32768 on Linux and 49152 on macOS and Windows by default, so unless a host lowers it, none of those can take this
// port before the test's server binds it
func reserveAddress(t *testing.T, host string) string {
	t.Helper()
	listenConfig := net.ListenConfig{}
	for range 100 {
		port := 10000 + rand.IntN(10000) //nolint:gosec // a test port needs no cryptographic randomness
		if _, taken := reservedPorts.LoadOrStore(port, struct{}{}); taken {
			continue
		}
		address := net.JoinHostPort(host, strconv.Itoa(port))
		lis, err := listenConfig.Listen(t.Context(), "tcp", address)
		if err != nil {
			reservedPorts.Delete(port)
			continue
		}
		require.NoError(t, lis.Close(), "Close must not error")
		t.Cleanup(func() { reservedPorts.Delete(port) })
		return address
	}
	require.FailNow(t, "reserveAddress must find a free port")
	return ""
}

// Serial, so each release can be checked once its subtest has ended
func TestReserveAddress(t *testing.T) {
	for _, host := range []string{"localhost", "127.0.0.1"} {
		var port int
		t.Run(host, func(t *testing.T) {
			address := reserveAddress(t, host)
			addressHost, portText, err := net.SplitHostPort(address)
			require.NoError(t, err, "SplitHostPort must not error")
			assert.Equal(t, host, addressHost, "reserveAddress should keep the host")
			port, err = strconv.Atoi(portText)
			require.NoError(t, err, "Atoi must not error")
			assert.GreaterOrEqual(t, port, 10000, "reserveAddress should pick a port from 10000")
			assert.Less(t, port, 20000, "reserveAddress should pick a port below 20000")
			_, held := reservedPorts.Load(port)
			assert.True(t, held, "reserveAddress should hold the port while its test runs")
			listenConfig := net.ListenConfig{}
			lis, err := listenConfig.Listen(t.Context(), "tcp", address)
			require.NoError(t, err, "the reserved port must be free to listen on")
			assert.NoError(t, lis.Close(), "Close should not error")
		})
		_, held := reservedPorts.Load(port)
		assert.False(t, held, "reserveAddress should release the port once its test has ended")
	}
}

func TestStartRPCRESTProxy(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	tempDirTLS := filepath.Join(tempDir, "tls")
	require.NoError(t, genCert(tempDirTLS), "genCert must not error")

	// The default configuration listens on localhost, which also verifies the TLS certificate's localhost DNS name
	gRPCAddress, proxyAddress := reserveAddress(t, "localhost"), reserveAddress(t, "localhost")

	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err, "NewExchangeByName must not error")
	exchName := newUniqueFakeExchangeName()
	b := exch.GetBase()
	b.Name = exchName
	b.Enabled = true
	b.CurrencyPairs.Pairs = map[asset.Item]*currency.PairStore{asset.Spot: {AssetEnabled: true}}
	b.SetCredentials(&accounts.Credentials{Key: "mainkey", Secret: "mainsecret", SubAccount: "main"})
	require.NoError(t, em.Add(fExchange{IBotExchange: exch}), "Add must not error")

	e := &Engine{
		Config: &config.Config{
			RemoteControl: config.RemoteControlConfig{
				Username: "bobmarley",
				Password: "Sup3rdup3rS3cr3t",
				GRPC: config.GRPCConfig{
					Enabled:                true,
					ListenAddress:          gRPCAddress,
					GRPCProxyListenAddress: proxyAddress,
				},
			},
		},
		Settings: Settings{
			DataDir:      tempDir,
			CoreSettings: CoreSettings{EnableGRPCProxy: true},
		},
		ExchangeManager: em,
	}

	fakeTime := time.Now().Add(-time.Hour)
	e.uptime = fakeTime

	rpcCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	StartRPCServer(rpcCtx, e)

	require.Eventually(t, func() bool {
		dialer := net.Dialer{Timeout: 100 * time.Millisecond}
		conn, err := dialer.DialContext(t.Context(), "tcp", proxyAddress)
		return err == nil && conn.Close() == nil
	}, 5*time.Second, 10*time.Millisecond, "gRPC proxy must accept TCP connections after startup")

	certFile := filepath.Join(tempDirTLS, "cert.pem")
	caCert, err := os.ReadFile(certFile)
	require.NoError(t, err, "ReadFile must not error")
	caCertPool := x509.NewCertPool()
	ok := caCertPool.AppendCertsFromPEM(caCert)
	require.True(t, ok, "AppendCertsFromPEM must return true")
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: caCertPool, MinVersion: tls.VersionTLS12}}, Timeout: 5 * time.Second}
	t.Cleanup(client.CloseIdleConnections)

	for _, creds := range []struct {
		testDescription string
		username        string
		password        string
	}{
		{"Valid credentials", "bobmarley", "Sup3rdup3rS3cr3t"},
		{"Valid username but invalid password", "bobmarley", "wrongpass"},
		{"Invalid username but valid password", "bonk", "Sup3rdup3rS3cr3t"},
		{"Invalid username and password despite glorious credentials", "bonk", "wif"},
	} {
		t.Run(creds.testDescription, func(t *testing.T) {
			t.Parallel()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+proxyAddress+"/v1/getinfo", http.NoBody)
			require.NoError(t, err, "NewRequestWithContext must not error")
			req.SetBasicAuth(creds.username, creds.password)
			// the server measures uptime while handling the request, so it must fall within this window; bounding it
			// here keeps slow response decoding, such as a JSON backend compiling its decoder, out of the measurement
			sentAfter := time.Since(fakeTime)
			resp, err := client.Do(req)
			require.NoError(t, err, "Do must not error")
			defer resp.Body.Close()
			receivedBy := time.Since(fakeTime)

			if creds.username == "bobmarley" && creds.password == "Sup3rdup3rS3cr3t" {
				var info gctrpc.GetInfoResponse
				err = json.NewDecoder(resp.Body).Decode(&info)
				require.NoError(t, err, "Decode must not error")

				uptimeDuration, err := time.ParseDuration(info.Uptime)
				require.NoError(t, err, "ParseDuration must not error")
				assert.GreaterOrEqual(t, uptimeDuration, sentAfter, "Uptime should be measured after the request was sent")
				assert.LessOrEqual(t, uptimeDuration, receivedBy, "Uptime should be measured before the response arrived")
			} else {
				respBody, err := io.ReadAll(resp.Body)
				require.NoError(t, err, "ReadAll must not error")
				assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "HTTP status code should be 401")
				assert.Equal(t, "Access denied\n", string(respBody), "Response body should be 'Access denied\n'")
			}
		})
	}

	t.Run("Metadata forwarding", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name           string
			header         string
			value          string
			wantSubAccount string
		}{
			{name: "No metadata header", wantSubAccount: "main"},
			{name: "Sub-account override", header: "Grpc-Metadata-Apicredentials", value: "subaccount:sub", wantSubAccount: "sub"},
			{name: "Lower-case sub-account override", header: "grpc-metadata-apicredentials", value: "subaccount:sub", wantSubAccount: "sub"},
			{name: "Credentials override", header: "Grpc-Metadata-Apicredentials", value: "key:altkey,secret:altsecret,subaccount:alt", wantSubAccount: "alt"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+proxyAddress+"/v1/getaccountbalances?asset_type=spot&exchange="+exchName, http.NoBody)
				require.NoError(t, err, "NewRequestWithContext must not error")
				req.SetBasicAuth("bobmarley", "Sup3rdup3rS3cr3t")
				if tc.header != "" {
					req.Header[tc.header] = []string{tc.value} // Header.Set would canonicalise the lower-case spelling
				}
				resp, err := client.Do(req)
				require.NoError(t, err, "Do must not error")
				defer resp.Body.Close()
				respBody, err := io.ReadAll(resp.Body)
				require.NoError(t, err, "ReadAll must not error")
				require.Equalf(t, http.StatusOK, resp.StatusCode, "HTTP status code must be 200, body: %s", respBody)

				var balances gctrpc.GetAccountBalancesResponse
				require.NoError(t, protojson.Unmarshal(respBody, &balances), "protojson.Unmarshal must not error")
				require.Len(t, balances.Accounts, 1, "response must contain one account")
				assert.Equal(t, tc.wantSubAccount, balances.Accounts[0].Id, "balances should be for the sub-account the request resolved to")
			})
		}
	})
}

func TestRPCProxyAuthClient(t *testing.T) {
	t.Parallel()

	s := new(RPCServer)
	s.Engine = &Engine{
		Config: &config.Config{
			RemoteControl: config.RemoteControlConfig{
				Username: "bobmarley",
				Password: "Sup3rdup3rS3cr3t",
			},
		},
	}

	dummyHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, err := w.Write([]byte("MEOW"))
		assert.NoError(t, err, "Write should not error")
	})

	handler := s.authClient(dummyHandler)

	for _, creds := range []struct {
		testDescription string
		username        string
		password        string
	}{
		{"Valid credentials", "bobmarley", "Sup3rdup3rS3cr3t"},
		{"Valid username but invalid password", "bobmarley", "wrongpass"},
		{"Invalid username but valid password", "bonk", "Sup3rdup3rS3cr3t"},
		{"Invalid username and password despite glorious credentials", "bonk", "wif"},
	} {
		t.Run(creds.testDescription, func(t *testing.T) {
			t.Parallel()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			require.NoError(t, err, "NewRequestWithContext must not error")
			req.SetBasicAuth(creds.username, creds.password)
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			if creds.username == "bobmarley" && creds.password == "Sup3rdup3rS3cr3t" {
				assert.Equal(t, http.StatusOK, rr.Code, "HTTP status code should be 200")
				assert.Equal(t, "MEOW", rr.Body.String(), "Response body should be 'MEOW'")
			} else {
				assert.Equal(t, http.StatusUnauthorized, rr.Code, "HTTP status code should be 401")
				assert.Equal(t, "Access denied\n", rr.Body.String(), "Response body should be 'Access denied\n'")
			}
		})
	}
}

func TestRPCProxyHeaderMatcher(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		header  string
		wantKey string
		wantOK  bool
	}{
		{header: "Grpc-Metadata-Apicredentials", wantKey: "apicredentials", wantOK: true},
		{header: "grpc-metadata-apicredentials", wantKey: "apicredentials", wantOK: true},
		{header: "Grpc-Metadata-Verbose", wantKey: "verbose", wantOK: true},
		{header: "Grpc-Metadata-Authorization"},
		{header: "Grpc-Metadata-Apicredentials-Bin"},
		{header: "Grpc-Metadata-Verbose-Bin"},
		{header: "Grpc-Metadata-Grpc-Metadata-Apicredentials"},
		{header: "Grpc-Metadata-Grpc-Metadata-Verbose"},
		{header: "Grpc-Metadata-"},
		{header: "X-Grpc-Metadata-Verbose"},
		{header: "Apicredentials"},
		{header: "Verbose"},
		{header: "User-Agent", wantKey: "grpcgateway-User-Agent", wantOK: true},
	} {
		t.Run(tc.header, func(t *testing.T) {
			t.Parallel()
			mdKey, ok := rpcProxyHeaderMatcher(tc.header)
			assert.Equalf(t, tc.wantOK, ok, "rpcProxyHeaderMatcher should report whether %q is forwarded", tc.header)
			assert.Equalf(t, tc.wantKey, mdKey, "rpcProxyHeaderMatcher should return the expected metadata key for %q", tc.header)
		})
	}
}

func TestStartRPCServerStopsListenerOnContextCancel(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	tempDirTLS := utils.GetTLSDir(tempDir)
	require.NoError(t, os.MkdirAll(tempDirTLS, os.ModePerm), "MkdirAll must not error")
	require.NoError(t, genCert(tempDirTLS), "genCert must not error")

	listenAddress := reserveAddress(t, "127.0.0.1")

	e := &Engine{
		Config: &config.Config{RemoteControl: config.RemoteControlConfig{
			GRPC: config.GRPCConfig{
				Enabled:       true,
				ListenAddress: listenAddress,
			},
		}},
		Settings: Settings{DataDir: tempDir},
	}

	rpcCtx, cancel := context.WithCancel(context.Background())
	StartRPCServer(rpcCtx, e)

	canDial := func() bool {
		dialer := net.Dialer{Timeout: 100 * time.Millisecond}
		conn, dialErr := dialer.DialContext(t.Context(), "tcp", listenAddress)
		if dialErr != nil {
			return false
		}
		_ = conn.Close()
		return true
	}

	assert.Eventually(t, canDial, 5*time.Second, 100*time.Millisecond, "gRPC listener should accept TCP connections after startup")
	cancel()
	assert.Eventually(t, func() bool { return !canDial() }, 5*time.Second, 100*time.Millisecond, "gRPC listener should close after context cancellation")
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	require.NoError(t, err)

	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	err = b.CurrencyPairs.Store(asset.Spot, &currency.PairStore{
		AssetEnabled:  true,
		Enabled:       []currency.Pair{currency.NewBTCUSDT()},
		Available:     []currency.Pair{currency.NewBTCUSDT()},
		RequestFormat: &currency.PairFormat{Uppercase: true},
		ConfigFormat:  &currency.PairFormat{Uppercase: true},
	})
	require.NoError(t, err)

	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	s := RPCServer{Engine: &Engine{ExchangeManager: em}}
	_, err = s.GetCurrencyTradeURL(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	req := &gctrpc.GetCurrencyTradeURLRequest{}
	_, err = s.GetCurrencyTradeURL(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	req.Exchange = fakeExchangeName
	_, err = s.GetCurrencyTradeURL(t.Context(), req)
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	req.Asset = "spot"
	_, err = s.GetCurrencyTradeURL(t.Context(), req)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	req.Pair = &gctrpc.CurrencyPair{
		Delimiter: "-",
		Base:      "btc",
		Quote:     "usdt",
	}
	resp, err := s.GetCurrencyTradeURL(t.Context(), req)
	assert.NoError(t, err)
	assert.NotEmpty(t, resp.Url)
}

type batchCancelRPCFake struct {
	fExchange
	cancelsReceived []order.Cancel
	resp            *order.CancelBatchResponse
	err             error
}

func (f *batchCancelRPCFake) CancelBatchOrders(_ context.Context, o []order.Cancel) (*order.CancelBatchResponse, error) {
	f.cancelsReceived = append(f.cancelsReceived, o...)
	return f.resp, f.err
}

func setupBatchCancelServer(t *testing.T, fake *batchCancelRPCFake) *RPCServer {
	t.Helper()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	require.NoError(t, err)

	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	err = b.CurrencyPairs.Store(asset.Spot, &currency.PairStore{
		AssetEnabled:  true,
		Enabled:       []currency.Pair{currency.NewBTCUSDT()},
		Available:     []currency.Pair{currency.NewBTCUSDT()},
		RequestFormat: &currency.PairFormat{Uppercase: true},
		ConfigFormat:  &currency.PairFormat{Uppercase: true},
	})
	require.NoError(t, err)

	fake.IBotExchange = exch
	err = em.Add(fake)
	require.NoError(t, err)

	return &RPCServer{Engine: &Engine{ExchangeManager: em}}
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()

	t.Run("reports wrapper statuses", func(t *testing.T) {
		t.Parallel()

		fake := &batchCancelRPCFake{
			resp: &order.CancelBatchResponse{
				Status: map[string]string{
					"1": order.Cancelled.String(),
					"2": "failed to cancel",
				},
			},
		}
		server := setupBatchCancelServer(t, fake)

		res, err := server.CancelBatchOrders(t.Context(), &gctrpc.CancelBatchOrdersRequest{
			Exchange:  fakeExchangeName,
			AssetType: "spot",
			Pair:      &gctrpc.CurrencyPair{Base: "btc", Quote: "usdt", Delimiter: "-"},
			Side:      "buy",
			OrdersId:  "1,2,3",
		})
		require.NoError(t, err)
		require.Len(t, res.Orders, 1)

		status := res.Orders[0].OrderStatus
		assert.Equal(t, order.Cancelled.String(), status["1"])
		assert.Equal(t, "failed to cancel", status["2"])
		assert.Equal(t, order.UnknownStatus.String(), status["3"], "an omitted status is reported as unknown")
	})

	t.Run("defaults when wrapper reports no status", func(t *testing.T) {
		t.Parallel()

		fake := &batchCancelRPCFake{}
		server := setupBatchCancelServer(t, fake)

		res, err := server.CancelBatchOrders(t.Context(), &gctrpc.CancelBatchOrdersRequest{
			Exchange:  fakeExchangeName,
			AssetType: "spot",
			Pair:      &gctrpc.CurrencyPair{Base: "btc", Quote: "usdt", Delimiter: "-"},
			Side:      "buy",
			OrdersId:  "10,20",
		})
		require.NoError(t, err)
		require.Len(t, res.Orders, 1)

		status := res.Orders[0].OrderStatus
		assert.Equal(t, order.Cancelled.String(), status["10"])
		assert.Equal(t, order.Cancelled.String(), status["20"])
	})

	t.Run("reports requested statuses", func(t *testing.T) {
		t.Parallel()

		cancelled, unknown := order.Cancelled.String(), order.UnknownStatus.String()
		for _, tc := range []struct {
			name     string
			statuses map[string]string
			expected map[string]string
		}{
			{name: "no status map", expected: map[string]string{"10": unknown, "20": unknown}},
			{name: "empty status map", statuses: map[string]string{}, expected: map[string]string{"10": unknown, "20": unknown}},
			{name: "unrequested order only", statuses: map[string]string{"30": cancelled}, expected: map[string]string{"10": unknown, "20": unknown}},
			{name: "one requested order", statuses: map[string]string{"10": cancelled}, expected: map[string]string{"10": cancelled, "20": unknown}},
			{name: "requested and unrequested orders", statuses: map[string]string{"10": cancelled, "30": cancelled}, expected: map[string]string{"10": cancelled, "20": unknown}},
			{name: "every requested order", statuses: map[string]string{"10": cancelled, "20": "failed to cancel"}, expected: map[string]string{"10": cancelled, "20": "failed to cancel"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				fake := &batchCancelRPCFake{
					resp: &order.CancelBatchResponse{Status: tc.statuses},
				}
				server := setupBatchCancelServer(t, fake)

				res, err := server.CancelBatchOrders(t.Context(), &gctrpc.CancelBatchOrdersRequest{
					Exchange:  fakeExchangeName,
					AssetType: "spot",
					Pair:      &gctrpc.CurrencyPair{Base: "btc", Quote: "usdt", Delimiter: "-"},
					Side:      "buy",
					OrdersId:  "10,20",
				})
				require.NoError(t, err)
				require.Len(t, res.Orders, 1)
				assert.Equal(t, tc.expected, res.Orders[0].OrderStatus, "order statuses should cover exactly the requested orders")
			})
		}
	})

	t.Run("trims", func(t *testing.T) {
		t.Parallel()

		unknown, cancelled := order.UnknownStatus.String(), order.Cancelled.String()
		for _, tc := range []struct {
			name     string
			ordersID string
			statuses map[string]string
			sent     []string
			reply    map[string]string
		}{
			{name: "whitespace padded IDs", ordersID: " 1 , 2 \t", sent: []string{"1", "2"}, reply: map[string]string{"1": unknown, "2": unknown}},
			{name: "different valid statuses", ordersID: "2, \t1", statuses: map[string]string{"1": "failed to cancel", "2": cancelled}, sent: []string{"2", "1"}, reply: map[string]string{"1": "failed to cancel", "2": cancelled}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				fake := &batchCancelRPCFake{
					resp: &order.CancelBatchResponse{Status: tc.statuses},
				}
				server := setupBatchCancelServer(t, fake)

				res, err := server.CancelBatchOrders(t.Context(), &gctrpc.CancelBatchOrdersRequest{
					Exchange:  fakeExchangeName,
					AssetType: "spot",
					Pair:      &gctrpc.CurrencyPair{Base: "btc", Quote: "usdt", Delimiter: "-"},
					Side:      "buy",
					OrdersId:  tc.ordersID,
				})
				require.NoError(t, err)
				require.Len(t, res.Orders, 1)
				assert.Equal(t, tc.reply, res.Orders[0].OrderStatus, "the reply should be keyed by the trimmed order IDs")

				pair := currency.NewPairWithDelimiter("btc", "usdt", "-")
				sent := make([]order.Cancel, len(tc.sent))
				for i, id := range tc.sent {
					sent[i] = order.Cancel{OrderID: id, Side: order.Buy, Pair: pair, AssetType: asset.Spot}
				}
				assert.Equal(t, sent, fake.cancelsReceived, "each order ID should reach the exchange once, trimmed and in the order given")
			})
		}
	})

	t.Run("rejects empty and duplicate orders", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name     string
			ordersID string
			wantErr  error
		}{
			{name: "empty string", ordersID: "", wantErr: order.ErrCancelOrderIsNil},
			{name: "all empty fragments", ordersID: " , , ", wantErr: ErrOrderIDCannotBeEmpty},
			{name: "inner empty fragment", ordersID: "1,,2", wantErr: ErrOrderIDCannotBeEmpty},
			{name: "trailing empty fragment", ordersID: "1,2,", wantErr: ErrOrderIDCannotBeEmpty},
			{name: "adjacent duplicate", ordersID: "1, 1", wantErr: errDuplicateOrderID},
			{name: "non-adjacent duplicate", ordersID: "1, 2, 1", wantErr: errDuplicateOrderID},
			{name: "padded duplicate", ordersID: "2, 1, \t2", wantErr: errDuplicateOrderID},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				fake := &batchCancelRPCFake{}
				server := setupBatchCancelServer(t, fake)

				_, err := server.CancelBatchOrders(t.Context(), &gctrpc.CancelBatchOrdersRequest{
					Exchange:  fakeExchangeName,
					AssetType: "spot",
					Pair:      &gctrpc.CurrencyPair{Base: "btc", Quote: "usdt", Delimiter: "-"},
					Side:      "buy",
					OrdersId:  tc.ordersID,
				})
				assert.ErrorIs(t, err, tc.wantErr)
				assert.Empty(t, fake.cancelsReceived, "a refused batch should send nothing to the exchange")
			})
		}
	})

	t.Run("propagates wrapper error", func(t *testing.T) {
		t.Parallel()

		fake := &batchCancelRPCFake{
			err: errors.New("exchange unavailable"),
		}
		server := setupBatchCancelServer(t, fake)

		_, err := server.CancelBatchOrders(t.Context(), &gctrpc.CancelBatchOrdersRequest{
			Exchange:  fakeExchangeName,
			AssetType: "spot",
			Pair:      &gctrpc.CurrencyPair{Base: "btc", Quote: "usdt", Delimiter: "-"},
			Side:      "buy",
			OrdersId:  "1,2",
		})
		assert.ErrorContains(t, err, "exchange unavailable")
	})
}
