package engine

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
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
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/database/repository"
	"github.com/thrasher-corp/gocryptotrader/database/repository/candle"
	dbexchange "github.com/thrasher-corp/gocryptotrader/database/repository/exchange"
	sqltrade "github.com/thrasher-corp/gocryptotrader/database/repository/trade"
	"github.com/thrasher-corp/gocryptotrader/dispatch"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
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
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	gctrequest "github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	"github.com/thrasher-corp/gocryptotrader/gctrpc/grpcserver"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/network"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/portfolio/banking"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
	"github.com/thrasher-corp/gocryptotrader/utils"
	"github.com/thrasher-corp/goose"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	grpcstatus "google.golang.org/grpc/status"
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

type zeroKeyOpenInterestExchange struct {
	fExchange
}

func (zeroKeyOpenInterestExchange) GetOpenInterest(context.Context, ...key.PairAsset) ([]futures.OpenInterest, error) {
	return []futures.OpenInterest{{OpenInterest: 1337}}, nil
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
	if p.IsEmpty() {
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

// candleRequestRecorder records the instrument of each candle request it serves
type candleRequestRecorder struct {
	fExchange
	requested *[]string
}

func (c candleRequestRecorder) GetHistoricCandlesExtended(ctx context.Context, p currency.Pair, a asset.Item, interval kline.Interval, timeStart, timeEnd time.Time) (*kline.Item, error) {
	*c.requested = append(*c.requested, p.Upper().String()+" "+a.String())
	return c.fExchange.GetHistoricCandlesExtended(ctx, p, a, interval, timeStart, timeEnd)
}

func (c candleRequestRecorder) GetHistoricCandles(ctx context.Context, p currency.Pair, a asset.Item, interval kline.Interval, timeStart, timeEnd time.Time) (*kline.Item, error) {
	*c.requested = append(*c.requested, p.Upper().String()+" "+a.String())
	return c.fExchange.GetHistoricCandles(ctx, p, a, interval, timeStart, timeEnd)
}

// newCandleRequestRecorder adds a candleRequestRecorder with BTC-USD enabled for spot to em
func newCandleRequestRecorder(t *testing.T, em *ExchangeManager) (name string, requested *[]string) {
	t.Helper()
	exch := buildFakeExchange(t, NewExchangeManager(), map[asset.Item]currency.Pairs{asset.Spot: {currency.NewBTCUSD()}})
	requested = new([]string)
	require.NoError(t, em.Add(candleRequestRecorder{IBotExchange: exch, requested: requested}), "Add must not error")
	return exch.GetName(), requested
}

// recentTradesRecorder records the currencies and asset of each recent trades request and the trades it returns: reply
// when set, otherwise those of the exchange it wraps
type recentTradesRecorder struct {
	exchange.IBotExchange
	reply     []trade.Data
	requested *[]key.PairAsset
	returned  *[]trade.Data
}

func (r recentTradesRecorder) GetRecentTrades(ctx context.Context, p currency.Pair, a asset.Item) ([]trade.Data, error) {
	*r.requested = append(*r.requested, key.PairAsset{Base: p.Base.Item, Quote: p.Quote.Item, Asset: a})
	if r.reply != nil {
		*r.returned = append(*r.returned, r.reply...)
		return slices.Clone(r.reply), nil
	}
	trades, err := r.IBotExchange.GetRecentTrades(ctx, p, a)
	*r.returned = append(*r.returned, trades...)
	return trades, err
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
	// UUIDByName would otherwise return exchange IDs cached from an earlier test's database, and later tests those cached
	// from this one's
	dbexchange.ResetExchangeCache()
	t.Cleanup(dbexchange.ResetExchangeCache)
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

// btcUSDSpotTrade returns a BTC-USD spot trade on testExchange to save to the database
func btcUSDSpotTrade(ts time.Time, price, amount float64, side order.Side) sqltrade.Data {
	return sqltrade.Data{
		Timestamp: ts,
		Exchange:  testExchange,
		Base:      currency.BTC.String(),
		Quote:     currency.USD.String(),
		AssetType: asset.Spot.String(),
		Price:     price,
		Amount:    amount,
		Side:      side.String(),
	}
}

func TestRPCTestSetup(t *testing.T) {
	// Subtests run serially, as each setup replaces the package's database and the second must follow the first
	var previous uuid.UUID
	for _, name := range []string{"first setup", "second setup"} {
		t.Run(name, func(t *testing.T) {
			engerino := RPCTestSetup(t)
			defer CleanRPCTest(t, engerino)
			stored, err := dbexchange.One(strings.ToLower(testExchange))
			require.NoError(t, err, "One must not error")
			assert.NotEqual(t, previous, stored.UUID, "each setup's database should give the exchange a new ID")
			previous = stored.UUID
			cached, err := dbexchange.UUIDByName(testExchange)
			require.NoError(t, err, "UUIDByName must not error")
			assert.Equal(t, stored.UUID, cached, "UUIDByName should return the exchange ID from this setup's database")
		})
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
	inRange := []sqltrade.Data{
		btcUSDSpotTrade(time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC), 5150, 0.5, order.Buy),
		btcUSDSpotTrade(time.Date(2020, 0, 0, 0, 0, 1, 0, time.UTC), 1337, 1337, order.Buy),
		btcUSDSpotTrade(time.Date(2019, 12, 15, 12, 34, 56, 0, time.UTC), 7331.5, 0.25, order.Sell),
	}
	otherQuote := btcUSDSpotTrade(time.Date(2019, 12, 10, 0, 0, 0, 0, time.UTC), 6100, 1, order.Sell)
	otherQuote.Quote = currency.EUR.String()
	otherBase := btcUSDSpotTrade(time.Date(2019, 12, 10, 0, 0, 0, 0, time.UTC), 310, 2, order.Buy)
	otherBase.Base = currency.ETH.String()
	otherAsset := btcUSDSpotTrade(time.Date(2019, 12, 10, 0, 0, 0, 0, time.UTC), 6200, 3, order.Sell)
	otherAsset.AssetType = asset.PerpetualContract.String()
	otherExchange := btcUSDSpotTrade(time.Date(2019, 12, 10, 0, 0, 0, 0, time.UTC), 6300, 4, order.Buy)
	otherExchange.Exchange = "Binance"
	// Trades outside a row's range, or in it for another quote, base, asset or exchange, must not be returned. The
	// matching trades are saved newest first, so that a response in saving order differs from one in time order
	err = sqltrade.Insert(
		btcUSDSpotTrade(time.Date(2019, 11, 29, 23, 59, 59, 0, time.UTC), 4242, 3, order.Sell),
		inRange[2],
		otherQuote,
		otherBase,
		otherAsset,
		otherExchange,
		inRange[1],
		inRange[0],
		btcUSDSpotTrade(time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC), 2424, 4, order.Buy),
	)
	require.NoError(t, err, "Insert must not error")
	saved := make([]*gctrpc.SavedTrades, len(inRange))
	for i, d := range inRange {
		saved[i] = &gctrpc.SavedTrades{
			Price:     d.Price,
			Amount:    d.Amount,
			Side:      d.Side,
			Timestamp: d.Timestamp.Format(common.SimpleTimeFormatWithTimezone),
		}
	}

	// Subtests run serially, as the deferred CleanRPCTest closes the shared database and removes its file
	for _, tc := range []struct {
		name  string
		start time.Time
		end   time.Time
		want  []*gctrpc.SavedTrades
	}{
		{
			name:  "range holding one matching trade",
			start: inRange[1].Timestamp,
			end:   time.Date(2019, 12, 1, 0, 0, 0, 0, time.UTC),
			want:  saved[1:2],
		},
		{
			name:  "range starting on a matching trade and ending before the last",
			start: inRange[0].Timestamp,
			end:   time.Date(2019, 12, 1, 0, 0, 0, 0, time.UTC),
			want:  saved[:2],
		},
		{
			name:  "range ending on the last matching trade",
			start: inRange[0].Timestamp,
			end:   inRange[2].Timestamp,
			want:  saved,
		},
		{
			name:  "range holding every matching trade",
			start: inRange[0].Timestamp,
			end:   time.Date(2020, 1, 1, 1, 1, 1, 1, time.UTC),
			want:  saved,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := s.GetSavedTrades(t.Context(), &gctrpc.GetSavedTradesRequest{
				Exchange: testExchange,
				Pair: &gctrpc.CurrencyPair{
					Delimiter: currency.DashDelimiter,
					Base:      currency.BTC.String(),
					Quote:     currency.USD.String(),
				},
				AssetType: asset.Spot.String(),
				Start:     tc.start.Format(common.SimpleTimeFormatWithTimezone),
				End:       tc.end.Format(common.SimpleTimeFormatWithTimezone),
			})
			require.NoError(t, err, "GetSavedTrades must not error")
			want := &gctrpc.SavedTradesResponse{
				ExchangeName: testExchange,
				Asset:        asset.Spot.String(),
				Pair:         &gctrpc.CurrencyPair{Delimiter: currency.DashDelimiter, Base: currency.BTC.String(), Quote: currency.USD.String()},
				Trades:       tc.want,
			}
			assert.Truef(t, proto.Equal(want, resp), "GetSavedTrades should return the trades saved in the requested range: %v, not %v", want, resp)
		})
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

	candleTime := time.Date(2020, 0, 0, 0, 0, 0, 0, time.UTC)
	syncDay := candleTime.AddDate(0, 0, 1)
	rewriteDay := candleTime.AddDate(0, 0, 2)
	overwriteDay := candleTime.AddDate(0, 0, 3)
	twoHourDay := candleTime.AddDate(0, 0, 4)
	keepDay := candleTime.AddDate(0, 0, 5)
	closeDay := candleTime.AddDate(0, 0, 6)
	middleHourDay := candleTime.AddDate(0, 0, 7)
	quarterHourDay := candleTime.AddDate(0, 0, 8)
	offGridDay := candleTime.AddDate(0, 0, 9)
	zoneDay := candleTime.AddDate(0, 0, 10)
	gmtPlusTwoDay := time.Date(zoneDay.Year(), zoneDay.Month(), zoneDay.Day(), 0, 0, 0, 0, time.FixedZone("GMT+2", 2*60*60))
	oneTradeCandle := func(hour time.Time) *gctrpc.Candle {
		return &gctrpc.Candle{Time: hour.Format(common.SimpleTimeFormatWithTimezone), Open: 1337, High: 1337, Low: 1337, Close: 1337, Volume: 1337}
	}
	candlesEqual := func(a, b *gctrpc.Candle) bool { return proto.Equal(a, b) }
	convert := func(t *testing.T, start, end time.Time, interval kline.Interval, sync, force bool) (*gctrpc.GetHistoricCandlesResponse, error) {
		t.Helper()
		return s.ConvertTradesToCandles(t.Context(), &gctrpc.ConvertTradesToCandlesRequest{
			Exchange: testExchange,
			Pair: &gctrpc.CurrencyPair{
				Delimiter: currency.DashDelimiter,
				Base:      currency.BTC.String(),
				Quote:     currency.USD.String(),
			},
			AssetType:    asset.Spot.String(),
			Start:        start.Format(common.SimpleTimeFormatWithTimezone),
			End:          end.Format(common.SimpleTimeFormatWithTimezone),
			TimeInterval: int64(interval.Duration()),
			Sync:         sync,
			Force:        force,
		})
	}

	// Subtests run serially, as the deferred CleanRPCTest closes the shared database and removes its file. Each row
	// converts trades on a day of its own, so no row reads or overwrites another row's trades or candles
	for _, tc := range []struct {
		name          string
		start         time.Time
		end           time.Time
		interval      kline.Interval
		storedCandles []kline.Candle
		// syncedTrades are saved and converted with Sync before the row's trades are saved, so that the row's
		// conversion runs over their saved candle
		syncedTrades []sqltrade.Data
		// convertedWithoutSync rows also convert their synced trades without Sync first, as a caller checking the
		// candles before saving them would
		convertedWithoutSync bool
		trades               []sqltrade.Data
		sync                 bool
		force                bool
		want                 []*gctrpc.Candle
		// saved, when set, is what the database must hold for the range afterwards, rather than want
		saved []*gctrpc.Candle
	}{
		{
			name:   "conversion of one trade without Sync",
			start:  candleTime,
			end:    candleTime.Add(time.Hour),
			trades: []sqltrade.Data{btcUSDSpotTrade(candleTime.Add(30*time.Minute), 1337, 1337, order.Buy)},
			want:   []*gctrpc.Candle{oneTradeCandle(candleTime)},
		},
		{
			name:   "conversion of one trade with Sync",
			start:  syncDay,
			end:    syncDay.Add(time.Hour),
			trades: []sqltrade.Data{btcUSDSpotTrade(syncDay.Add(30*time.Minute), 1337, 1337, order.Buy)},
			sync:   true,
			want:   []*gctrpc.Candle{oneTradeCandle(syncDay)},
		},
		{
			name:                 "conversion of one trade with Sync and Force after conversions without and with Sync",
			start:                rewriteDay,
			end:                  rewriteDay.Add(time.Hour),
			syncedTrades:         []sqltrade.Data{btcUSDSpotTrade(rewriteDay.Add(30*time.Minute), 1337, 1337, order.Buy)},
			convertedWithoutSync: true,
			sync:                 true,
			force:                true,
			want:                 []*gctrpc.Candle{oneTradeCandle(rewriteDay)},
		},
		{
			name:         "conversion of five trades with Sync and Force over the candle saved from one of them",
			start:        overwriteDay,
			end:          overwriteDay.Add(time.Hour),
			syncedTrades: []sqltrade.Data{btcUSDSpotTrade(overwriteDay.Add(30*time.Minute), 1337, 1337, order.Buy)},
			trades: []sqltrade.Data{
				btcUSDSpotTrade(overwriteDay.Add(5*time.Minute), 1350, 0.5, order.Buy),
				btcUSDSpotTrade(overwriteDay.Add(40*time.Minute), 1500, 0.75, order.Sell),
				btcUSDSpotTrade(overwriteDay.Add(45*time.Minute), 1200, 2, order.Sell),
				btcUSDSpotTrade(overwriteDay.Add(55*time.Minute), 1550, 0.25, order.Buy),
			},
			sync:  true,
			force: true,
			want: []*gctrpc.Candle{{
				Time:   overwriteDay.Format(common.SimpleTimeFormatWithTimezone),
				Open:   1350,
				High:   1550,
				Low:    1200,
				Close:  1550,
				Volume: 1340.5,
			}},
		},
		{
			name:  "conversion of trades in two hours with Sync",
			start: twoHourDay,
			end:   twoHourDay.Add(2 * time.Hour),
			trades: []sqltrade.Data{
				btcUSDSpotTrade(twoHourDay.Add(10*time.Minute), 1600, 0.375, order.Buy),
				btcUSDSpotTrade(twoHourDay.Add(80*time.Minute), 1650, 1.5, order.Sell),
			},
			sync: true,
			want: []*gctrpc.Candle{
				{Time: twoHourDay.Format(common.SimpleTimeFormatWithTimezone), Open: 1600, High: 1600, Low: 1600, Close: 1600, Volume: 0.375},
				{Time: twoHourDay.Add(time.Hour).Format(common.SimpleTimeFormatWithTimezone), Open: 1650, High: 1650, Low: 1650, Close: 1650, Volume: 1.5},
			},
		},
		{
			name:          "conversion of trades with Sync around a saved candle in an hour without trades",
			start:         keepDay,
			end:           keepDay.Add(3 * time.Hour),
			storedCandles: []kline.Candle{{Time: keepDay.Add(time.Hour), Open: 1700, High: 1750, Low: 1690, Close: 1720, Volume: 3}},
			trades: []sqltrade.Data{
				btcUSDSpotTrade(keepDay.Add(10*time.Minute), 1500, 1, order.Buy),
				btcUSDSpotTrade(keepDay.Add(130*time.Minute), 1600, 2, order.Sell),
			},
			sync: true,
			want: []*gctrpc.Candle{
				{Time: keepDay.Format(common.SimpleTimeFormatWithTimezone), Open: 1500, High: 1500, Low: 1500, Close: 1500, Volume: 1},
				{Time: keepDay.Add(2 * time.Hour).Format(common.SimpleTimeFormatWithTimezone), Open: 1600, High: 1600, Low: 1600, Close: 1600, Volume: 2},
			},
			saved: []*gctrpc.Candle{
				{Time: keepDay.Format(common.SimpleTimeFormatWithTimezone), Open: 1500, High: 1500, Low: 1500, Close: 1500, Volume: 1},
				{Time: keepDay.Add(time.Hour).Format(common.SimpleTimeFormatWithTimezone), Open: 1700, High: 1750, Low: 1690, Close: 1720, Volume: 3},
				{Time: keepDay.Add(2 * time.Hour).Format(common.SimpleTimeFormatWithTimezone), Open: 1600, High: 1600, Low: 1600, Close: 1600, Volume: 2},
			},
		},
		{
			name:  "conversion of four trades with Sync closing between their high and low",
			start: closeDay,
			end:   closeDay.Add(time.Hour),
			trades: []sqltrade.Data{
				btcUSDSpotTrade(closeDay.Add(5*time.Minute), 1800, 1, order.Buy),
				btcUSDSpotTrade(closeDay.Add(20*time.Minute), 1900, 0.5, order.Sell),
				btcUSDSpotTrade(closeDay.Add(35*time.Minute), 1750, 0.25, order.Buy),
				btcUSDSpotTrade(closeDay.Add(50*time.Minute), 1850, 0.125, order.Sell),
			},
			sync: true,
			want: []*gctrpc.Candle{{Time: closeDay.Format(common.SimpleTimeFormatWithTimezone), Open: 1800, High: 1900, Low: 1750, Close: 1850, Volume: 1.875}},
		},
		{
			name:   "conversion of one trade with Sync in the middle hour of three",
			start:  middleHourDay,
			end:    middleHourDay.Add(3 * time.Hour),
			trades: []sqltrade.Data{btcUSDSpotTrade(middleHourDay.Add(90*time.Minute), 2000, 0.5, order.Sell)},
			sync:   true,
			want:   []*gctrpc.Candle{{Time: middleHourDay.Add(time.Hour).Format(common.SimpleTimeFormatWithTimezone), Open: 2000, High: 2000, Low: 2000, Close: 2000, Volume: 0.5}},
		},
		{
			name:     "conversion of two trades with Sync at a fifteen-minute interval",
			start:    quarterHourDay,
			end:      quarterHourDay.Add(time.Hour),
			interval: kline.FifteenMin,
			trades: []sqltrade.Data{
				btcUSDSpotTrade(quarterHourDay.Add(20*time.Minute), 2100, 0.25, order.Buy),
				btcUSDSpotTrade(quarterHourDay.Add(50*time.Minute), 2200, 0.75, order.Sell),
			},
			sync: true,
			want: []*gctrpc.Candle{
				{Time: quarterHourDay.Add(15 * time.Minute).Format(common.SimpleTimeFormatWithTimezone), Open: 2100, High: 2100, Low: 2100, Close: 2100, Volume: 0.25},
				{Time: quarterHourDay.Add(45 * time.Minute).Format(common.SimpleTimeFormatWithTimezone), Open: 2200, High: 2200, Low: 2200, Close: 2200, Volume: 0.75},
			},
		},
		{
			name:     "conversion of the two trades inside a range off the fifteen-minute grid without Sync",
			start:    offGridDay.Add(7*time.Minute + 5*time.Second),
			end:      offGridDay.Add(time.Hour + 8*time.Minute + 55*time.Second),
			interval: kline.FifteenMin,
			trades: []sqltrade.Data{
				btcUSDSpotTrade(offGridDay.Add(6*time.Minute), 3000, 8, order.Buy),
				btcUSDSpotTrade(offGridDay.Add(20*time.Minute), 2100, 0.25, order.Buy),
				btcUSDSpotTrade(offGridDay.Add(50*time.Minute), 2200, 0.75, order.Sell),
				btcUSDSpotTrade(offGridDay.Add(time.Hour+9*time.Minute), 1000, 4, order.Sell),
			},
			want: []*gctrpc.Candle{
				{Time: offGridDay.Add(15 * time.Minute).Format(common.SimpleTimeFormatWithTimezone), Open: 2100, High: 2100, Low: 2100, Close: 2100, Volume: 0.25},
				{Time: offGridDay.Add(45 * time.Minute).Format(common.SimpleTimeFormatWithTimezone), Open: 2200, High: 2200, Low: 2200, Close: 2200, Volume: 0.75},
			},
		},
		{
			name:     "conversion of two trades with Sync at a one-day interval over a day given in GMT+2",
			start:    gmtPlusTwoDay,
			end:      gmtPlusTwoDay.AddDate(0, 0, 1),
			interval: kline.OneDay,
			trades: []sqltrade.Data{
				btcUSDSpotTrade(zoneDay.Add(5*time.Hour+20*time.Minute), 2100, 0.25, order.Buy),
				btcUSDSpotTrade(zoneDay.Add(17*time.Hour+47*time.Minute), 2200, 0.75, order.Sell),
			},
			sync: true,
			want: []*gctrpc.Candle{{Time: zoneDay.Format(common.SimpleTimeFormatWithTimezone), Open: 2100, High: 2200, Low: 2100, Close: 2200, Volume: 1}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			interval := cmp.Or(tc.interval, kline.OneHour)
			if len(tc.storedCandles) > 0 {
				_, err := kline.StoreInDatabase(&kline.Item{Exchange: testExchange, Pair: currency.NewBTCUSD(), Asset: asset.Spot, Interval: interval, Candles: tc.storedCandles}, false)
				require.NoError(t, err, "StoreInDatabase must not error")
			}
			if len(tc.syncedTrades) > 0 {
				require.NoError(t, sqltrade.Insert(tc.syncedTrades...), "Insert must not error")
				if tc.convertedWithoutSync {
					_, err := convert(t, tc.start, tc.end, interval, false, false)
					require.NoError(t, err, "ConvertTradesToCandles must not error without Sync")
				}
				_, err := convert(t, tc.start, tc.end, interval, true, false)
				require.NoError(t, err, "ConvertTradesToCandles must not error with Sync")
			}
			if len(tc.trades) > 0 {
				require.NoError(t, sqltrade.Insert(tc.trades...), "Insert must not error")
			}
			got, err := convert(t, tc.start, tc.end, interval, tc.sync, tc.force)
			require.NoError(t, err, "ConvertTradesToCandles must not error")
			want := &gctrpc.GetHistoricCandlesResponse{
				Exchange: testExchange,
				Pair:     &gctrpc.CurrencyPair{Delimiter: currency.DashDelimiter, Base: currency.BTC.String(), Quote: currency.USD.String()},
				Start:    tc.start.Format(common.SimpleTimeFormatWithTimezone),
				End:      tc.end.Format(common.SimpleTimeFormatWithTimezone),
				Interval: interval.String(),
				Candle:   tc.want,
			}
			assert.Truef(t, proto.Equal(want, got), "ConvertTradesToCandles should return %v, not %v", want, got)

			saved, err := s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
				Exchange: testExchange,
				Pair: &gctrpc.CurrencyPair{
					Delimiter: currency.DashDelimiter,
					Base:      currency.BTC.String(),
					Quote:     currency.USD.String(),
				},
				AssetType:    asset.Spot.String(),
				Start:        tc.start.Format(common.SimpleTimeFormatWithTimezone),
				End:          tc.end.Format(common.SimpleTimeFormatWithTimezone),
				TimeInterval: int64(interval.Duration()),
				UseDb:        true,
			})
			if !tc.sync {
				assert.ErrorIs(t, err, candle.ErrNoCandleDataFound, "GetHistoricCandles should find no candle saved without Sync")
				return
			}
			require.NoError(t, err, "GetHistoricCandles must not error")
			wantSaved := tc.want
			if tc.saved != nil {
				wantSaved = tc.saved
			}
			assert.Truef(t, slices.EqualFunc(wantSaved, saved.GetCandle(), candlesEqual), "GetHistoricCandles should read back the saved candles %v, not %v", wantSaved, saved.GetCandle())
		})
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
	require.Len(t, results.Candle, 1, "GetHistoricCandles must return one candle for the synced hour")
	synced := results.Candle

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
	storedTrade := func(tid string, ts time.Time, price, amount float64, side order.Side) trade.Data {
		return trade.Data{TID: tid, Exchange: testExchange, CurrencyPair: cp, AssetType: asset.Spot, Price: price, Amount: amount, Side: side, Timestamp: ts}
	}
	// The hours between the synced candle, tradeHour and lastTradeHour hold no trades, so the fill must leave them empty
	tradeHour := time.Date(2020, 0, 0, 2, 0, 0, 0, time.UTC)
	lastTradeHour := tradeHour.Add(3 * time.Hour)
	// Another day holds a stored candle with prices of its own, which the fill must keep, and a single trade at the
	// start of an hour
	otherDay := time.Date(2020, 0, 2, 0, 0, 0, 0, time.UTC)
	otherDayTradeHour := otherDay.Add(2 * time.Hour)
	otherDayCandle := kline.Candle{Time: otherDay, Open: 8123, High: 8300, Low: 7900, Close: 8010, Volume: 2}
	// A third day holds a stored candle between two hours with trades, so that the fill has a range either side of it
	gapDay := time.Date(2020, 0, 3, 0, 0, 0, 0, time.UTC)
	gapDayCandle := kline.Candle{Time: gapDay.Add(2 * time.Hour), Open: 8200, High: 8260, Low: 8150, Close: 8240, Volume: 1.5}
	_, err = kline.StoreInDatabase(&kline.Item{Exchange: testExchange, Pair: cp, Asset: asset.Spot, Interval: kline.OneHour, Candles: []kline.Candle{otherDayCandle, gapDayCandle}}, false)
	require.NoError(t, err, "StoreInDatabase must not error")
	err = trade.SaveTradesToDatabase(
		// a trade in the synced hour, which the fill must leave to the stored candle
		storedTrade("test122", defaultStart.Add(30*time.Minute), 6900, 4, order.Sell),
		storedTrade("test123", tradeHour.Add(17*time.Minute), 7331, 1337, order.Buy),
		storedTrade("test124", tradeHour.Add(24*time.Minute), 7400, 0.25, order.Buy),
		storedTrade("test125", tradeHour.Add(39*time.Minute), 7000, 0.5, order.Sell),
		storedTrade("test126", tradeHour.Add(51*time.Minute), 7100, 2, order.Sell),
		storedTrade("test127", lastTradeHour, 7500, 0.1, order.Buy),
		storedTrade("test128", otherDayTradeHour, 7331, 1337, order.Buy),
		storedTrade("test129", gapDay.Add(77*time.Minute), 7800, 0.5, order.Buy),
		storedTrade("test130", gapDay.Add(197*time.Minute), 7900, 0.75, order.Sell),
	)
	require.NoError(t, err, "SaveTradesToDatabase must not error")
	// db runs with trades stored, which only FillMissingWithTrades turns into candles after the stored ones
	request := &gctrpc.GetHistoricCandlesRequest{
		Exchange: testExchange,
		Pair: &gctrpc.CurrencyPair{
			Base:  cp.Base.String(),
			Quote: cp.Quote.String(),
		},
		AssetType:    asset.Spot.String(),
		TimeInterval: int64(kline.OneHour.Duration()),
		UseDb:        true,
	}
	fromTradeHour := &gctrpc.Candle{
		Time:   tradeHour.Format(common.SimpleTimeFormatWithTimezone),
		Open:   7331,
		High:   7400,
		Low:    7000,
		Close:  7100,
		Volume: 1339.75,
	}
	fromLastTradeHour := &gctrpc.Candle{
		Time:   lastTradeHour.Format(common.SimpleTimeFormatWithTimezone),
		Open:   7500,
		High:   7500,
		Low:    7500,
		Close:  7500,
		Volume: 0.1,
	}
	otherDayCandles := []*gctrpc.Candle{
		{
			Time:   otherDay.Format(common.SimpleTimeFormatWithTimezone),
			Open:   otherDayCandle.Open,
			High:   otherDayCandle.High,
			Low:    otherDayCandle.Low,
			Close:  otherDayCandle.Close,
			Volume: otherDayCandle.Volume,
		},
		{
			Time:   otherDayTradeHour.Format(common.SimpleTimeFormatWithTimezone),
			Open:   7331,
			High:   7331,
			Low:    7331,
			Close:  7331,
			Volume: 1337,
		},
	}
	gapDayCandles := []*gctrpc.Candle{
		{Time: gapDay.Add(time.Hour).Format(common.SimpleTimeFormatWithTimezone), Open: 7800, High: 7800, Low: 7800, Close: 7800, Volume: 0.5},
		{
			Time:   gapDayCandle.Time.Format(common.SimpleTimeFormatWithTimezone),
			Open:   gapDayCandle.Open,
			High:   gapDayCandle.High,
			Low:    gapDayCandle.Low,
			Close:  gapDayCandle.Close,
			Volume: gapDayCandle.Volume,
		},
		{Time: gapDay.Add(3 * time.Hour).Format(common.SimpleTimeFormatWithTimezone), Open: 7900, High: 7900, Low: 7900, Close: 7900, Volume: 0.75},
	}

	// Subtests run serially, as the deferred CleanRPCTest closes the shared database and removes its file
	for _, tc := range []struct {
		name                  string
		start                 time.Time
		end                   time.Time
		quote                 string
		fillMissingWithTrades bool
		// inAnyOrder rows sort the response's candles by time before comparing them, as the fill appends its candles
		// after the stored ones
		inAnyOrder bool
		want       []*gctrpc.Candle
	}{
		{
			name:  "database read without FillMissingWithTrades",
			start: defaultStart,
			end:   tradeHour.Add(time.Hour),
			want:  synced,
		},
		// the response shares the request's pair, so rewriting its quote in upper case would change the request too
		{
			name:  "database read with the quote in mixed case",
			start: defaultStart,
			end:   tradeHour.Add(time.Hour),
			quote: "uSd",
			want:  synced,
		},
		{
			name:                  "database read with FillMissingWithTrades",
			start:                 defaultStart,
			end:                   tradeHour.Add(time.Hour),
			fillMissingWithTrades: true,
			want:                  append(slices.Clone(synced), fromTradeHour),
		},
		{
			name:                  "database read with FillMissingWithTrades over two hours with trades",
			start:                 defaultStart,
			end:                   lastTradeHour.Add(time.Hour),
			fillMissingWithTrades: true,
			want:                  append(slices.Clone(synced), fromTradeHour, fromLastTradeHour),
		},
		// the hour before the synced candle forms a range of its own, which holds no trades
		{
			name:                  "database read with FillMissingWithTrades from the hour before the synced candle",
			start:                 defaultStart.Add(-time.Hour),
			end:                   lastTradeHour.Add(time.Hour),
			fillMissingWithTrades: true,
			want:                  append(slices.Clone(synced), fromTradeHour, fromLastTradeHour),
		},
		{
			name:                  "database read with FillMissingWithTrades and one stored trade",
			start:                 otherDay,
			end:                   otherDayTradeHour.Add(time.Hour),
			fillMissingWithTrades: true,
			want:                  otherDayCandles,
		},
		{
			name:                  "database read with FillMissingWithTrades around a stored candle",
			start:                 gapDay,
			end:                   gapDay.Add(4 * time.Hour),
			fillMissingWithTrades: true,
			inAnyOrder:            true,
			want:                  gapDayCandles,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			databaseRequest := proto.CloneOf(request)
			databaseRequest.Start = tc.start.Format(common.SimpleTimeFormatWithTimezone)
			databaseRequest.End = tc.end.Format(common.SimpleTimeFormatWithTimezone)
			if tc.quote != "" {
				databaseRequest.Pair.Quote = tc.quote
			}
			databaseRequest.FillMissingWithTrades = tc.fillMissingWithTrades
			sent := proto.CloneOf(databaseRequest)
			got, err := s.GetHistoricCandles(t.Context(), databaseRequest)
			assert.True(t, proto.Equal(sent, databaseRequest), "GetHistoricCandles should leave the request unchanged")
			require.NoError(t, err, "GetHistoricCandles must not error")
			if tc.inAnyOrder {
				slices.SortFunc(got.GetCandle(), func(a, b *gctrpc.Candle) int { return cmp.Compare(a.GetTime(), b.GetTime()) })
			}
			want := &gctrpc.GetHistoricCandlesResponse{
				Exchange: testExchange,
				Pair:     sent.Pair,
				Start:    sent.Start,
				End:      sent.End,
				Interval: kline.OneHour.Short(),
				Candle:   tc.want,
			}
			assert.Truef(t, proto.Equal(want, got), "GetHistoricCandles should return %v, not %v", want, got)
		})
	}

	t.Run("range too large", func(t *testing.T) {
		_, err := s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
			Exchange:     testExchange,
			Pair:         &gctrpc.CurrencyPair{Base: currency.BTC.String(), Quote: currency.USD.String()},
			AssetType:    asset.Spot.String(),
			Start:        time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
			End:          time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
			TimeInterval: int64(kline.OneMin),
		})
		assert.ErrorIs(t, err, errRangeTooLarge, "GetHistoricCandles should reject a range with too many candles")
	})

	limitStart := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Run("range at the request limit", func(t *testing.T) {
		_, err := s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
			Exchange:     testExchange,
			Pair:         &gctrpc.CurrencyPair{Base: currency.BTC.String(), Quote: currency.USD.String()},
			AssetType:    asset.Spot.String(),
			Start:        limitStart.Format(common.SimpleTimeFormatWithTimezone),
			End:          limitStart.Add(100_000 * time.Hour).Format(common.SimpleTimeFormatWithTimezone),
			TimeInterval: int64(kline.OneHour),
			UseDb:        true,
		})
		assert.NotErrorIs(t, err, errRangeTooLarge, "GetHistoricCandles should accept a range of 100,000 candles")
	})

	t.Run("range one candle over the request limit", func(t *testing.T) {
		_, err := s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
			Exchange:     testExchange,
			Pair:         &gctrpc.CurrencyPair{Base: currency.BTC.String(), Quote: currency.USD.String()},
			AssetType:    asset.Spot.String(),
			Start:        limitStart.Format(common.SimpleTimeFormatWithTimezone),
			End:          limitStart.Add(100_001 * 5 * time.Minute).Format(common.SimpleTimeFormatWithTimezone),
			TimeInterval: int64(kline.FiveMin),
			UseDb:        true,
		})
		assert.ErrorIs(t, err, errRangeTooLarge, "GetHistoricCandles should reject a range of 100,001 candles")
	})

	for _, tc := range []struct {
		name      string
		interval  kline.Interval
		useDB     bool
		exRequest bool
	}{
		{name: "unset interval from the exchange"},
		{name: "unset interval from the exchange over several requests", exRequest: true},
		{name: "unset interval from the database", useDB: true},
		{name: "negative interval from the exchange", interval: -kline.OneHour},
		{name: "negative interval from the exchange over several requests", interval: -kline.OneHour, exRequest: true},
		{name: "negative interval from the database", interval: -kline.OneHour, useDB: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name, requested := newCandleRequestRecorder(t, engerino.ExchangeManager)
			_, err := s.GetHistoricCandles(t.Context(), &gctrpc.GetHistoricCandlesRequest{
				Exchange:     name,
				Pair:         &gctrpc.CurrencyPair{Base: currency.BTC.String(), Quote: currency.USD.String()},
				AssetType:    asset.Spot.String(),
				Start:        defaultStart.Format(common.SimpleTimeFormatWithTimezone),
				End:          defaultEnd.Format(common.SimpleTimeFormatWithTimezone),
				TimeInterval: int64(tc.interval),
				UseDb:        tc.useDB,
				ExRequest:    tc.exRequest,
			})
			assert.ErrorIs(t, err, kline.ErrInvalidInterval, "GetHistoricCandles should reject an interval that is not positive")
			assert.Empty(t, *requested, "GetHistoricCandles should not request candles for an interval that is not positive")
		})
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

	t.Run("range too large", func(t *testing.T) {
		_, err := s.FindMissingSavedTradeIntervals(t.Context(), &gctrpc.FindMissingTradePeriodsRequest{
			ExchangeName: testExchange,
			AssetType:    asset.Spot.String(),
			Pair:         &gctrpc.CurrencyPair{Base: currency.BTC.String(), Quote: currency.USD.String()},
			Start:        time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
			End:          time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		})
		assert.ErrorIs(t, err, errRangeTooLarge, "FindMissingSavedTradeIntervals should reject a range with too many intervals")
	})

	// The handler counts the hours between the range's ends truncated to whole hours, so these ranges start past the half hour
	limitStart := time.Date(2000, 1, 1, 0, 31, 0, 0, time.UTC)
	t.Run("range at the request limit", func(t *testing.T) {
		_, err := s.FindMissingSavedTradeIntervals(t.Context(), &gctrpc.FindMissingTradePeriodsRequest{
			ExchangeName: testExchange,
			AssetType:    asset.Spot.String(),
			Pair:         &gctrpc.CurrencyPair{Base: currency.BTC.String(), Quote: currency.USD.String()},
			Start:        limitStart.Format(common.SimpleTimeFormatWithTimezone),
			End:          limitStart.Add(100_000*time.Hour + 28*time.Minute).Format(common.SimpleTimeFormatWithTimezone),
		})
		assert.NotErrorIs(t, err, errRangeTooLarge, "FindMissingSavedTradeIntervals should accept a range of 100,000 whole hours")
	})

	t.Run("range one interval over the request limit", func(t *testing.T) {
		_, err := s.FindMissingSavedTradeIntervals(t.Context(), &gctrpc.FindMissingTradePeriodsRequest{
			ExchangeName: testExchange,
			AssetType:    asset.Spot.String(),
			Pair:         &gctrpc.CurrencyPair{Base: currency.BTC.String(), Quote: currency.USD.String()},
			Start:        limitStart.Format(common.SimpleTimeFormatWithTimezone),
			End:          limitStart.Add(100_001*time.Hour - 30*time.Minute).Format(common.SimpleTimeFormatWithTimezone),
		})
		assert.ErrorIs(t, err, errRangeTooLarge, "FindMissingSavedTradeIntervals should reject a range of 100,001 whole hours")
	})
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

	t.Run("range too large", func(t *testing.T) {
		_, err := s.FindMissingSavedCandleIntervals(t.Context(), &gctrpc.FindMissingCandlePeriodsRequest{
			ExchangeName: testExchange,
			AssetType:    asset.Spot.String(),
			Pair:         &gctrpc.CurrencyPair{Base: currency.BTC.String(), Quote: currency.USD.String()},
			Interval:     int64(time.Minute),
			Start:        time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
			End:          time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).Format(common.SimpleTimeFormatWithTimezone),
		})
		assert.ErrorIs(t, err, errRangeTooLarge, "FindMissingSavedCandleIntervals should reject a range with too many candles")
	})

	limitStart := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Run("range at the request limit", func(t *testing.T) {
		_, err := s.FindMissingSavedCandleIntervals(t.Context(), &gctrpc.FindMissingCandlePeriodsRequest{
			ExchangeName: testExchange,
			AssetType:    asset.Spot.String(),
			Pair:         &gctrpc.CurrencyPair{Base: currency.BTC.String(), Quote: currency.USD.String()},
			Interval:     int64(time.Hour),
			Start:        limitStart.Format(common.SimpleTimeFormatWithTimezone),
			End:          limitStart.Add(100_000 * time.Hour).Format(common.SimpleTimeFormatWithTimezone),
		})
		assert.NotErrorIs(t, err, errRangeTooLarge, "FindMissingSavedCandleIntervals should accept a range of 100,000 candles")
	})

	t.Run("range one candle over the request limit", func(t *testing.T) {
		_, err := s.FindMissingSavedCandleIntervals(t.Context(), &gctrpc.FindMissingCandlePeriodsRequest{
			ExchangeName: testExchange,
			AssetType:    asset.Spot.String(),
			Pair:         &gctrpc.CurrencyPair{Base: currency.BTC.String(), Quote: currency.USD.String()},
			Interval:     int64(5 * time.Minute),
			Start:        limitStart.Format(common.SimpleTimeFormatWithTimezone),
			End:          limitStart.Add(100_001 * 5 * time.Minute).Format(common.SimpleTimeFormatWithTimezone),
		})
		assert.ErrorIs(t, err, errRangeTooLarge, "FindMissingSavedCandleIntervals should reject a range of 100,001 candles")
	})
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

	exch, err := s.GetExchangeByName(testExchange)
	require.NoError(t, err, "GetExchangeByName must not error")
	btcUSD := currency.NewBTCUSD()
	ethEUR := currency.NewPair(currency.ETH, currency.EUR)
	btcEUR := currency.NewPair(currency.BTC, currency.EUR)
	require.NoError(t, exch.GetBase().CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btcUSD, ethEUR, btcEUR}, false), "StorePairs must not error for available pairs")
	// Subtests run serially, as each enables its own pairs on the exchange RPCTestSetup shares between them
	for _, tc := range []struct {
		name    string
		enabled currency.Pairs
		pair    currency.Pair
		reply   []trade.Data
	}{
		{name: "BTCUSD as the only enabled pair", enabled: currency.Pairs{btcUSD}, pair: btcUSD},
		{name: "BTCUSD as the first of two enabled pairs", enabled: currency.Pairs{btcUSD, ethEUR}, pair: btcUSD},
		{name: "ETHEUR as the second of two enabled pairs", enabled: currency.Pairs{btcUSD, ethEUR}, pair: ethEUR},
		{name: "BTCEUR enabled after a pair with its base and another with its quote", enabled: currency.Pairs{btcUSD, ethEUR, btcEUR}, pair: btcEUR},
		// the earlier trade has the higher price, so that trades in price order differ from the exchange's
		{
			name:    "BTCUSD with two trades from the exchange",
			enabled: currency.Pairs{btcUSD},
			pair:    btcUSD,
			reply: []trade.Data{
				{TID: "7331", Exchange: testExchange, CurrencyPair: btcUSD, AssetType: asset.Spot, Side: order.Sell, Price: 7400, Amount: 0.25, Timestamp: time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)},
				{TID: "7332", Exchange: testExchange, CurrencyPair: btcUSD, AssetType: asset.Spot, Side: order.Buy, Price: 7331.5, Amount: 2, Timestamp: time.Date(2020, 1, 2, 3, 4, 6, 0, time.UTC)},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, exch.GetBase().CurrencyPairs.StorePairs(asset.Spot, tc.enabled, true), "StorePairs must not error for enabled pairs")
			var requested []key.PairAsset
			var returned []trade.Data
			em := NewExchangeManager()
			require.NoError(t, em.Add(recentTradesRecorder{IBotExchange: exch, reply: tc.reply, requested: &requested, returned: &returned}), "Add must not error")
			recorded := RPCServer{Engine: &Engine{ExchangeManager: em}}
			wantPair := &gctrpc.CurrencyPair{Delimiter: currency.DashDelimiter, Base: tc.pair.Base.String(), Quote: tc.pair.Quote.String()}
			resp, err := recorded.GetRecentTrades(t.Context(), &gctrpc.GetSavedTradesRequest{
				Exchange:  testExchange,
				Pair:      proto.CloneOf(wantPair),
				AssetType: asset.Spot.String(),
			})
			require.NoError(t, err, "GetRecentTrades must not error")
			require.Len(t, requested, 1, "GetRecentTrades must request trades from the exchange once")
			assert.Same(t, tc.pair.Base.Item, requested[0].Base, "GetRecentTrades should forward the requested base currency")
			assert.Same(t, tc.pair.Quote.Item, requested[0].Quote, "GetRecentTrades should forward the requested quote currency")
			assert.Equal(t, asset.Spot, requested[0].Asset, "GetRecentTrades should forward the requested asset")
			want := &gctrpc.SavedTradesResponse{ExchangeName: testExchange, Asset: asset.Spot.String(), Pair: wantPair}
			for i := range returned {
				want.Trades = append(want.Trades, &gctrpc.SavedTrades{
					Price:     returned[i].Price,
					Amount:    returned[i].Amount,
					Side:      returned[i].Side.String(),
					Timestamp: returned[i].Timestamp.UTC().Format(common.SimpleTimeFormatWithTimezone),
					TradeId:   returned[i].TID,
				})
			}
			assert.Truef(t, proto.Equal(want, resp), "GetRecentTrades should return the requested pair with the trades the exchange returned: %v, not %v", want, resp)
		})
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

	for _, tc := range []struct {
		name      string
		exchange  string
		assetType string
		exchErr   error
		wantCode  codes.Code
	}{
		{name: "balance the exchange cannot parse", assetType: asset.Spot.String(), exchErr: fmt.Errorf("%w for balance", currency.ErrCurrencyCodeEmpty), wantCode: codes.Unknown},
		{name: "exchange without balance updates", assetType: asset.Spot.String(), exchErr: common.ErrFunctionNotSupported, wantCode: codes.Unimplemented},
		{name: "request with an unknown asset type", assetType: "sideways", exchErr: errExpectedTestError, wantCode: codes.InvalidArgument},
		{name: "request with an asset the exchange does not support", assetType: asset.Margin.String(), exchErr: errExpectedTestError, wantCode: codes.InvalidArgument},
		{name: "unknown exchange", exchange: "unknown", assetType: asset.Spot.String(), exchErr: errExpectedTestError, wantCode: codes.NotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, exch := newUpstreamErrorServer(t, tc.exchErr)
			_, err := s.UpdateAccountBalances(t.Context(), &gctrpc.GetAccountBalancesRequest{Exchange: cmp.Or(tc.exchange, exch.GetName()), AssetType: tc.assetType})
			require.Error(t, err, "UpdateAccountBalances must error")
			assert.Equal(t, tc.wantCode, rpcStatusCode(err), "UpdateAccountBalances should report a request problem only for its own checks")
		})
	}

	t.Run("every request error from the exchange", func(t *testing.T) {
		t.Parallel()
		for _, target := range requestErrors(t) {
			t.Run(target.Error(), func(t *testing.T) {
				t.Parallel()
				s, exch := newUpstreamErrorServer(t, fmt.Errorf("venue reply: %w", target))
				_, err := s.UpdateAccountBalances(t.Context(), &gctrpc.GetAccountBalancesRequest{Exchange: exch.GetName(), AssetType: asset.Spot.String()})
				require.ErrorIsf(t, err, target, "UpdateAccountBalances must return the exchange's error %v", target)
				assert.Equalf(t, codes.Unknown, rpcStatusCode(err), "UpdateAccountBalances should answer Unknown for the exchange's error %v", target)
			})
		}
	})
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

	t.Run("fees", func(t *testing.T) {
		t.Parallel()
		s, exch := setupFeesExchange(t)
		fill := order.TradeHistory{TID: "1", Price: 1000, Amount: 0.2}
		fill.SetFees(newTestFees(t, order.FeeAmount{Currency: currency.USDT, Amount: 0.2}))
		reported := order.Detail{Exchange: exch.GetName(), OrderID: "1", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Status: order.PartiallyFilled, Trades: []order.TradeHistory{fill}}
		reported.SetFees(newTestFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.001}, order.FeeAmount{Currency: currency.USDT, Amount: 0.2}))
		exch.activeOrders = []order.Detail{
			reported,
			{Exchange: exch.GetName(), OrderID: "2", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Status: order.Active, Fee: 0.1, FeeAsset: currency.USDT},
		}
		start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
		resp, err := s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
			Exchange:  exch.GetName(),
			AssetType: asset.Spot.String(),
			Pair:      &gctrpc.CurrencyPair{Delimiter: "-", Base: "BTC", Quote: "USDT"},
			StartDate: start.Format(common.SimpleTimeFormatWithTimezone),
			EndDate:   start.AddDate(0, 0, 1).Format(common.SimpleTimeFormatWithTimezone),
		})
		require.NoError(t, err, "GetOrders must not error")
		require.Len(t, resp.Orders, 2, "GetOrders must return both orders")
		exp := &gctrpc.Fees{Amounts: []*gctrpc.FeeAmount{{Currency: "BTC", Amount: 0.001}, {Currency: "USDT", Amount: 0.2}}}
		assert.Equal(t, exp, resp.Orders[0].Fees, "GetOrders should return the order's fees")
		require.Len(t, resp.Orders[0].Trades, 1, "GetOrders must return the fill")
		assert.Equal(t, &gctrpc.Fees{Amounts: []*gctrpc.FeeAmount{{Currency: "USDT", Amount: 0.2}}}, resp.Orders[0].Trades[0].Fees, "GetOrders should return the fill's own fees")
		assert.Nil(t, resp.Orders[1].Fees, "GetOrders should leave fees that were not reported unset")
		assert.Equal(t, 0.1, resp.Orders[1].Fee, "GetOrders should return a single fee as before")
	})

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
	assert.Equal(t, codes.InvalidArgument, rpcStatusCode(err), "GetOrders should answer InvalidArgument for its own checks")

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
	assert.Equal(t, codes.InvalidArgument, rpcStatusCode(err), "GetOrders should answer InvalidArgument for its own checks")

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

	// Cancelled so that the exchange request fails without reaching the network
	cancelledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = s.GetOrders(cancelledCtx, &gctrpc.GetOrdersRequest{
		Exchange:  exchName,
		AssetType: asset.Spot.String(),
		Pair:      p,
	})
	require.Error(t, err, "GetOrders must return the exchange request's error")
	assert.NotErrorIs(t, err, common.ErrDateUnset, "GetOrders should accept a request without dates")

	for _, tc := range []struct {
		name       string
		start, end string
		err        error
	}{
		{name: "start date alone", start: "2024-03-01 00:00:00 UTC", err: common.ErrDateUnset},
		{name: "end date alone", end: "2024-03-01 00:00:00 UTC", err: common.ErrDateUnset},
		{name: "unix epoch end date", start: "2024-03-01 00:00:00 UTC", end: "1970-01-01 00:00:00 UTC", err: common.ErrDateUnset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := s.GetOrders(cancelledCtx, &gctrpc.GetOrdersRequest{
				Exchange:  exchName,
				AssetType: asset.Spot.String(),
				Pair:      p,
				StartDate: tc.start,
				EndDate:   tc.end,
			})
			assert.ErrorIs(t, err, tc.err, "GetOrders should refuse a date range the order filter cannot apply")
		})
	}

	_, err = s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange:  exchName,
		AssetType: asset.Spot.String(),
		Pair:      &gctrpc.CurrencyPair{Delimiter: "-", Base: currency.ETH.String(), Quote: currency.USDT.String()},
	})
	assert.ErrorIs(t, err, errCurrencyPairInvalid, "GetOrders should reject a pair the exchange does not list")

	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	var parseErr *time.ParseError
	_, err = s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{Exchange: exchName, AssetType: asset.Spot.String(), Pair: p, StartDate: "2026-10-01"})
	assert.ErrorAs(t, err, &parseErr, "GetOrders should reject a start date without a time and time zone")

	_, err = s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange:  exchName,
		AssetType: asset.Spot.String(),
		Pair:      p,
		StartDate: start.Format(common.SimpleTimeFormatWithTimezone),
		EndDate:   "2026-10-02",
	})
	assert.ErrorAs(t, err, &parseErr, "GetOrders should reject an end date without a time and time zone")

	t.Run("order and fill times", func(t *testing.T) {
		t.Parallel()
		fs, fx := setupFeesExchange(t)
		fx.activeOrders = []order.Detail{{
			Exchange:       fx.GetName(),
			OrderID:        "1",
			ClientOrderID:  "2",
			Pair:           currency.NewBTCUSDT(),
			AssetType:      asset.Spot,
			Side:           order.Buy,
			Type:           order.Limit,
			Status:         order.PartiallyFilled,
			Price:          1000,
			Amount:         1,
			ExecutedAmount: 0.25,
			Fee:            0.25,
			Cost:           250,
			Date:           start,
			LastUpdated:    start.Add(time.Minute),
			Trades:         []order.TradeHistory{{TID: "3", Price: 1000, Amount: 0.25, Side: order.Buy, Fee: 0.25, Total: 250, Timestamp: start.Add(time.Second)}},
		}}
		resp, err := fs.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
			Exchange:  fx.GetName(),
			AssetType: asset.Spot.String(),
			Pair:      &gctrpc.CurrencyPair{Delimiter: "-", Base: currency.BTC.String(), Quote: currency.USDT.String()},
			StartDate: start.Format(common.SimpleTimeFormatWithTimezone),
			EndDate:   start.AddDate(0, 0, 1).Format(common.SimpleTimeFormatWithTimezone),
		})
		require.NoError(t, err, "GetOrders must not error")
		exp := &gctrpc.GetOrdersResponse{Orders: []*gctrpc.OrderDetails{{
			Exchange:      fx.GetName(),
			Id:            "1",
			ClientOrderId: "2",
			BaseCurrency:  "BTC",
			QuoteCurrency: "USDT",
			AssetType:     "spot",
			OrderSide:     "BUY",
			OrderType:     "LIMIT",
			Status:        "PARTIALLY_FILLED",
			Price:         1000,
			Amount:        1,
			OpenVolume:    0.75,
			Fee:           0.25,
			Cost:          250,
			CreationTime:  "2026-10-01 00:00:00 UTC",
			UpdateTime:    "2026-10-01 00:01:00 UTC",
			Trades:        []*gctrpc.TradeHistory{{CreationTime: &timestamppb.Timestamp{Seconds: 1790812801}, Id: "3", Price: 1000, Amount: 0.25, Exchange: fx.GetName(), AssetType: "spot", OrderSide: "BUY", Fee: 0.25, Total: 250}},
		}}}
		assert.Equal(t, exp, resp, "GetOrders should return the order with its creation, update and fill times")
	})

	for _, tc := range []struct {
		name     string
		exchange string
		quote    string
		start    string
		exchErr  error
		wantCode codes.Code
	}{
		{name: "order side the exchange cannot parse", exchErr: fmt.Errorf("%q %w", "VENUE-ONLY", order.ErrSideIsInvalid), wantCode: codes.Unknown},
		{name: "order symbol the exchange cannot match", exchErr: fmt.Errorf("%w: XBTUSDTM", currency.ErrPairNotFound), wantCode: codes.Unknown},
		{name: "exchange without open order requests", exchErr: common.ErrFunctionNotSupported, wantCode: codes.Unimplemented},
		{name: "request with a start date alone", start: "2024-03-01 00:00:00 UTC", exchErr: errExpectedTestError, wantCode: codes.InvalidArgument},
		{name: "request with a pair the exchange does not list", quote: "JPY", exchErr: errExpectedTestError, wantCode: codes.InvalidArgument},
		{name: "unknown exchange", exchange: "unknown", exchErr: errExpectedTestError, wantCode: codes.NotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, exch := newUpstreamErrorServer(t, tc.exchErr)
			_, err := s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{
				Exchange:  cmp.Or(tc.exchange, exch.GetName()),
				AssetType: asset.Spot.String(),
				Pair:      &gctrpc.CurrencyPair{Base: "BTC", Quote: cmp.Or(tc.quote, "USD")},
				StartDate: tc.start,
			})
			require.Error(t, err, "GetOrders must error")
			assert.Equal(t, tc.wantCode, rpcStatusCode(err), "GetOrders should report a request problem only for its own checks")
		})
	}

	t.Run("every request error from the exchange", func(t *testing.T) {
		t.Parallel()
		for _, target := range requestErrors(t) {
			t.Run(target.Error(), func(t *testing.T) {
				t.Parallel()
				s, exch := newUpstreamErrorServer(t, fmt.Errorf("venue reply: %w", target))
				_, err := s.GetOrders(t.Context(), &gctrpc.GetOrdersRequest{Exchange: exch.GetName(), AssetType: asset.Spot.String(), Pair: &gctrpc.CurrencyPair{Base: "BTC", Quote: "USD"}})
				require.ErrorIsf(t, err, target, "GetOrders must return the exchange's error %v", target)
				assert.Equalf(t, codes.Unknown, rpcStatusCode(err), "GetOrders should answer Unknown for the exchange's error %v", target)
			})
		}
	})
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
	assert.Equal(t, codes.InvalidArgument, rpcStatusCode(err), "GetOrder should answer InvalidArgument for its own checks")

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
	assert.Equal(t, codes.InvalidArgument, rpcStatusCode(err), "GetOrder should answer InvalidArgument for its own checks")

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

	_, err = s.GetOrder(t.Context(), &gctrpc.GetOrderRequest{
		Exchange: exchName,
		OrderId:  "1234",
		Pair:     &gctrpc.CurrencyPair{Delimiter: "-", Base: currency.ETH.String(), Quote: currency.USDT.String()},
		Asset:    asset.Spot.String(),
	})
	assert.ErrorIs(t, err, errCurrencyPairInvalid, "GetOrder should reject a pair the exchange does not list")

	t.Run("order times", func(t *testing.T) {
		t.Parallel()
		fs, fx := setupFeesExchange(t)
		created := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
		fx.orderInfo = &order.Detail{
			Exchange:        fx.GetName(),
			OrderID:         "1",
			ClientOrderID:   "2",
			Pair:            currency.NewBTCUSDT(),
			AssetType:       asset.Spot,
			Side:            order.Sell,
			Type:            order.Limit,
			Status:          order.PartiallyFilled,
			Price:           1000,
			Amount:          1,
			ExecutedAmount:  0.25,
			RemainingAmount: 0.75,
			Fee:             0.25,
			Cost:            250,
			Date:            created,
			LastUpdated:     created.Add(time.Minute),
		}
		resp, err := fs.GetOrder(t.Context(), &gctrpc.GetOrderRequest{
			Exchange: fx.GetName(),
			OrderId:  "1",
			Pair:     &gctrpc.CurrencyPair{Delimiter: "-", Base: currency.BTC.String(), Quote: currency.USDT.String()},
			Asset:    asset.Spot.String(),
		})
		require.NoError(t, err, "GetOrder must not error")
		exp := &gctrpc.OrderDetails{
			Exchange:      fx.GetName(),
			Id:            "1",
			ClientOrderId: "2",
			BaseCurrency:  "BTC",
			QuoteCurrency: "USDT",
			AssetType:     "spot",
			OrderSide:     "SELL",
			OrderType:     "LIMIT",
			CreationTime:  "2026-10-01 00:00:00 UTC",
			Status:        "PARTIALLY_FILLED",
			Price:         1000,
			Amount:        1,
			OpenVolume:    0.75,
			Fee:           0.25,
			Trades:        []*gctrpc.TradeHistory{},
			Cost:          250,
			UpdateTime:    "2026-10-01 00:01:00 UTC",
		}
		assert.Equal(t, exp, resp, "GetOrder should return the order with its creation and update times")
	})

	t.Run("order and trades carry the returned asset type", func(t *testing.T) {
		t.Parallel()
		em := NewExchangeManager()
		exch, err := em.NewExchangeByName(testExchange)
		require.NoError(t, err, "NewExchangeByName must not error")
		exch.SetDefaults()
		b := exch.GetBase()
		b.Name = newUniqueFakeExchangeName()
		b.Enabled = true
		pair := currency.NewBTCUSD()
		b.CurrencyPairs.Pairs = map[asset.Item]*currency.PairStore{asset.Spot: {
			AssetEnabled:  true,
			Available:     currency.Pairs{pair},
			Enabled:       currency.Pairs{pair},
			ConfigFormat:  &currency.PairFormat{Uppercase: true},
			RequestFormat: &currency.PairFormat{Uppercase: true},
		}}
		detail := order.Detail{
			Exchange:  b.Name,
			OrderID:   "1234",
			Pair:      pair,
			AssetType: asset.Margin,
			Type:      order.Limit,
			Side:      order.Buy,
			Status:    order.Filled,
			Date:      time.Now(),
			Trades:    []order.TradeHistory{{TID: "1", Type: order.Limit, Side: order.Buy, Price: 1, Amount: 1, Exchange: b.Name}},
		}
		require.NoError(t, em.Add(&orderInfoExchange{IBotExchange: exch, detail: detail}), "Add must not error")
		var wg sync.WaitGroup
		om, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{})
		require.NoError(t, err, "SetupOrderManager must not error")
		om.started.Store(true)
		s := RPCServer{Engine: &Engine{Config: &config.Config{}, ExchangeManager: em, OrderManager: om}}
		resp, err := s.GetOrder(t.Context(), &gctrpc.GetOrderRequest{
			Exchange: b.Name,
			OrderId:  "1234",
			Pair:     &gctrpc.CurrencyPair{Base: pair.Base.String(), Quote: pair.Quote.String()},
			Asset:    asset.Spot.String(),
		})
		require.NoError(t, err, "GetOrder must not error")
		assert.Equal(t, detail.AssetType.String(), resp.AssetType, "order asset type should match the returned asset type")
		require.Len(t, resp.Trades, 1, "GetOrder must return the order's trade")
		assert.Equal(t, detail.AssetType.String(), resp.Trades[0].AssetType, "trade asset type should match the returned asset type")
	})

	for _, tc := range []struct {
		name     string
		exchange string
		orderID  string
		exchErr  error
		wantCode codes.Code
	}{
		{name: "order side the exchange cannot parse", orderID: "1", exchErr: fmt.Errorf("%q %w", "VENUE-ONLY", order.ErrSideIsInvalid), wantCode: codes.Unknown},
		{name: "order symbol the exchange cannot match", orderID: "1", exchErr: fmt.Errorf("%w: XBTUSDTM", currency.ErrPairNotFound), wantCode: codes.Unknown},
		{name: "exchange without order lookups", orderID: "1", exchErr: common.ErrFunctionNotSupported, wantCode: codes.Unimplemented},
		{name: "request without an order ID", exchErr: errExpectedTestError, wantCode: codes.InvalidArgument},
		{name: "unknown exchange", exchange: "unknown", orderID: "1", exchErr: errExpectedTestError, wantCode: codes.NotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, exch := newUpstreamErrorServer(t, tc.exchErr)
			_, err := s.GetOrder(t.Context(), &gctrpc.GetOrderRequest{
				Exchange: cmp.Or(tc.exchange, exch.GetName()),
				OrderId:  tc.orderID,
				Pair:     &gctrpc.CurrencyPair{Base: "BTC", Quote: "USD"},
				Asset:    asset.Spot.String(),
			})
			require.Error(t, err, "GetOrder must error")
			assert.Equal(t, tc.wantCode, rpcStatusCode(err), "GetOrder should report a request problem only for its own checks")
		})
	}

	t.Run("order lookup error names the order", func(t *testing.T) {
		t.Parallel()
		s, exch := newUpstreamErrorServer(t, errExpectedTestError)
		_, err := s.GetOrder(t.Context(), &gctrpc.GetOrderRequest{
			Exchange: exch.GetName(),
			OrderId:  "1337",
			Pair:     &gctrpc.CurrencyPair{Base: "BTC", Quote: "USD"},
			Asset:    asset.Spot.String(),
		})
		require.ErrorIs(t, err, errExpectedTestError, "GetOrder must return the exchange's error")
		assert.ErrorContains(t, err, "order 1337", "GetOrder should name the order it could not retrieve")
	})

	t.Run("every request error from the exchange", func(t *testing.T) {
		t.Parallel()
		for _, target := range requestErrors(t) {
			t.Run(target.Error(), func(t *testing.T) {
				t.Parallel()
				s, exch := newUpstreamErrorServer(t, fmt.Errorf("venue reply: %w", target))
				_, err := s.GetOrder(t.Context(), &gctrpc.GetOrderRequest{Exchange: exch.GetName(), OrderId: "1", Pair: &gctrpc.CurrencyPair{Base: "BTC", Quote: "USD"}, Asset: asset.Spot.String()})
				require.ErrorIsf(t, err, target, "GetOrder must return the exchange's error %v", target)
				assert.Equalf(t, codes.Unknown, rpcStatusCode(err), "GetOrder should answer Unknown for the exchange's error %v", target)
			})
		}
	})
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

	t.Run("missing pair", func(t *testing.T) {
		t.Parallel()
		_, err := s.UpsertDataHistoryJob(t.Context(), &gctrpc.UpsertDataHistoryJobRequest{Exchange: testExchange, Asset: asset.Spot.String()})
		assert.ErrorIs(t, err, errCurrencyPairUnset, "UpsertDataHistoryJob should reject a request without a pair")
	})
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
	m.jobDB = jobDBLoadingResultsByNickname{IDBService: m.jobDB, nickname: dhj.Nickname}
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
	require.NotEmpty(t, resp.JobResults, "full details by nickname must include the job results")

	byID, err := s.GetDataHistoryJobDetails(t.Context(), &gctrpc.GetDataHistoryJobDetailsRequest{Id: dhj.ID.String(), FullDetails: true})
	require.NoError(t, err, "GetDataHistoryJobDetails must not error")
	assert.Len(t, byID.JobResults, len(resp.JobResults), "full details by ID should include the job results")

	byID, err = s.GetDataHistoryJobDetails(t.Context(), &gctrpc.GetDataHistoryJobDetailsRequest{Id: dhj.ID.String()})
	require.NoError(t, err, "GetDataHistoryJobDetails must not error")
	assert.Empty(t, byID.JobResults, "job results should be left out unless full details are requested")

	t.Run("nickname taken over by another job", func(t *testing.T) {
		t.Parallel()
		mgr, _ := createDHM(t)
		server := RPCServer{Engine: &Engine{dataHistoryManager: mgr}}
		job := &DataHistoryJob{
			Nickname:  "TestGetDataHistoryJobDetailsTakenOver",
			Exchange:  testExchange,
			Asset:     asset.Spot,
			Pair:      currency.NewBTCUSD(),
			StartDate: time.Now().UTC().Add(-time.Minute * 2),
			EndDate:   time.Now().UTC(),
			Interval:  kline.OneMin,
		}
		require.NoError(t, mgr.UpsertJob(job, false), "UpsertJob must not error")
		mgr.jobDB = jobDBNicknameTakenOver{IDBService: mgr.jobDB, id: uuid.NewV4().String()}
		_, err := server.GetDataHistoryJobDetails(t.Context(), &gctrpc.GetDataHistoryJobDetailsRequest{Id: job.ID.String(), FullDetails: true})
		assert.ErrorIs(t, err, errJobNotFound, "full details by ID should refuse another job that has taken the nickname over")
	})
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

	_, err = s.GetManagedOrders(t.Context(), &gctrpc.GetOrdersRequest{
		Exchange:  exchName,
		AssetType: asset.Spot.String(),
		Pair:      &gctrpc.CurrencyPair{Delimiter: "-", Base: currency.ETH.String(), Quote: currency.USDT.String()},
	})
	assert.ErrorIs(t, err, errCurrencyPairInvalid, "GetManagedOrders should reject a pair the exchange does not list")

	withoutOrderManager := RPCServer{Engine: &Engine{ExchangeManager: em}}
	_, err = withoutOrderManager.GetManagedOrders(t.Context(), &gctrpc.GetOrdersRequest{Exchange: exchName, AssetType: asset.Spot.String(), Pair: p})
	assert.ErrorIs(t, err, ErrNilSubsystem, "GetManagedOrders should error without an order manager")

	t.Run("order and fill times", func(t *testing.T) {
		fs, fx := setupFeesExchange(t)
		created := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
		err := fs.OrderManager.Add(&order.Detail{
			Exchange:       fx.GetName(),
			OrderID:        "1",
			ClientOrderID:  "2",
			Pair:           currency.NewBTCUSDT(),
			AssetType:      asset.Spot,
			Side:           order.Buy,
			Type:           order.Limit,
			Status:         order.PartiallyFilled,
			Price:          1000,
			Amount:         1,
			ExecutedAmount: 0.25,
			Fee:            0.25,
			Cost:           250,
			Date:           created,
			LastUpdated:    created.Add(time.Minute),
			Trades:         []order.TradeHistory{{TID: "3", Price: 1000, Amount: 0.25, Side: order.Buy, Fee: 0.25, Total: 250, Timestamp: created.Add(time.Second)}},
		})
		require.NoError(t, err, "Add must not error")
		resp, err := fs.GetManagedOrders(t.Context(), &gctrpc.GetOrdersRequest{
			Exchange:  fx.GetName(),
			AssetType: asset.Spot.String(),
			Pair:      &gctrpc.CurrencyPair{Delimiter: "-", Base: currency.BTC.String(), Quote: currency.USDT.String()},
		})
		require.NoError(t, err, "GetManagedOrders must not error")
		exp := &gctrpc.GetOrdersResponse{Orders: []*gctrpc.OrderDetails{{
			Exchange:      fx.GetName(),
			Id:            "1",
			ClientOrderId: "2",
			BaseCurrency:  "BTC",
			QuoteCurrency: "USDT",
			AssetType:     "spot",
			OrderSide:     "BUY",
			OrderType:     "LIMIT",
			Status:        "PARTIALLY_FILLED",
			Price:         1000,
			Amount:        1,
			OpenVolume:    0.75,
			Fee:           0.25,
			Cost:          250,
			CreationTime:  "2026-10-01 00:00:00 UTC",
			UpdateTime:    "2026-10-01 00:01:00 UTC",
			Trades:        []*gctrpc.TradeHistory{{CreationTime: &timestamppb.Timestamp{Seconds: 1790812801}, Id: "3", Price: 1000, Amount: 0.25, Exchange: fx.GetName(), AssetType: "spot", OrderSide: "BUY", Fee: 0.25, Total: 250}},
		}}}
		assert.Equal(t, exp, resp, "GetManagedOrders should return the stored order with its creation, update and fill times")
	})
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

// Not parallel: RPCTestSetup replaces the global database connection, which some database repositories read without its lock
func TestRPCServer_GetTicker(t *testing.T) {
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

	t.Run("missing pair", func(t *testing.T) {
		_, err := (&RPCServer{}).GetTicker(t.Context(), &gctrpc.GetTickerRequest{})
		assert.ErrorIs(t, err, errCurrencyPairUnset, "GetTicker should reject a request without a pair")
	})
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

	t.Run("fees", func(t *testing.T) {
		t.Parallel()
		s, exch := setupFeesExchange(t)
		reported := order.Detail{Exchange: exch.GetName(), OrderID: "1", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Long, Status: order.Filled}
		reported.SetFees(newTestFees(t, order.FeeAmount{Currency: currency.USDT, Amount: 0.5}))
		exch.positionOrders = []order.Detail{reported, {Exchange: exch.GetName(), OrderID: "2", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures}}
		resp, err := s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{
			Exchange: exch.GetName(),
			Asset:    asset.USDTMarginedFutures.String(),
			Pair:     &gctrpc.CurrencyPair{Base: "BTC", Quote: "USDT"},
		})
		require.NoError(t, err, "GetFuturesPositionsOrders must not error")
		require.Len(t, resp.Positions, 1, "GetFuturesPositionsOrders must return the position")
		require.Len(t, resp.Positions[0].Orders, 2, "GetFuturesPositionsOrders must return both orders")
		assert.Equal(t, &gctrpc.Fees{Amounts: []*gctrpc.FeeAmount{{Currency: "USDT", Amount: 0.5}}}, resp.Positions[0].Orders[0].Fees, "GetFuturesPositionsOrders should return the order's fees")
		assert.Nil(t, resp.Positions[0].Orders[1].Fees, "GetFuturesPositionsOrders should leave fees that were not reported unset")
	})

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

	_, err = s.GetFuturesPositionsOrders(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesPositionsOrders should reject a nil request")

	_, err = s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{Exchange: fakeExchangeName, Asset: asset.Futures.String()})
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetFuturesPositionsOrders should reject a request without a pair")

	pair := &gctrpc.CurrencyPair{Delimiter: currency.DashDelimiter, Base: cp.Base.String(), Quote: cp.Quote.String()}
	_, err = s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{Exchange: "unknown", Asset: asset.Futures.String(), Pair: pair})
	assert.ErrorIs(t, err, ErrExchangeNotFound, "GetFuturesPositionsOrders should reject an exchange that is not loaded")

	_, err = s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{Exchange: fakeExchangeName, Asset: asset.Futures.String(), Pair: pair, SyncWithOrderManager: true})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetFuturesPositionsOrders should not sync positions the order manager cannot track for the exchange")

	_, err = s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{Exchange: fakeExchangeName, Asset: "bogus", Pair: pair})
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetFuturesPositionsOrders should reject an unknown asset")

	_, err = s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{Exchange: fakeExchangeName, Asset: asset.USDTMarginedFutures.String(), Pair: pair})
	assert.ErrorIs(t, err, currency.ErrAssetNotFound, "GetFuturesPositionsOrders should reject a futures asset the exchange has not set up")

	_, err = s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{
		Exchange: fakeExchangeName,
		Asset:    asset.Futures.String(),
		Pair:     &gctrpc.CurrencyPair{Delimiter: currency.DashDelimiter, Base: currency.ETH.String(), Quote: cp.Quote.String()},
	})
	assert.ErrorIs(t, err, currency.ErrPairNotFound, "GetFuturesPositionsOrders should reject a pair the exchange has not enabled")

	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	var parseErr *time.ParseError
	_, err = s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{Exchange: fakeExchangeName, Asset: asset.Futures.String(), Pair: pair, StartDate: "2026-10-01"})
	assert.ErrorAs(t, err, &parseErr, "GetFuturesPositionsOrders should reject a start date without a time and time zone")

	_, err = s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{
		Exchange:  fakeExchangeName,
		Asset:     asset.Futures.String(),
		Pair:      pair,
		StartDate: start.Format(common.SimpleTimeFormatWithTimezone),
		EndDate:   "2026-10-02",
	})
	assert.ErrorAs(t, err, &parseErr, "GetFuturesPositionsOrders should reject an end date without a time and time zone")

	_, err = s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{
		Exchange:  fakeExchangeName,
		Asset:     asset.Futures.String(),
		Pair:      pair,
		StartDate: start.AddDate(0, 0, 1).Format(common.SimpleTimeFormatWithTimezone),
		EndDate:   start.Format(common.SimpleTimeFormatWithTimezone),
	})
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFuturesPositionsOrders should reject a start date after the end date")

	btcusdt := &gctrpc.CurrencyPair{Base: currency.BTC.String(), Quote: currency.USDT.String()}
	t.Run("positions unsupported", func(t *testing.T) {
		t.Parallel()
		fs, fx := setupFeesExchange(t)
		fx.GetBase().Features.Supports.FuturesCapabilities.Positions = false
		_, err := fs.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{Exchange: fx.GetName(), Asset: asset.USDTMarginedFutures.String(), Pair: btcusdt})
		assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetFuturesPositionsOrders should reject an exchange without futures position support")
	})

	t.Run("exchange disabled", func(t *testing.T) {
		t.Parallel()
		fs, fx := setupFeesExchange(t)
		fx.SetEnabled(false)
		_, err := fs.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{Exchange: fx.GetName(), Asset: asset.USDTMarginedFutures.String(), Pair: btcusdt})
		assert.ErrorIs(t, err, errExchangeNotEnabled, "GetFuturesPositionsOrders should reject a disabled exchange")
	})

	t.Run("exchange error", func(t *testing.T) {
		t.Parallel()
		_, fx := setupFeesExchange(t)
		// Unwrapped, Binance rejects a lookup that starts before its order history limit without calling its API
		unwrapped := NewExchangeManager()
		require.NoError(t, unwrapped.Add(fx.IBotExchange), "Add must not error")
		_, err := (&RPCServer{Engine: &Engine{ExchangeManager: unwrapped}}).GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{
			Exchange: fx.GetName(),
			Asset:    asset.USDTMarginedFutures.String(),
			Pair:     btcusdt,
		})
		assert.ErrorIs(t, err, futures.ErrOrderHistoryTooLarge, "GetFuturesPositionsOrders should return the exchange's error")
	})

	t.Run("no orders", func(t *testing.T) {
		t.Parallel()
		fs, fx := setupFeesExchange(t)
		resp, err := fs.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{Exchange: fx.GetName(), Asset: asset.USDTMarginedFutures.String(), Pair: btcusdt})
		require.NoError(t, err, "GetFuturesPositionsOrders must not error")
		assert.Equal(t, &gctrpc.GetFuturesPositionsOrdersResponse{}, resp, "GetFuturesPositionsOrders should return no positions when the exchange reports no orders")
	})

	t.Run("order manager sync error", func(t *testing.T) {
		t.Parallel()
		fs, fx := setupFeesExchange(t)
		fx.GetBase().Features.Supports.FuturesCapabilities.OrderManagerPositionTracking = true
		fx.positionOrders = []order.Detail{{Exchange: fx.GetName(), OrderID: "1", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Long, Status: order.Filled}}
		_, err := fs.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{
			Exchange:             fx.GetName(),
			Asset:                asset.USDTMarginedFutures.String(),
			Pair:                 btcusdt,
			SyncWithOrderManager: true,
		})
		assert.ErrorIs(t, err, errFuturesTrackingDisabled, "GetFuturesPositionsOrders should return the order manager's error")
	})

	t.Run("order manager sync", func(t *testing.T) {
		t.Parallel()
		fs, fx := setupFeesExchange(t)
		fx.GetBase().Features.Supports.FuturesCapabilities.OrderManagerPositionTracking = true
		fs.OrderManager.activelyTrackFuturesPositions = true
		fx.positionOrders = []order.Detail{
			{
				Exchange:       fx.GetName(),
				OrderID:        "1",
				ClientOrderID:  "2",
				Pair:           currency.NewBTCUSDT(),
				AssetType:      asset.USDTMarginedFutures,
				Side:           order.Long,
				Type:           order.Market,
				Status:         order.Filled,
				Price:          1000,
				Amount:         1,
				ExecutedAmount: 1,
				ContractAmount: 1,
				Fee:            0.5,
				Cost:           1000,
				Date:           start,
				LastUpdated:    start.Add(time.Second),
			},
			{
				Exchange:       fx.GetName(),
				OrderID:        "3",
				ClientOrderID:  "4",
				Pair:           currency.NewBTCUSDT(),
				AssetType:      asset.USDTMarginedFutures,
				Side:           order.Short,
				Type:           order.Market,
				Status:         order.Filled,
				Price:          1100,
				Amount:         1,
				ExecutedAmount: 1,
				ContractAmount: 1,
				Fee:            0.5,
				Cost:           1100,
				Date:           start.Add(time.Hour),
				LastUpdated:    start.Add(time.Hour + time.Second),
			},
		}
		resp, err := fs.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{
			Exchange:             fx.GetName(),
			Asset:                asset.USDTMarginedFutures.String(),
			Pair:                 btcusdt,
			SyncWithOrderManager: true,
		})
		require.NoError(t, err, "GetFuturesPositionsOrders must not error")
		exp := &gctrpc.GetFuturesPositionsOrdersResponse{Positions: []*gctrpc.FuturePosition{{
			Exchange:               fx.GetName(),
			Asset:                  "usdtmarginedfutures",
			Pair:                   &gctrpc.CurrencyPair{Base: "BTC", Quote: "USDT"},
			ContractSettlementType: "unset",
			Orders: []*gctrpc.OrderDetails{
				{
					Exchange:       fx.GetName(),
					Id:             "1",
					ClientOrderId:  "2",
					BaseCurrency:   "BTC",
					QuoteCurrency:  "USDT",
					AssetType:      "usdtmarginedfutures",
					OrderSide:      "LONG",
					OrderType:      "MARKET",
					CreationTime:   "2026-10-01 00:00:00 UTC",
					UpdateTime:     "2026-10-01 00:00:01 UTC",
					Status:         "FILLED",
					Price:          1000,
					Amount:         1,
					Fee:            0.5,
					Cost:           1000,
					ContractAmount: 1,
				},
				{
					Exchange:       fx.GetName(),
					Id:             "3",
					ClientOrderId:  "4",
					BaseCurrency:   "BTC",
					QuoteCurrency:  "USDT",
					AssetType:      "usdtmarginedfutures",
					OrderSide:      "SHORT",
					OrderType:      "MARKET",
					CreationTime:   "2026-10-01 01:00:00 UTC",
					UpdateTime:     "2026-10-01 01:00:01 UTC",
					Status:         "FILLED",
					Price:          1100,
					Amount:         1,
					Fee:            0.5,
					Cost:           1100,
					ContractAmount: 1,
				},
			},
		}}}
		assert.Equal(t, exp, resp, "GetFuturesPositionsOrders should return the position's orders")
		positions, err := fs.OrderManager.GetFuturesPositionsForExchange(fx.GetName(), asset.USDTMarginedFutures, currency.NewBTCUSDT())
		require.NoError(t, err, "GetFuturesPositionsForExchange must not error")
		require.Len(t, positions, 1, "the order manager must track the position")
		assert.Equal(t, order.Closed, positions[0].Status, "the order manager should close the position that the orders opened and closed")
		assert.Len(t, positions[0].Orders, 2, "the order manager should track both orders")
	})

	t.Run("sync without an order manager", func(t *testing.T) {
		t.Parallel()
		b.Features.Supports.FuturesCapabilities.OrderManagerPositionTracking = true
		noOrderManager := RPCServer{Engine: &Engine{ExchangeManager: em, currencyStateManager: getDummyStateManager(em)}}
		_, err := noOrderManager.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{
			Exchange:             fakeExchangeName,
			Asset:                asset.Futures.String(),
			Pair:                 &gctrpc.CurrencyPair{Delimiter: currency.DashDelimiter, Base: cp.Base.String(), Quote: cp.Quote.String()},
			SyncWithOrderManager: true,
		})
		assert.ErrorIs(t, err, ErrNilSubsystem, "GetFuturesPositionsOrders should report the missing order manager")
	})

	for _, tc := range []struct {
		name       string
		exchange   string
		assetType  string
		quote      string
		start, end string
		sync       bool
		exchErr    error
		wantErr    error
		wantCode   codes.Code
	}{
		{name: "order side the exchange cannot parse", exchErr: fmt.Errorf("%q %w", "VENUE-ONLY", order.ErrSideIsInvalid), wantErr: order.ErrSideIsInvalid, wantCode: codes.Unknown},
		{name: "order symbol the exchange cannot match", exchErr: fmt.Errorf("%w: XBTUSDTM", currency.ErrPairNotFound), wantErr: currency.ErrPairNotFound, wantCode: codes.Unknown},
		{name: "exchange without position orders", exchErr: common.ErrFunctionNotSupported, wantErr: common.ErrFunctionNotSupported, wantCode: codes.Unimplemented},
		{name: "position order the order manager cannot track", sync: true, wantErr: order.ErrSideIsInvalid, wantCode: codes.Unknown},
		{name: "request with a spot asset", assetType: asset.Spot.String(), exchErr: errExpectedTestError, wantErr: futures.ErrNotFuturesAsset, wantCode: codes.InvalidArgument},
		{name: "request with a pair the exchange does not list", quote: "JPY", exchErr: errExpectedTestError, wantErr: currency.ErrPairNotFound, wantCode: codes.NotFound},
		{name: "request ending before it starts", start: "2024-03-02 00:00:00 UTC", end: "2024-03-01 00:00:00 UTC", exchErr: errExpectedTestError, wantErr: common.ErrStartAfterEnd, wantCode: codes.InvalidArgument},
		{name: "unknown exchange", exchange: "unknown", exchErr: errExpectedTestError, wantErr: ErrExchangeNotFound, wantCode: codes.NotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, exch := newUpstreamErrorServer(t, tc.exchErr)
			_, err := s.GetFuturesPositionsOrders(t.Context(), &gctrpc.GetFuturesPositionsOrdersRequest{
				Exchange:             cmp.Or(tc.exchange, exch.GetName()),
				Asset:                cmp.Or(tc.assetType, asset.Futures.String()),
				Pair:                 &gctrpc.CurrencyPair{Base: "BTC", Quote: cmp.Or(tc.quote, "USD")},
				StartDate:            tc.start,
				EndDate:              tc.end,
				SyncWithOrderManager: tc.sync,
			})
			require.ErrorIs(t, err, tc.wantErr, "GetFuturesPositionsOrders must return the error of the check or call that failed")
			assert.Equal(t, tc.wantCode, rpcStatusCode(err), "GetFuturesPositionsOrders should report a request problem only for its own checks")
		})
	}

	positionsRequest := func(exchangeName string) *gctrpc.GetFuturesPositionsOrdersRequest {
		return &gctrpc.GetFuturesPositionsOrdersRequest{
			Exchange:             exchangeName,
			Asset:                asset.Futures.String(),
			Pair:                 &gctrpc.CurrencyPair{Base: "BTC", Quote: "USD"},
			SyncWithOrderManager: true,
		}
	}

	t.Run("every request error from the exchange", func(t *testing.T) {
		t.Parallel()
		for _, target := range requestErrors(t) {
			t.Run(target.Error(), func(t *testing.T) {
				t.Parallel()
				s, exch := newUpstreamErrorServer(t, fmt.Errorf("venue reply: %w", target))
				_, err := s.GetFuturesPositionsOrders(t.Context(), positionsRequest(exch.GetName()))
				require.ErrorIsf(t, err, target, "GetFuturesPositionsOrders must return the exchange's error %v", target)
				assert.Equalf(t, codes.Unknown, rpcStatusCode(err), "GetFuturesPositionsOrders should answer Unknown for the exchange's error %v", target)
			})
		}
	})

	t.Run("every request error from the order manager", func(t *testing.T) {
		t.Parallel()
		for _, target := range requestErrors(t) {
			t.Run(target.Error(), func(t *testing.T) {
				t.Parallel()
				s, exch := newUpstreamErrorServer(t, nil)
				exch.positionSide, exch.tickerErr = order.Long, fmt.Errorf("ticker: %w", target)
				_, err := s.GetFuturesPositionsOrders(t.Context(), positionsRequest(exch.GetName()))
				require.ErrorIsf(t, err, target, "GetFuturesPositionsOrders must return the order manager's error %v", target)
				assert.Equal(t, 1, exch.tickerLookups, "GetFuturesPositionsOrders should reach the order manager's ticker lookup")
				assert.Equalf(t, codes.Unknown, rpcStatusCode(err), "GetFuturesPositionsOrders should answer Unknown for the order manager's error %v", target)
			})
		}
	})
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
		Interval:  int64(kline.OneDay),
	})
	assert.ErrorIs(t, err, errExpectedTestError, "GetTechnicalAnalysis should return the exchange's candle error")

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

	_, err = s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
		Exchange:      fakeExchangeName,
		AssetType:     "spot",
		Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
		Interval:      int64(kline.OneDay),
		AlgorithmType: "COCO",
		Period:        9,
	})
	assert.ErrorIs(t, err, errOtherPairUnset, "COCO should require the other pair")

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
		Period:        8,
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

	t.Run("missing pair", func(t *testing.T) {
		t.Parallel()
		_, err := s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{Exchange: fakeExchangeName, AssetType: asset.Spot.String()})
		assert.ErrorIs(t, err, errCurrencyPairUnset, "GetTechnicalAnalysis should reject a request without a pair")
	})

	rangeStart := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		interval kline.Interval
		dated    bool
	}{
		{name: "unset interval"},
		{name: "unset interval with a date range", dated: true},
		{name: "negative interval", interval: -kline.OneHour},
		{name: "negative interval with a date range", interval: -kline.OneHour, dated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name, requested := newCandleRequestRecorder(t, em)
			req := &gctrpc.GetTechnicalAnalysisRequest{
				Exchange:      name,
				AssetType:     asset.Spot.String(),
				Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
				Interval:      int64(tc.interval),
				AlgorithmType: "sma",
				Period:        9,
			}
			if tc.dated {
				req.Start = timestamppb.New(rangeStart)
				req.End = timestamppb.New(rangeStart.Add(24 * time.Hour))
			}
			_, err := s.GetTechnicalAnalysis(t.Context(), req)
			assert.ErrorIs(t, err, kline.ErrInvalidInterval, "GetTechnicalAnalysis should reject an interval that is not positive")
			assert.Empty(t, *requested, "GetTechnicalAnalysis should not request candles for an interval that is not positive")
		})
	}

	t.Run("COCO other pair without a quote currency", func(t *testing.T) {
		t.Parallel()
		other, err := em.NewExchangeByName(testExchange)
		require.NoError(t, err, "NewExchangeByName must not error")
		other.GetBase().Name = "COCO other exchange"
		var requested []string
		require.NoError(t, em.Add(candleRequestRecorder{IBotExchange: other, requested: &requested}), "adding the other exchange must not error")
		analysis, err := s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
			Exchange:       fakeExchangeName,
			AssetType:      "spot",
			Pair:           &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
			OtherExchange:  "COCO other exchange",
			OtherPair:      &gctrpc.CurrencyPair{Base: "usd"},
			OtherAssetType: asset.MarginFunding.String(),
			Interval:       int64(kline.OneDay),
			AlgorithmType:  "COCO",
			Period:         9,
		})
		require.NoError(t, err, "COCO must accept a margin funding instrument, which has no quote currency, as the other pair")
		assert.Equal(t, []string{"USD " + asset.MarginFunding.String()}, requested, "COCO should request the other pair's candles for the margin funding instrument")
		assert.Len(t, analysis.Signals["COCO"].Signals, 33, "COCO should return one signal entry per candle")
	})

	t.Run("COCO other pair without currencies", func(t *testing.T) {
		t.Parallel()
		_, err := s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
			Exchange:      fakeExchangeName,
			AssetType:     "spot",
			Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
			OtherPair:     &gctrpc.CurrencyPair{Delimiter: "-"},
			Interval:      int64(kline.OneDay),
			AlgorithmType: "COCO",
			Period:        9,
		})
		assert.ErrorIs(t, err, errOtherPairUnset, "COCO should refuse an other pair with neither currency")
	})

	t.Run("range too large", func(t *testing.T) {
		t.Parallel()
		_, err := s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
			Exchange:      fakeExchangeName,
			AssetType:     asset.Spot.String(),
			Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
			Interval:      int64(kline.OneMin),
			Start:         timestamppb.New(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)),
			End:           timestamppb.New(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)),
			AlgorithmType: "sma",
			Period:        9,
		})
		assert.ErrorIs(t, err, errRangeTooLarge, "GetTechnicalAnalysis should reject a range with too many candles")
	})

	limitStart := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Run("range at the request limit", func(t *testing.T) {
		t.Parallel()
		_, err := s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
			Exchange:      fakeExchangeName,
			AssetType:     asset.Spot.String(),
			Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
			Interval:      int64(kline.OneHour),
			Start:         timestamppb.New(limitStart),
			End:           timestamppb.New(limitStart.Add(100_000 * time.Hour)),
			AlgorithmType: "sma",
			Period:        9,
		})
		assert.NoError(t, err, "GetTechnicalAnalysis should accept a range of 100,000 candles")
	})

	t.Run("range one candle over the request limit", func(t *testing.T) {
		t.Parallel()
		_, err := s.GetTechnicalAnalysis(t.Context(), &gctrpc.GetTechnicalAnalysisRequest{
			Exchange:      fakeExchangeName,
			AssetType:     asset.Spot.String(),
			Pair:          &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"},
			Interval:      int64(kline.FiveMin),
			Start:         timestamppb.New(limitStart),
			End:           timestamppb.New(limitStart.Add(100_001 * 5 * time.Minute)),
			AlgorithmType: "sma",
			Period:        9,
		})
		assert.ErrorIs(t, err, errRangeTooLarge, "GetTechnicalAnalysis should reject a range of 100,001 candles")
	})

	for _, tc := range []struct {
		name    string
		req     *gctrpc.GetTechnicalAnalysisRequest
		wantErr error
	}{
		{
			name:    "BBANDS moving average type is an invalid argument",
			req:     &gctrpc.GetTechnicalAnalysisRequest{AlgorithmType: "bbands", Period: 9, StandardDeviationUp: 0.5, StandardDeviationDown: 0.5, MovingAverageType: 2},
			wantErr: kline.ErrInvalidMovingAverageType,
		},
		{
			name:    "BBANDS moving average type beyond 32 bits is an invalid argument",
			req:     &gctrpc.GetTechnicalAnalysisRequest{AlgorithmType: "bbands", Period: 9, StandardDeviationUp: 0.5, StandardDeviationDown: 0.5, MovingAverageType: 1 << 32},
			wantErr: kline.ErrInvalidMovingAverageType,
		},
		{
			name:    "BBANDS upper deviation multiplier of NaN is an invalid argument",
			req:     &gctrpc.GetTechnicalAnalysisRequest{AlgorithmType: "bbands", Period: 9, StandardDeviationUp: math.NaN(), StandardDeviationDown: 0.5},
			wantErr: kline.ErrInvalidDeviationMultiplier,
		},
		{
			name:    "BBANDS lower deviation multiplier above 3e37 is an invalid argument",
			req:     &gctrpc.GetTechnicalAnalysisRequest{AlgorithmType: "bbands", Period: 9, StandardDeviationUp: 0.5, StandardDeviationDown: 3.1e37},
			wantErr: kline.ErrInvalidDeviationMultiplier,
		},
		{
			name:    "BBANDS period of one is an invalid argument",
			req:     &gctrpc.GetTechnicalAnalysisRequest{AlgorithmType: "bbands", Period: 1, StandardDeviationUp: 0.5, StandardDeviationDown: 0.5},
			wantErr: kline.ErrInvalidPeriod,
		},
		{
			name:    "MFI period of one is an invalid argument",
			req:     &gctrpc.GetTechnicalAnalysisRequest{AlgorithmType: "mfi", Period: 1},
			wantErr: kline.ErrInvalidPeriod,
		},
		{
			name:    "MACD fast period of one is an invalid argument",
			req:     &gctrpc.GetTechnicalAnalysisRequest{AlgorithmType: "macd", FastPeriod: 1, SlowPeriod: 26, Period: 9},
			wantErr: kline.ErrInvalidPeriod,
		},
		{
			name:    "ATR period equal to the candle count is an invalid argument",
			req:     &gctrpc.GetTechnicalAnalysisRequest{AlgorithmType: "atr", Period: 33},
			wantErr: kline.ErrInvalidPeriod,
		},
		{
			name:    "RSI period equal to the candle count is an invalid argument",
			req:     &gctrpc.GetTechnicalAnalysisRequest{AlgorithmType: "rsi", Period: 33},
			wantErr: kline.ErrInvalidPeriod,
		},
		{
			name:    "MACD slow period above the candle count is an invalid argument",
			req:     &gctrpc.GetTechnicalAnalysisRequest{AlgorithmType: "macd", FastPeriod: 2, SlowPeriod: 34, Period: 1},
			wantErr: kline.ErrNotEnoughData,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.req.Exchange = fakeExchangeName
			tc.req.AssetType = asset.Spot.String()
			tc.req.Pair = &gctrpc.CurrencyPair{Base: "btc", Quote: "usd"}
			tc.req.Interval = int64(kline.OneDay)
			_, err := s.GetTechnicalAnalysis(t.Context(), tc.req)
			assert.ErrorIs(t, err, tc.wantErr, "GetTechnicalAnalysis should return the indicator's error")
			assert.Equal(t, codes.InvalidArgument, rpcStatusCode(err), "the indicator's error should map to InvalidArgument")
		})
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

	t.Run("missing pair", func(t *testing.T) {
		t.Parallel()
		_, err := s.GetFundingRates(t.Context(), &gctrpc.GetFundingRatesRequest{Exchange: fakeExchangeName, Asset: asset.USDTMarginedFutures.String()})
		assert.ErrorIs(t, err, errCurrencyPairUnset, "GetFundingRates should reject a request without a pair")
	})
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

	t.Run("missing pair", func(t *testing.T) {
		t.Parallel()
		_, err := s.GetLatestFundingRate(t.Context(), &gctrpc.GetLatestFundingRateRequest{Exchange: fakeExchangeName, Asset: asset.USDTMarginedFutures.String()})
		assert.ErrorIs(t, err, errCurrencyPairUnset, "GetLatestFundingRate should reject a request without a pair")
	})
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

	t.Run("funding options need funding payments", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			request *gctrpc.GetManagedPositionRequest
		}{
			{name: "full funding rates", request: &gctrpc.GetManagedPositionRequest{IncludeFullFundingRates: true}},
			{name: "predicted rate", request: &gctrpc.GetManagedPositionRequest{IncludePredictedRate: true}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := (&RPCServer{}).GetManagedPosition(t.Context(), tc.request)
				assert.ErrorIs(t, err, futures.ErrGetFundingDataRequired, "GetManagedPosition should require funding payments for funding options")
			})
		}
	})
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

	t.Run("funding options need funding payments", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			request *gctrpc.GetAllManagedPositionsRequest
		}{
			{name: "full funding rates", request: &gctrpc.GetAllManagedPositionsRequest{IncludeFullFundingRates: true}},
			{name: "predicted rate", request: &gctrpc.GetAllManagedPositionsRequest{IncludePredictedRate: true}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := (&RPCServer{}).GetAllManagedPositions(t.Context(), tc.request)
				assert.ErrorIs(t, err, futures.ErrGetFundingDataRequired, "GetAllManagedPositions should require funding payments for funding options")
			})
		}
	})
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

	t.Run("missing pair", func(t *testing.T) {
		t.Parallel()
		_, err := s.GetOrderbookMovement(t.Context(), &gctrpc.GetOrderbookMovementRequest{Exchange: uniqueFakeExchangeName, Asset: asset.Spot.String()})
		assert.ErrorIs(t, err, errCurrencyPairUnset, "GetOrderbookMovement should reject a request without a pair")
	})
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

	t.Run("missing pair", func(t *testing.T) {
		t.Parallel()
		_, err := s.GetOrderbookAmountByNominal(t.Context(), &gctrpc.GetOrderbookAmountByNominalRequest{Exchange: uniqueFakeExchangeName, Asset: asset.Spot.String()})
		assert.ErrorIs(t, err, errCurrencyPairUnset, "GetOrderbookAmountByNominal should reject a request without a pair")
	})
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

	t.Run("missing pair", func(t *testing.T) {
		t.Parallel()
		_, err := s.GetOrderbookAmountByImpact(t.Context(), &gctrpc.GetOrderbookAmountByImpactRequest{Exchange: uniqueFakeExchangeName, Asset: asset.Spot.String()})
		assert.ErrorIs(t, err, errCurrencyPairUnset, "GetOrderbookAmountByImpact should reject a request without a pair")
	})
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

	for _, tc := range []struct {
		name string
		pair *gctrpc.CurrencyPair
	}{
		{name: "missing data pair"},
		{name: "missing quote", pair: &gctrpc.CurrencyPair{Base: currency.BTC.String()}},
		{name: "missing base", pair: &gctrpc.CurrencyPair{Quote: currency.USDT.String()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := s.GetOpenInterest(t.Context(), &gctrpc.GetOpenInterestRequest{
				Exchange: fakeExchangeName,
				Data:     []*gctrpc.OpenInterestDataRequest{{Asset: asset.USDTMarginedFutures.String(), Pair: tc.pair}},
			})
			assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetOpenInterest should reject an incomplete pair")
		})
	}

	t.Run("zero-valued key in the exchange response", func(t *testing.T) {
		t.Parallel()
		em := NewExchangeManager()
		exch, err := em.NewExchangeByName("binance")
		require.NoError(t, err, "NewExchangeByName must not error")
		exch.SetDefaults()
		b := exch.GetBase()
		b.Name = newUniqueFakeExchangeName()
		b.Enabled = true
		require.NoError(t, em.Add(zeroKeyOpenInterestExchange{fExchange{IBotExchange: exch}}), "Add must not error")
		resp, err := (&RPCServer{Engine: &Engine{ExchangeManager: em}}).GetOpenInterest(t.Context(), &gctrpc.GetOpenInterestRequest{Exchange: b.Name})
		require.NoError(t, err, "GetOpenInterest must not error")
		require.Len(t, resp.Data, 1, "GetOpenInterest must return the exchange's entry")
		assert.Empty(t, resp.Data[0].Pair.Base, "a missing base should be returned empty")
		assert.Empty(t, resp.Data[0].Pair.Quote, "a missing quote should be returned empty")
	})
}

func TestStartRPCRESTProxy(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	tempDirTLS := filepath.Join(tempDir, "tls")
	require.NoError(t, grpcserver.CheckCerts(tempDirTLS), "CheckCerts must not error")

	// The default configuration listens on localhost, which also verifies the TLS certificate's localhost DNS name
	gRPCAddress, proxyAddress := network.ReserveAddress(t, "localhost", network.EnginePorts), network.ReserveAddress(t, "localhost", network.EnginePorts)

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

	require.Eventually(t, func() bool { return network.CanDial(t, proxyAddress) }, 5*time.Second, 10*time.Millisecond, "gRPC proxy must accept TCP connections after startup")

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

	t.Run("Validation errors are bad requests", func(t *testing.T) {
		t.Parallel()
		body := strings.NewReader(`{"exchange":"` + exchName + `","assetType":"spot"}`)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+proxyAddress+"/v1/getticker", body)
		require.NoError(t, err, "NewRequestWithContext must not error")
		req.Header.Set("Content-Type", "application/json")
		req.SetBasicAuth("bobmarley", "Sup3rdup3rS3cr3t")
		resp, err := client.Do(req)
		require.NoError(t, err, "Do must not error")
		defer resp.Body.Close()
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "a request without a pair should be a bad request")
	})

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

func TestAuthenticateClient(t *testing.T) {
	t.Parallel()
	s := &RPCServer{Engine: &Engine{Config: &config.Config{RemoteControl: config.RemoteControlConfig{Username: "bobmarley", Password: "Sup3rdup3rS3cr3t"}}}}
	encode := func(s string) string { return "Basic " + base64.StdEncoding.EncodeToString([]byte(s)) }
	valid := encode("bobmarley:Sup3rdup3rS3cr3t")
	for _, tc := range []struct {
		name        string
		md          metadata.MD
		wantCode    codes.Code
		wantErr     bool
		wantCreds   bool
		wantVerbose bool
	}{
		{name: "no metadata", wantCode: codes.Unauthenticated},
		{name: "malformed authorisation", md: metadata.Pairs("authorization", "Basic"), wantCode: codes.Unauthenticated},
		{name: "wrong password", md: metadata.Pairs("authorization", encode("bobmarley:wrong")), wantCode: codes.Unauthenticated},
		{name: "valid credentials", md: metadata.Pairs("authorization", valid)},
		{name: "credential override", md: metadata.Pairs("authorization", valid, string(accounts.ContextCredentialsFlag), "key:altkey,secret:altsecret"), wantCreds: true},
		{name: "malformed credential override", md: metadata.Pairs("authorization", valid, string(accounts.ContextCredentialsFlag), "key"), wantErr: true},
		{name: "verbose", md: metadata.Pairs("authorization", valid, "verbose", "true"), wantVerbose: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if tc.md != nil {
				ctx = metadata.NewIncomingContext(ctx, tc.md)
			}
			gotCtx, err := s.authenticateClient(ctx)
			if tc.wantCode != codes.OK {
				assert.Equal(t, tc.wantCode, grpcstatus.Code(err), "authenticateClient should reject with the expected code")
				return
			}
			if tc.wantErr {
				assert.Error(t, err, "authenticateClient should reject malformed credential metadata")
				return
			}
			require.NoError(t, err, "authenticateClient must not error")
			assert.Equal(t, tc.wantCreds, gotCtx.Value(accounts.ContextCredentialsFlag) != nil, "authenticateClient should deploy credentials only from credential metadata")
			assert.Equal(t, tc.wantVerbose, gctrequest.IsVerbose(gotCtx, false), "authenticateClient should enable verbose only from verbose metadata")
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
	require.NoError(t, grpcserver.CheckCerts(tempDirTLS), "CheckCerts must not error")

	listenAddress := network.ReserveAddress(t, "127.0.0.1", network.EnginePorts)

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

	assert.Eventually(t, func() bool { return network.CanDial(t, listenAddress) }, 5*time.Second, 100*time.Millisecond, "gRPC listener should accept TCP connections after startup")
	cancel()
	assert.Eventually(t, func() bool { return !network.CanDial(t, listenAddress) }, 5*time.Second, 100*time.Millisecond, "gRPC listener should close after context cancellation")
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

func TestFeesToRPC(t *testing.T) {
	t.Parallel()
	assert.Nil(t, feesToRPC(order.Fees{}), "feesToRPC should leave fees that were not reported unset")
	assert.Equal(t, &gctrpc.Fees{}, feesToRPC(newTestFees(t)), "feesToRPC should set no amounts for no fees")
	fees := newTestFees(t, order.FeeAmount{Currency: currency.USDT, Amount: -0.05}, order.FeeAmount{Currency: currency.BTC})
	exp := &gctrpc.Fees{Amounts: []*gctrpc.FeeAmount{{Currency: "BTC"}, {Currency: "USDT", Amount: -0.05}}}
	assert.Equal(t, exp, feesToRPC(fees), "feesToRPC should keep every currency, zero fees and rebates")
}

// TestFeesRPCPresence checks that fees that were not reported, no fees and a zero fee stay distinct through the gRPC
// wire encoding and through the JSON the gateway serves, with or without unpopulated fields
func TestFeesRPCPresence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fees *gctrpc.Fees
	}{
		{name: "not reported"},
		{name: "no fees", fees: &gctrpc.Fees{}},
		{name: "zero fee", fees: &gctrpc.Fees{Amounts: []*gctrpc.FeeAmount{{Currency: "BTC"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := &gctrpc.OrderDetails{Id: "1", Fees: tc.fees, Trades: []*gctrpc.TradeHistory{{Id: "1", Fees: tc.fees}}}
			b, err := proto.Marshal(in)
			require.NoError(t, err, "proto.Marshal must not error")
			out := new(gctrpc.OrderDetails)
			require.NoError(t, proto.Unmarshal(b, out), "proto.Unmarshal must not error")
			assert.Equal(t, tc.fees != nil, out.Fees != nil, "the wire encoding should keep whether fees were reported")
			assert.True(t, proto.Equal(in, out), "the wire encoding should keep the fees")
			// Cases encode the one message in turn, so they run in order
			for _, emitUnpopulated := range []bool{false, true} {
				t.Run(fmt.Sprintf("EmitUnpopulated %t", emitUnpopulated), func(t *testing.T) {
					j, err := protojson.MarshalOptions{EmitUnpopulated: emitUnpopulated}.Marshal(in)
					require.NoErrorf(t, err, "protojson Marshal must not error with EmitUnpopulated %t", emitUnpopulated)
					out = new(gctrpc.OrderDetails)
					require.NoErrorf(t, protojson.Unmarshal(j, out), "protojson Unmarshal must not error with EmitUnpopulated %t", emitUnpopulated)
					assert.Equalf(t, tc.fees != nil, out.Fees != nil, "JSON should keep whether fees were reported with EmitUnpopulated %t", emitUnpopulated)
					assert.Truef(t, proto.Equal(in, out), "JSON should keep the fees with EmitUnpopulated %t", emitUnpopulated)
				})
			}
		})
	}
}

// TestGetOrderFees follows #2456's lookups through GetOrder, which stores each lookup: the response carries both
// currencies once the second is reported and keeps them when a lookup omits fees, each fill keeps its own fees, and
// GetManagedOrders returns what was stored
func TestGetOrderFees(t *testing.T) { //nolint:tparallel // top-level parallel is safe; each step's lookup updates the order the step before stored
	t.Parallel()
	s, exch := setupFeesExchange(t)
	pair := &gctrpc.CurrencyPair{Delimiter: "-", Base: "BTC", Quote: "USDT"}
	fill := order.TradeHistory{TID: "1", Price: 1000, Amount: 0.2}
	fill.SetFees(newTestFees(t, order.FeeAmount{Currency: currency.USDT, Amount: 0.2}))
	fillFees := &gctrpc.Fees{Amounts: []*gctrpc.FeeAmount{{Currency: "USDT", Amount: 0.2}}}
	twoCurrencies := &gctrpc.Fees{Amounts: []*gctrpc.FeeAmount{{Currency: "BTC", Amount: 0.001}, {Currency: "USDT", Amount: 0.2}}}
	ctx := t.Context()
	// Each step's lookup updates the order the step before stored, so the steps run in order
	for _, step := range []struct {
		name   string
		fees   order.Fees
		fee    float64
		exp    *gctrpc.Fees
		expFee float64
	}{
		{
			name:   "one currency",
			fees:   newTestFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.001}),
			exp:    &gctrpc.Fees{Amounts: []*gctrpc.FeeAmount{{Currency: "BTC", Amount: 0.001}}},
			expFee: 0.001,
		},
		{
			name: "two currencies",
			fees: newTestFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.001}, order.FeeAmount{Currency: currency.USDT, Amount: 0.2}),
			exp:  twoCurrencies,
		},
		{name: "a single fee without fees", fee: 0.3, exp: twoCurrencies},
	} {
		t.Run(step.name, func(t *testing.T) {
			exch.orderInfo = &order.Detail{
				Exchange:  exch.GetName(),
				OrderID:   "1",
				Pair:      currency.NewBTCUSDT(),
				AssetType: asset.Spot,
				Status:    order.PartiallyFilled,
				Fee:       step.fee,
				Trades:    []order.TradeHistory{fill},
			}
			exch.orderInfo.SetFees(step.fees)
			resp, err := s.GetOrder(ctx, &gctrpc.GetOrderRequest{Exchange: exch.GetName(), OrderId: "1", Pair: pair, Asset: asset.Spot.String()})
			require.NoErrorf(t, err, "GetOrder must not error for %s", step.name)
			assert.Equalf(t, step.exp, resp.Fees, "GetOrder should return the order's fees for %s", step.name)
			assert.Equalf(t, step.expFee, resp.Fee, "GetOrder should return the order's single fee for %s", step.name)
			require.Lenf(t, resp.Trades, 1, "GetOrder must return the fill for %s", step.name)
			assert.Equalf(t, fillFees, resp.Trades[0].Fees, "GetOrder should return the fill's own fees for %s", step.name)
		})
	}

	resp, err := s.GetManagedOrders(t.Context(), &gctrpc.GetOrdersRequest{Exchange: exch.GetName(), AssetType: asset.Spot.String(), Pair: pair})
	require.NoError(t, err, "GetManagedOrders must not error")
	require.Len(t, resp.Orders, 1, "GetManagedOrders must return the stored order")
	assert.Equal(t, twoCurrencies, resp.Orders[0].Fees, "GetManagedOrders should return the stored fees")
	assert.Zero(t, resp.Orders[0].Fee, "GetManagedOrders should not return a single fee for fees in two currencies")
	require.Len(t, resp.Orders[0].Trades, 1, "GetManagedOrders must return the stored fill")
	assert.Equal(t, fillFees, resp.Orders[0].Trades[0].Fees, "GetManagedOrders should return the fill's own fees")
}

func TestSubmitOrderFees(t *testing.T) {
	t.Parallel()
	s, exch := setupFeesExchange(t)
	bnb := currency.NewCode("BNB")
	fill := order.TradeHistory{TID: "1", Price: 1000, Amount: 1}
	fill.SetFees(newTestFees(t, order.FeeAmount{Currency: bnb, Amount: 0.0001}))
	exch.submitted = &order.SubmitResponse{
		Exchange:  exch.GetName(),
		OrderID:   "1",
		Pair:      currency.NewBTCUSDT(),
		AssetType: asset.Spot,
		Side:      order.Buy,
		Type:      order.Limit,
		Price:     1000,
		Amount:    1,
		Status:    order.Filled,
		Trades:    []order.TradeHistory{fill},
	}
	exch.submitted.SetFees(newTestFees(t, order.FeeAmount{Currency: bnb, Amount: 0.0001}, order.FeeAmount{Currency: currency.USDT, Amount: 0.2}))
	resp, err := s.SubmitOrder(t.Context(), &gctrpc.SubmitOrderRequest{
		Exchange:  exch.GetName(),
		Pair:      &gctrpc.CurrencyPair{Delimiter: "-", Base: "BTC", Quote: "USDT"},
		Side:      order.Buy.String(),
		OrderType: order.Limit.String(),
		Amount:    1,
		Price:     1000,
		AssetType: asset.Spot.String(),
	})
	require.NoError(t, err, "SubmitOrder must not error")
	exp := &gctrpc.Fees{Amounts: []*gctrpc.FeeAmount{{Currency: "BNB", Amount: 0.0001}, {Currency: "USDT", Amount: 0.2}}}
	assert.Equal(t, exp, resp.Fees, "SubmitOrder should return the order's fees")
	require.Len(t, resp.Trades, 1, "SubmitOrder must return the fill")
	assert.Equal(t, &gctrpc.Fees{Amounts: []*gctrpc.FeeAmount{{Currency: "BNB", Amount: 0.0001}}}, resp.Trades[0].Fees, "SubmitOrder should return the fill's own fees")
	assert.Equal(t, 0.0001, resp.Trades[0].Fee, "SubmitOrder should return the fill's single fee")
	assert.Equal(t, "BNB", resp.Trades[0].FeeAsset, "SubmitOrder should return the fill's single fee asset")

	stored, err := s.OrderManager.GetByExchangeAndID(exch.GetName(), "1")
	require.NoError(t, err, "GetByExchangeAndID must not error")
	assert.Equal(t, exch.submitted.Fees, stored.Fees, "the stored order should keep the submission's fees")
}

// newBTCUSDTSpotExchange returns a Binance exchange from em that trades BTCUSDT spot, set up without API calls
func newBTCUSDTSpotExchange(t *testing.T, em *ExchangeManager) exchange.IBotExchange {
	t.Helper()
	e, err := em.NewExchangeByName("Binance")
	require.NoError(t, err, "NewExchangeByName must not error")
	e.SetDefaults()
	e.GetBase().CurrencyPairs.Pairs = map[asset.Item]*currency.PairStore{
		asset.Spot: {
			AssetEnabled:  true,
			Available:     currency.Pairs{currency.NewBTCUSDT()},
			Enabled:       currency.Pairs{currency.NewBTCUSDT()},
			ConfigFormat:  &currency.PairFormat{Uppercase: true},
			RequestFormat: &currency.PairFormat{Uppercase: true},
		},
	}
	return e
}

// batchCancelExchange returns a programmed batch cancellation response and error, and records the cancellations it
// receives
type batchCancelExchange struct {
	exchange.IBotExchange
	response  *order.CancelBatchResponse
	err       error
	cancelled []order.Cancel
}

func (b *batchCancelExchange) CancelBatchOrders(_ context.Context, o []order.Cancel) (*order.CancelBatchResponse, error) {
	b.cancelled = o
	return b.response, b.err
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

	t.Run("refuses invalid requests and relays the exchange's response for every order sent", func(t *testing.T) {
		t.Parallel()
		em := NewExchangeManager()
		exch := &batchCancelExchange{IBotExchange: newBTCUSDTSpotExchange(t, em)}
		require.NoError(t, em.Add(exch), "Add must not error")
		s := &RPCServer{Engine: &Engine{ExchangeManager: em}}

		pair := &gctrpc.CurrencyPair{Delimiter: "-", Base: currency.BTC.String(), Quote: currency.USDT.String()}
		ethUSDT := &gctrpc.CurrencyPair{Delimiter: "-", Base: currency.ETH.String(), Quote: currency.USDT.String()}
		ctx := t.Context()
		// Cases share the RPC server and exchange, and CancelBatchOrders is called again after them, so they run in order
		for _, tc := range []struct {
			name string
			req  *gctrpc.CancelBatchOrdersRequest
			err  error
		}{
			{name: "no pair", req: &gctrpc.CancelBatchOrdersRequest{Exchange: exch.GetName(), OrdersId: "1", AssetType: "spot", Side: "BUY"}, err: errCurrencyPairUnset},
			{name: "an unknown asset", req: &gctrpc.CancelBatchOrdersRequest{Exchange: exch.GetName(), OrdersId: "1", Pair: pair, AssetType: "bogus", Side: "BUY"}, err: asset.ErrNotSupported},
			{name: "an exchange that is not loaded", req: &gctrpc.CancelBatchOrdersRequest{Exchange: "unknown", OrdersId: "1", Pair: pair, AssetType: "spot", Side: "BUY"}, err: ErrExchangeNotFound},
			{name: "a pair the exchange does not list", req: &gctrpc.CancelBatchOrdersRequest{Exchange: exch.GetName(), OrdersId: "1", Pair: ethUSDT, AssetType: "spot", Side: "BUY"}, err: errCurrencyPairInvalid},
			{name: "an unknown side", req: &gctrpc.CancelBatchOrdersRequest{Exchange: exch.GetName(), OrdersId: "1", Pair: pair, AssetType: "spot", Side: "SIDEWAYS"}, err: order.ErrSideIsInvalid},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp, err := s.CancelBatchOrders(ctx, tc.req)
				assert.ErrorIsf(t, err, tc.err, "CancelBatchOrders should reject %s", tc.name)
				assert.Nilf(t, resp, "CancelBatchOrders should not respond to %s", tc.name)
			})
		}
		assert.Nil(t, exch.cancelled, "CancelBatchOrders should not send a rejected request to the exchange")

		btcUSDT := currency.NewPairWithDelimiter(currency.BTC.String(), currency.USDT.String(), "-")
		cancels := []order.Cancel{
			{AccountID: "main", OrderID: "1", Side: order.Buy, Pair: btcUSDT, AssetType: asset.Spot},
			{AccountID: "main", OrderID: "2", Side: order.Buy, Pair: btcUSDT, AssetType: asset.Spot},
			{AccountID: "main", OrderID: "3", Side: order.Buy, Pair: btcUSDT, AssetType: asset.Spot},
		}
		// Cases program the one exchange in turn, so they run in order
		for _, tc := range []struct {
			name     string
			response *order.CancelBatchResponse
			err      error
			exp      *gctrpc.CancelBatchOrdersResponse
		}{
			{
				name:     "statuses the exchange reports",
				response: &order.CancelBatchResponse{Status: map[string]string{"1": order.Cancelled.String(), "2": "Order does not exist."}},
				exp:      &gctrpc.CancelBatchOrdersResponse{Orders: []*gctrpc.Orders{{Exchange: exch.GetName(), OrderStatus: map[string]string{"1": order.Cancelled.String(), "2": "Order does not exist.", "3": order.UnknownStatus.String()}}}},
			},
			{
				// Kraken cancels a batch without reporting each order's status
				name: "no statuses from an exchange that accepted the batch",
				exp:  &gctrpc.CancelBatchOrdersResponse{Orders: []*gctrpc.Orders{{Exchange: exch.GetName(), OrderStatus: map[string]string{"1": order.Cancelled.String(), "2": order.Cancelled.String(), "3": order.Cancelled.String()}}}},
			},
			{
				name:     "an exchange that reports no order's status",
				response: &order.CancelBatchResponse{Status: map[string]string{}},
				exp:      &gctrpc.CancelBatchOrdersResponse{Orders: []*gctrpc.Orders{{Exchange: exch.GetName(), OrderStatus: map[string]string{"1": order.UnknownStatus.String(), "2": order.UnknownStatus.String(), "3": order.UnknownStatus.String()}}}},
			},
			{
				name:     "an exchange response without statuses",
				response: &order.CancelBatchResponse{},
				exp:      &gctrpc.CancelBatchOrdersResponse{Orders: []*gctrpc.Orders{{Exchange: exch.GetName(), OrderStatus: map[string]string{"1": order.UnknownStatus.String(), "2": order.UnknownStatus.String(), "3": order.UnknownStatus.String()}}}},
			},
			{
				name:     "an exchange error",
				response: &order.CancelBatchResponse{Status: map[string]string{"1": order.Cancelled.String()}},
				err:      errExpectedTestError,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				exch.response, exch.err, exch.cancelled = tc.response, tc.err, nil
				resp, err := s.CancelBatchOrders(ctx, &gctrpc.CancelBatchOrdersRequest{Exchange: exch.GetName(), AccountId: "main", OrdersId: "1,2,3", Pair: pair, AssetType: "spot", Side: "BUY"})
				assert.ErrorIsf(t, err, tc.err, "CancelBatchOrders should return the error for %s", tc.name)
				assert.Equalf(t, tc.exp, resp, "CancelBatchOrders should return the response for %s", tc.name)
				assert.Equalf(t, cancels, exch.cancelled, "CancelBatchOrders should send every requested order to the exchange for %s", tc.name)
			})
		}
	})

	t.Run("missing pair", func(t *testing.T) {
		t.Parallel()
		_, err := (&RPCServer{}).CancelBatchOrders(t.Context(), &gctrpc.CancelBatchOrdersRequest{})
		assert.ErrorIs(t, err, errCurrencyPairUnset, "CancelBatchOrders should reject a request without a pair")
	})
}

func TestGetOrderbook(t *testing.T) {
	t.Parallel()
	t.Run("nanosecond timestamp", func(t *testing.T) {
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
	})

	_, err := (&RPCServer{}).GetOrderbook(t.Context(), &gctrpc.GetOrderbookRequest{})
	assert.ErrorIs(t, err, errCurrencyPairUnset, "GetOrderbook should reject a request without a pair")
}

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := (&RPCServer{}).ModifyOrder(t.Context(), &gctrpc.ModifyOrderRequest{})
	assert.ErrorIs(t, err, errCurrencyPairUnset, "ModifyOrder should reject a request without a pair")
}

func TestAddEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		request *gctrpc.AddEventRequest
		wantErr error
	}{
		{name: "missing condition parameters", request: &gctrpc.AddEventRequest{}, wantErr: errInvalidArguments},
		{name: "missing pair", request: &gctrpc.AddEventRequest{ConditionParams: &gctrpc.ConditionParams{}}, wantErr: errCurrencyPairUnset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := (&RPCServer{}).AddEvent(t.Context(), tc.request)
			assert.ErrorIs(t, err, tc.wantErr, "AddEvent should return the expected error")
		})
	}
}

type fakeServerStream[T any] struct {
	grpc.ServerStream
	context func() context.Context
	sent    chan struct{}
	mu      sync.Mutex
	sends   []*T
}

func (f *fakeServerStream[T]) Context() context.Context { return f.context() }

func (f *fakeServerStream[T]) Send(m *T) error {
	f.mu.Lock()
	f.sends = append(f.sends, m)
	f.mu.Unlock()
	select {
	case f.sent <- struct{}{}:
	default:
	}
	return f.context().Err()
}

// responses returns every response passed to Send so far, including any whose send failed
func (f *fakeServerStream[T]) responses() []*T {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sends)
}

// newStreamTestServer returns a server whose exchange has a ticker and an orderbook for the returned pair, with the
// global dispatcher running
func newStreamTestServer(t *testing.T) (s *RPCServer, exchangeName string, pair *gctrpc.CurrencyPair) {
	t.Helper()
	// Stopped again at cleanup, as TestSetSubsystem starts the dispatcher itself
	if !dispatch.IsRunning() {
		require.NoError(t, dispatch.Start(dispatch.DefaultMaxWorkers, dispatch.DefaultJobsLimit), "Start must not error")
		t.Cleanup(func() { assert.NoError(t, dispatch.Stop(), "Stop should not error") })
	}
	s, exchangeName, pair = newOrderbookTestServer(t)
	process, _ := tickerProcessor(exchangeName)
	require.NoError(t, process(), "ProcessTicker must not error")
	return s, exchangeName, pair
}

// tickerProcessor returns a func that processes a BTCUSD spot ticker for the exchange, its last price one higher on
// each call, and a func reporting whether a last price has been processed
func tickerProcessor(exchangeName string) (process func() error, processed func(last float64) bool) {
	var last float64
	seen := make(map[float64]bool)
	process = func() error {
		last++
		seen[last] = true
		return ticker.ProcessTicker(&ticker.Price{ExchangeName: exchangeName, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Last: last, LastUpdated: time.Now()})
	}
	return process, func(last float64) bool { return seen[last] }
}

// bookProcessor returns a func that processes a BTCUSD spot orderbook for the exchange with a bid at 1 and an ask at 2
func bookProcessor(exchangeName string) func() error {
	return func() error {
		return (&orderbook.Book{
			Exchange: exchangeName,
			Pair:     currency.NewBTCUSD(),
			Asset:    asset.Spot,
			Bids:     orderbook.Levels{{Price: 1, Amount: 1}},
			Asks:     orderbook.Levels{{Price: 2, Amount: 1}},
		}).Process()
	}
}

// requireTestTickers requires each response to carry tickerProcessor's pair and a last price it processed, and no two
// responses to carry the same last price, as the stream sends each update it receives once
func requireTestTickers(t *testing.T, responses []*gctrpc.TickerResponse, processed func(last float64) bool) {
	t.Helper()
	require.GreaterOrEqual(t, len(responses), 2, "stream must have sent two tickers")
	seen := make(map[float64]bool, len(responses))
	for _, resp := range responses {
		require.NotNil(t, resp, "stream must not send a nil ticker")
		require.NotNil(t, resp.Pair, "ticker must have a pair")
		assert.Equal(t, "BTC", resp.Pair.Base, "ticker should have the published pair's base")
		assert.Equal(t, "USD", resp.Pair.Quote, "ticker should have the published pair's quote")
		assert.Truef(t, processed(resp.Last), "ticker last price %v should be one that was processed", resp.Last)
		assert.Falsef(t, seen[resp.Last], "ticker with last price %v should be sent once", resp.Last)
		seen[resp.Last] = true
	}
}

// requireTestBook requires resp to carry the orderbook bookProcessor processes
func requireTestBook(t *testing.T, resp *gctrpc.OrderbookResponse) {
	t.Helper()
	require.NotNil(t, resp, "stream must have sent an orderbook")
	assert.Empty(t, resp.Error, "orderbook should have no error")
	require.NotNil(t, resp.Pair, "orderbook must have a pair")
	assert.Equal(t, "BTC", resp.Pair.Base, "orderbook should have the published pair's base")
	assert.Equal(t, "USD", resp.Pair.Quote, "orderbook should have the published pair's quote")
	assert.Equal(t, asset.Spot.String(), resp.AssetType, "orderbook should have the published asset")
	require.Len(t, resp.Bids, 1, "orderbook must have the published bid")
	assert.Equal(t, 1.0, resp.Bids[0].Price, "orderbook should have the published bid price")
	assert.Equal(t, 1.0, resp.Bids[0].Amount, "orderbook should have the published bid amount")
	require.Len(t, resp.Asks, 1, "orderbook must have the published ask")
	assert.Equal(t, 2.0, resp.Asks[0].Price, "orderbook should have the published ask price")
	assert.Equal(t, 1.0, resp.Asks[0].Amount, "orderbook should have the published ask amount")
}

// newOrderbookTestServer returns a server whose exchange has a BTCUSD orderbook with a bid at 1 and an ask at 2
func newOrderbookTestServer(t *testing.T) (s *RPCServer, exchangeName string, pair *gctrpc.CurrencyPair) {
	t.Helper()
	em := NewExchangeManager()
	cp := currency.NewBTCUSD()
	b := newFakeExchange(t, em, map[asset.Item]currency.Pairs{asset.Spot: {cp}})
	require.NoError(t, bookProcessor(b.Name)(), "Process must not error")
	return &RPCServer{Engine: &Engine{Config: &config.Config{}, ExchangeManager: em}}, b.Name, &gctrpc.CurrencyPair{Base: cp.Base.String(), Quote: cp.Quote.String()}
}

// requireStreamStopsOnCancel runs a stream handler, cancels its client once ready fires, and requires it to return
func requireStreamStopsOnCancel(t *testing.T, ready <-chan struct{}, cancel context.CancelFunc, run func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	if ready != nil {
		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "stream must send its first message")
		}
	}
	cancel()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled, "stream should return the context's error once the client has gone away")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "stream must return once the client's context is cancelled")
	}
}

// publishUntilSent publishes until the stream has sent a response that match accepts, among those after the first
// skip, and returns it; done receives the stream handler's result
func publishUntilSent[T any](t *testing.T, stream *fakeServerStream[T], done <-chan error, skip int, publish func() error, match func(*T) bool) *T {
	t.Helper()
	// Published repeatedly, as an update published before the handler subscribes can miss it
	republish := time.NewTicker(10 * time.Millisecond)
	defer republish.Stop()
	deadline := time.After(5 * time.Second)
	for {
		for _, resp := range stream.responses()[skip:] {
			if match(resp) {
				return resp
			}
		}
		require.NoError(t, publish(), "publish must not error")
		select {
		case <-stream.sent:
		case err := <-done:
			require.FailNowf(t, "stream must send the published update", "stream must not return first: %v", err)
		case <-deadline:
			require.FailNow(t, "stream must send the published update")
		case <-republish.C:
		}
	}
}

// requireStreamSendsUntilDispatcherStops runs a stream handler and publishes until it has sent two responses, then
// stops the global dispatcher and requires the handler to return dispatch.ErrPipeClosed
func requireStreamSendsUntilDispatcherStops[T any](t *testing.T, stream *fakeServerStream[T], publish, run func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	anyResponse := func(*T) bool { return true }
	publishUntilSent(t, stream, done, 0, publish, anyResponse)
	publishUntilSent(t, stream, done, 1, publish, anyResponse)
	t.Cleanup(func() {
		if !dispatch.IsRunning() {
			assert.NoError(t, dispatch.Start(dispatch.DefaultMaxWorkers, dispatch.DefaultJobsLimit), "Start should not error")
		}
	})
	require.NoError(t, dispatch.Stop(), "Stop must not error")
	select {
	case err := <-done:
		assert.ErrorIs(t, err, dispatch.ErrPipeClosed, "stream should return dispatch.ErrPipeClosed once the dispatcher stops")
		assert.Same(t, dispatch.ErrPipeClosed, err, "stream should return dispatch.ErrPipeClosed itself")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "stream must return once the dispatcher stops")
	}
}

// Not parallel: newStreamTestServer starts the global dispatcher if it is stopped, and stops it again at cleanup
func TestGetOrderbookStream(t *testing.T) {
	err := (&RPCServer{}).GetOrderbookStream(&gctrpc.GetOrderbookStreamRequest{}, nil)
	assert.ErrorIs(t, err, errCurrencyPairUnset, "GetOrderbookStream should reject a request without a pair")

	t.Run("timestamps", testOrderbookStreamTimestamps)

	t.Run("stops when the client goes away", func(t *testing.T) {
		s, name, pair := newStreamTestServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		stream := &fakeServerStream[gctrpc.OrderbookResponse]{context: func() context.Context { return ctx }, sent: make(chan struct{}, 1)}
		requireStreamStopsOnCancel(t, stream.sent, cancel, func() error {
			return s.GetOrderbookStream(&gctrpc.GetOrderbookStreamRequest{Exchange: name, AssetType: asset.Spot.String(), Pair: pair}, stream)
		})
	})
}

// Not parallel: the stream subscribes to the global dispatcher, which a subtest stops and restarts
func TestGetExchangeOrderbookStream(t *testing.T) {
	err := (&RPCServer{}).GetExchangeOrderbookStream(&gctrpc.GetExchangeOrderbookStreamRequest{}, nil)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet, "GetExchangeOrderbookStream should reject a request without an exchange")

	t.Run("timestamps", testExchangeOrderbookStreamTimestamps)

	t.Run("stops when the client goes away", func(t *testing.T) {
		s, name, _ := newStreamTestServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		stream := &fakeServerStream[gctrpc.OrderbookResponse]{context: func() context.Context { return ctx }, sent: make(chan struct{}, 1)}
		requireStreamStopsOnCancel(t, nil, cancel, func() error {
			return s.GetExchangeOrderbookStream(&gctrpc.GetExchangeOrderbookStreamRequest{Exchange: name}, stream)
		})
	})

	t.Run("sends updates until the dispatcher stops", func(t *testing.T) {
		s, name, _ := newStreamTestServer(t)
		stream := &fakeServerStream[gctrpc.OrderbookResponse]{context: t.Context, sent: make(chan struct{}, 1)}
		requireStreamSendsUntilDispatcherStops(t, stream, bookProcessor(name), func() error {
			return s.GetExchangeOrderbookStream(&gctrpc.GetExchangeOrderbookStreamRequest{Exchange: name}, stream)
		})
		for _, resp := range stream.responses() {
			requireTestBook(t, resp)
		}
	})

	t.Run("sends an error for an invalid book, then the next valid book", func(t *testing.T) {
		s, name, _ := newStreamTestServer(t)
		depth, err := orderbook.GetDepth(name, currency.NewBTCUSD(), asset.Spot)
		require.NoError(t, err, "GetDepth must not error")
		ctx, cancel := context.WithCancel(t.Context())
		stream := &fakeServerStream[gctrpc.OrderbookResponse]{context: func() context.Context { return ctx }, sent: make(chan struct{}, 1)}
		done := make(chan error, 1)
		go func() {
			done <- s.GetExchangeOrderbookStream(&gctrpc.GetExchangeOrderbookStreamRequest{Exchange: name}, stream)
		}()
		var invalidErr error
		invalidate := func() error {
			invalidErr = depth.Invalidate(errors.New("test invalidation"))
			require.ErrorIs(t, invalidErr, orderbook.ErrOrderbookInvalid, "Invalidate must return the invalid book error")
			depth.Publish()
			return nil
		}
		resp := publishUntilSent(t, stream, done, 0, invalidate, func(r *gctrpc.OrderbookResponse) bool { return r.Error != "" })
		assert.Equal(t, invalidErr.Error(), resp.Error, "stream should send the invalid book's error")
		assert.Nil(t, resp.Pair, "stream should send no pair for an invalid book")
		assert.Empty(t, resp.Bids, "stream should send no bids for an invalid book")
		assert.Empty(t, resp.Asks, "stream should send no asks for an invalid book")

		// Processed once, as the handler has subscribed by now
		resp = publishUntilSent(t, stream, done, len(stream.responses()), sync.OnceValue(bookProcessor(name)), func(r *gctrpc.OrderbookResponse) bool { return r.Error == "" })
		requireTestBook(t, resp)
		cancel()
		select {
		case err := <-done:
			assert.ErrorIs(t, err, context.Canceled, "stream should return the context's error once the client has gone away")
		case <-time.After(5 * time.Second):
			require.FailNow(t, "stream must return once the client's context is cancelled")
		}
	})
}

// Not parallel: the stream subscribes to the global dispatcher, which a subtest stops and restarts
func TestGetTickerStream(t *testing.T) {
	err := (&RPCServer{}).GetTickerStream(&gctrpc.GetTickerStreamRequest{}, nil)
	assert.ErrorIs(t, err, errCurrencyPairUnset, "GetTickerStream should reject a request without a pair")

	t.Run("missing asset type", func(t *testing.T) {
		s, name, pair := newStreamTestServer(t)
		err := s.GetTickerStream(&gctrpc.GetTickerStreamRequest{Exchange: name, Pair: pair}, nil)
		assert.ErrorIs(t, err, errAssetTypeUnset, "GetTickerStream should reject a request without an asset type")
	})

	t.Run("stops when the client goes away", func(t *testing.T) {
		s, name, pair := newStreamTestServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		stream := &fakeServerStream[gctrpc.TickerResponse]{context: func() context.Context { return ctx }, sent: make(chan struct{}, 1)}
		requireStreamStopsOnCancel(t, nil, cancel, func() error {
			return s.GetTickerStream(&gctrpc.GetTickerStreamRequest{Exchange: name, AssetType: asset.Spot.String(), Pair: pair}, stream)
		})
	})

	t.Run("sends updates until the dispatcher stops", func(t *testing.T) {
		s, name, pair := newStreamTestServer(t)
		stream := &fakeServerStream[gctrpc.TickerResponse]{context: t.Context, sent: make(chan struct{}, 1)}
		process, processed := tickerProcessor(name)
		requireStreamSendsUntilDispatcherStops(t, stream, process, func() error {
			return s.GetTickerStream(&gctrpc.GetTickerStreamRequest{Exchange: name, AssetType: asset.Spot.String(), Pair: pair}, stream)
		})
		requireTestTickers(t, stream.responses(), processed)
	})
}

// Not parallel: the stream subscribes to the global dispatcher, which a subtest stops and restarts
func TestGetExchangeTickerStream(t *testing.T) {
	err := (&RPCServer{}).GetExchangeTickerStream(&gctrpc.GetExchangeTickerStreamRequest{}, nil)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet, "GetExchangeTickerStream should reject a request without an exchange")

	t.Run("stops when the client goes away", func(t *testing.T) {
		s, name, _ := newStreamTestServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		stream := &fakeServerStream[gctrpc.TickerResponse]{context: func() context.Context { return ctx }, sent: make(chan struct{}, 1)}
		requireStreamStopsOnCancel(t, nil, cancel, func() error {
			return s.GetExchangeTickerStream(&gctrpc.GetExchangeTickerStreamRequest{Exchange: name}, stream)
		})
	})

	t.Run("sends updates until the dispatcher stops", func(t *testing.T) {
		s, name, _ := newStreamTestServer(t)
		stream := &fakeServerStream[gctrpc.TickerResponse]{context: t.Context, sent: make(chan struct{}, 1)}
		process, processed := tickerProcessor(name)
		requireStreamSendsUntilDispatcherStops(t, stream, process, func() error {
			return s.GetExchangeTickerStream(&gctrpc.GetExchangeTickerStreamRequest{Exchange: name}, stream)
		})
		requireTestTickers(t, stream.responses(), processed)
	})
}

func TestGetForexProviders(t *testing.T) {
	t.Parallel()

	t.Run("no providers", func(t *testing.T) {
		t.Parallel()
		_, err := (&RPCServer{Engine: &Engine{Config: &config.Config{}}}).GetForexProviders(t.Context(), &gctrpc.GetForexProvidersRequest{})
		assert.Error(t, err, "GetForexProviders should error without providers")
	})

	t.Run("API keys are not returned", func(t *testing.T) {
		t.Parallel()
		cfg := &config.Config{}
		cfg.Currency.ForexProviders = []currency.FXSettings{{Name: "ExchangeRateHost", Enabled: true, APIKey: "provider-api-key", APIKeyLvl: 1, PrimaryProvider: true}}
		resp, err := (&RPCServer{Engine: &Engine{Config: cfg}}).GetForexProviders(t.Context(), &gctrpc.GetForexProvidersRequest{})
		require.NoError(t, err, "GetForexProviders must not error")
		require.Len(t, resp.ForexProviders, 1, "GetForexProviders must return the configured provider")
		assert.Empty(t, resp.ForexProviders[0].ApiKey, "GetForexProviders should not return the API key")
		assert.Equal(t, "ExchangeRateHost", resp.ForexProviders[0].Name, "GetForexProviders should return the provider name")
		assert.Equal(t, int64(1), resp.ForexProviders[0].ApiKeyLevel, "GetForexProviders should return the API key level")
	})
}

// newFakeExchange adds an exchange with a unique name and the given enabled pairs to em
func newFakeExchange(t *testing.T, em *ExchangeManager, pairs map[asset.Item]currency.Pairs) *exchange.Base {
	t.Helper()
	exch := buildFakeExchange(t, em, pairs)
	require.NoError(t, em.Add(exch), "Add must not error")
	return exch.GetBase()
}

// buildFakeExchange returns an exchange with a unique name and the given enabled pairs, without adding it to em
func buildFakeExchange(t *testing.T, em *ExchangeManager, pairs map[asset.Item]currency.Pairs) exchange.IBotExchange {
	t.Helper()
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err, "NewExchangeByName must not error")
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = newUniqueFakeExchangeName()
	b.Enabled = true
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore, len(pairs))
	for a, p := range pairs {
		b.CurrencyPairs.Pairs[a] = &currency.PairStore{
			AssetEnabled:  true,
			Available:     p,
			Enabled:       p,
			ConfigFormat:  &currency.PairFormat{Uppercase: true},
			RequestFormat: &currency.PairFormat{Uppercase: true},
		}
	}
	return exch
}

func TestGetOrderbooks(t *testing.T) {
	t.Parallel()
	t.Run("nanosecond timestamp per exchange", func(t *testing.T) {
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
	})

	em := NewExchangeManager()
	want := make(map[string]currency.Pair)
	for _, pair := range []currency.Pair{currency.NewBTCUSD(), currency.NewBTCUSDT()} {
		b := newFakeExchange(t, em, map[asset.Item]currency.Pairs{asset.Spot: {pair}})
		book := &orderbook.Book{
			Exchange: b.Name,
			Pair:     pair,
			Asset:    asset.Spot,
			Bids:     orderbook.Levels{{Price: 1, Amount: 1}},
			Asks:     orderbook.Levels{{Price: 2, Amount: 1}},
		}
		require.NoError(t, book.Process(), "Process must not error")
		want[b.Name] = pair
	}
	s := &RPCServer{Engine: &Engine{Config: &config.Config{}, ExchangeManager: em}}
	resp, err := s.GetOrderbooks(t.Context(), &gctrpc.GetOrderbooksRequest{})
	require.NoError(t, err, "GetOrderbooks must not error")
	require.Len(t, resp.Orderbooks, len(want), "GetOrderbooks must return an entry per exchange")
	for _, exchangeBooks := range resp.Orderbooks {
		require.Lenf(t, exchangeBooks.Orderbooks, 1, "%s must list only its own orderbook", exchangeBooks.Exchange)
		pair := want[exchangeBooks.Exchange]
		assert.Equal(t, pair.Base.String(), exchangeBooks.Orderbooks[0].Pair.Base, "orderbook base should match the exchange's pair")
		assert.Equal(t, pair.Quote.String(), exchangeBooks.Orderbooks[0].Pair.Quote, "orderbook quote should match the exchange's pair")
	}
}

func TestWithdrawalEventByID(t *testing.T) {
	t.Parallel()
	withdrawManager, err := SetupWithdrawManager(NewExchangeManager(), nil, false)
	require.NoError(t, err, "SetupWithdrawManager must not error")
	cfg := &config.Config{}
	cfg.Database.Enabled = true
	s := &RPCServer{Engine: &Engine{Config: cfg, WithdrawManager: withdrawManager}}
	id := uuid.NewV4()
	withdraw.Cache.Add(id.String(), &withdraw.Response{
		ID:             id,
		Exchange:       withdraw.ExchangeResponse{Name: testExchange, ID: "venue-withdrawal-123", Status: "ok"},
		RequestDetails: withdraw.Request{Currency: currency.BTC, Type: withdraw.Crypto},
	})
	resp, err := s.WithdrawalEventByID(t.Context(), &gctrpc.WithdrawalEventByIDRequest{Id: id.String()})
	require.NoError(t, err, "WithdrawalEventByID must not error")
	assert.Equal(t, testExchange, resp.Event.Exchange.Name, "exchange name should be returned")
	assert.Equal(t, "venue-withdrawal-123", resp.Event.Exchange.Id, "exchange ID should be the venue's withdrawal ID")
}

func TestParseSingleEvents(t *testing.T) {
	t.Parallel()
	resp := parseSingleEvents(&withdraw.Response{
		ID:       uuid.NewV4(),
		Exchange: withdraw.ExchangeResponse{Name: testExchange, ID: "venue-withdrawal-123", Status: "ok"},
	})
	require.Len(t, resp.Event, 1, "parseSingleEvents must return the event")
	assert.Equal(t, testExchange, resp.Event[0].Exchange.Name, "exchange name should be returned")
	assert.Equal(t, "venue-withdrawal-123", resp.Event[0].Exchange.Id, "exchange ID should be the venue's withdrawal ID")
}

func TestBuildFuturePosition(t *testing.T) {
	t.Parallel()
	t.Run("trade timestamps", func(t *testing.T) {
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
	})
	t.Run("order amount differs from cost", func(t *testing.T) {
		t.Parallel()
		position := &futures.Position{Orders: []order.Detail{{Amount: 2, Cost: 52}}}
		response := new(RPCServer).buildFuturePosition(position, false, false, true, false)
		require.Len(t, response.GetOrders(), 1, "position must include its order")
		assert.Equal(t, 2.0, response.GetOrders()[0].GetAmount(), "order amount should retain its quantity")
		assert.Equal(t, 52.0, response.GetOrders()[0].GetCost(), "order cost should retain its separate value")
	})

	position := &futures.Position{
		Exchange: testExchange,
		Asset:    asset.Futures,
		Pair:     currency.NewBTCUSD(),
		Orders:   []order.Detail{{OrderID: "1", Pair: currency.NewBTCUSD(), Amount: 2, Cost: 200, Price: 100}},
	}
	resp := (&RPCServer{}).buildFuturePosition(position, false, false, true, false)
	require.Len(t, resp.Orders, 1, "buildFuturePosition must include the order")
	assert.Equal(t, 2.0, resp.Orders[0].Amount, "order amount should come from the order's amount")
	assert.Equal(t, 200.0, resp.Orders[0].Cost, "order cost should come from the order's cost")

	t.Run("fees", func(t *testing.T) {
		t.Parallel()
		fill := order.TradeHistory{TID: "1"}
		fill.SetFees(newTestFees(t, order.FeeAmount{Currency: currency.USDT, Amount: 0.1}))
		reported := order.Detail{OrderID: "1", Trades: []order.TradeHistory{fill}}
		reported.SetFees(newTestFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.001}, order.FeeAmount{Currency: currency.USDT, Amount: 0.1}))
		resp := new(RPCServer).buildFuturePosition(&futures.Position{Orders: []order.Detail{reported, {OrderID: "2"}}}, false, false, true, false)
		require.Len(t, resp.Orders, 2, "buildFuturePosition must return both orders")
		exp := &gctrpc.Fees{Amounts: []*gctrpc.FeeAmount{{Currency: "BTC", Amount: 0.001}, {Currency: "USDT", Amount: 0.1}}}
		assert.Equal(t, exp, resp.Orders[0].Fees, "buildFuturePosition should return the order's fees")
		require.Len(t, resp.Orders[0].Trades, 1, "buildFuturePosition must return the fill")
		assert.Equal(t, &gctrpc.Fees{Amounts: []*gctrpc.FeeAmount{{Currency: "USDT", Amount: 0.1}}}, resp.Orders[0].Trades[0].Fees, "buildFuturePosition should return the fill's own fees")
		assert.Nil(t, resp.Orders[1].Fees, "buildFuturePosition should leave fees that were not reported unset")
	})

	opened := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	fundedPosition := &futures.Position{
		Exchange:         "Binance",
		Asset:            asset.USDTMarginedFutures,
		Pair:             currency.NewPairWithDelimiter(currency.BTC.String(), currency.USDT.String(), "-"),
		Status:           order.Open,
		OpeningDate:      opened,
		OpeningDirection: order.Long,
		OpeningPrice:     decimal.NewFromInt(1000),
		OpeningSize:      decimal.NewFromInt(2),
		LatestDirection:  order.Long,
		LatestPrice:      decimal.NewFromInt(1100),
		LatestSize:       decimal.NewFromInt(2),
		UnrealisedPNL:    decimal.NewFromInt(200),
		RealisedPNL:      decimal.NewFromInt(150),
		Orders: []order.Detail{{
			Exchange:      "Binance",
			OrderID:       "1",
			ClientOrderID: "2",
			Pair:          currency.NewBTCUSDT(),
			AssetType:     asset.USDTMarginedFutures,
			Side:          order.Long,
			Type:          order.Limit,
			Status:        order.Filled,
			Price:         1000,
			Fee:           0.5,
			Date:          opened,
			LastUpdated:   opened.Add(time.Minute),
			Trades:        []order.TradeHistory{{TID: "3", Price: 1000, Amount: 2, Exchange: "Binance", Side: order.Long, Fee: 0.5, Total: 2000, Timestamp: opened.Add(time.Second)}},
		}},
		FundingRates: fundingrate.HistoricalRates{
			FundingRates: []fundingrate.Rate{
				{Time: opened.Add(8 * time.Hour), Rate: decimal.MustFromString("0.0001"), Payment: decimal.MustFromString("-0.2")},
				{Time: opened.Add(16 * time.Hour), Rate: decimal.MustFromString("0.0002"), Payment: decimal.MustFromString("-0.4")},
			},
			PredictedUpcomingRate: fundingrate.Rate{Time: opened.Add(24 * time.Hour), Rate: decimal.MustFromString("0.0003")},
		},
	}
	unpredicted := *fundedPosition
	unpredicted.FundingRates.PredictedUpcomingRate = fundingrate.Rate{}
	rates := []*gctrpc.FundingRate{
		{Date: "2026-10-01 08:00:00 UTC", Rate: "0.0001", Payment: "-0.2"},
		{Date: "2026-10-01 16:00:00 UTC", Rate: "0.0002", Payment: "-0.4"},
	}
	orders := []*gctrpc.OrderDetails{{
		Exchange:      "Binance",
		Id:            "1",
		ClientOrderId: "2",
		BaseCurrency:  "BTC",
		QuoteCurrency: "USDT",
		AssetType:     "usdtmarginedfutures",
		OrderSide:     "LONG",
		OrderType:     "LIMIT",
		CreationTime:  "2026-10-01 00:00:00 UTC",
		UpdateTime:    "2026-10-01 00:01:00 UTC",
		Status:        "FILLED",
		Price:         1000,
		Fee:           0.5,
		Trades:        []*gctrpc.TradeHistory{{CreationTime: &timestamppb.Timestamp{Seconds: 1790812801}, Id: "3", Price: 1000, Amount: 2, Exchange: "Binance", AssetType: "usdtmarginedfutures", OrderSide: "LONG", Fee: 0.5, Total: 2000}},
	}}
	for _, tc := range []struct {
		name            string
		position        *futures.Position
		fundingPayments bool
		fundingRates    bool
		orders          bool
		predictedRate   bool
		expFundingData  *gctrpc.FundingData
		expOrders       []*gctrpc.OrderDetails
	}{
		{name: "position only", position: fundedPosition},
		{name: "funding rates without funding payments", position: fundedPosition, fundingRates: true, predictedRate: true},
		{name: "funding payments", position: fundedPosition, fundingPayments: true, expFundingData: &gctrpc.FundingData{PaymentSum: "-0.6"}},
		{name: "funding rates", position: fundedPosition, fundingPayments: true, fundingRates: true, expFundingData: &gctrpc.FundingData{Rates: rates, PaymentSum: "-0.6"}},
		{
			name:            "predicted rate",
			position:        fundedPosition,
			fundingPayments: true,
			predictedRate:   true,
			expFundingData:  &gctrpc.FundingData{PaymentSum: "-0.6", UpcomingRate: &gctrpc.FundingRate{Date: "2026-10-02 00:00:00 UTC", Rate: "0.0003"}},
		},
		{name: "no predicted rate", position: &unpredicted, fundingPayments: true, predictedRate: true, expFundingData: &gctrpc.FundingData{PaymentSum: "-0.6"}},
		{name: "orders", position: fundedPosition, orders: true, expOrders: orders},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exp := &gctrpc.FuturePosition{
				Exchange:         "Binance",
				Asset:            "usdtmarginedfutures",
				Pair:             &gctrpc.CurrencyPair{Delimiter: "-", Base: "BTC", Quote: "USDT"},
				Status:           "OPEN",
				OpeningDate:      "2026-10-01 00:00:00 UTC",
				OpeningDirection: "LONG",
				OpeningPrice:     "1000",
				OpeningSize:      "2",
				CurrentDirection: "LONG",
				CurrentPrice:     "1100",
				CurrentSize:      "2",
				UnrealisedPnl:    "200",
				RealisedPnl:      "150",
				OrderCount:       1,
				FundingData:      tc.expFundingData,
				Orders:           tc.expOrders,
			}
			resp := new(RPCServer).buildFuturePosition(tc.position, tc.fundingPayments, tc.fundingRates, tc.orders, tc.predictedRate)
			assert.Equal(t, exp, resp, "buildFuturePosition should return the position with the requested details")
		})
	}
}

func TestGetExchangePairs(t *testing.T) {
	t.Parallel()
	pairs := currency.Pairs{currency.NewBTCUSD()}
	cfg := &config.Config{Exchanges: []config.Exchange{{
		Name: testExchange,
		CurrencyPairs: &currency.PairsManager{Pairs: map[asset.Item]*currency.PairStore{
			asset.Spot:    {AssetEnabled: true, Available: pairs, Enabled: pairs},
			asset.Options: {AssetEnabled: true, Available: pairs, Enabled: pairs},
		}},
	}}}
	s := &RPCServer{Engine: &Engine{Config: cfg}}
	// Serial, so the refusal runs before the parallel rows reuse s
	t.Run("asset the exchange lacks", func(t *testing.T) {
		_, err := s.GetExchangePairs(t.Context(), &gctrpc.GetExchangePairsRequest{Exchange: testExchange, Asset: "futures"})
		assert.ErrorIs(t, err, asset.ErrNotSupported, "GetExchangePairs should reject an asset the exchange lacks")
	})
	for _, tc := range []struct {
		name       string
		asset      string
		wantAssets []string
	}{
		{name: "all assets", wantAssets: []string{asset.Spot.String(), asset.Options.String()}},
		{name: "canonical asset name", asset: "options", wantAssets: []string{asset.Options.String()}},
		{name: "asset alias", asset: "option", wantAssets: []string{asset.Options.String()}},
		{name: "upper case asset", asset: "SPOT", wantAssets: []string{asset.Spot.String()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, err := s.GetExchangePairs(t.Context(), &gctrpc.GetExchangePairsRequest{Exchange: testExchange, Asset: tc.asset})
			require.NoError(t, err, "GetExchangePairs must not error")
			got := make([]string, 0, len(resp.SupportedAssets))
			for a := range resp.SupportedAssets {
				got = append(got, a)
			}
			assert.ElementsMatch(t, tc.wantAssets, got, "GetExchangePairs should return the requested assets")
		})
	}
}

func TestIsBuySide(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		side    string
		wantBuy bool
		wantErr error
	}{
		{side: "buy", wantBuy: true},
		{side: "BID", wantBuy: true},
		{side: "sell"},
		{side: "Ask"},
		{side: "", wantErr: order.ErrSideIsInvalid},
		{side: "byu", wantErr: order.ErrSideIsInvalid},
		{side: "long", wantErr: order.ErrSideIsInvalid},
	} {
		t.Run(tc.side, func(t *testing.T) {
			t.Parallel()
			buy, err := isBuySide(tc.side)
			require.ErrorIs(t, err, tc.wantErr, "isBuySide must return the expected error")
			assert.Equal(t, tc.wantBuy, buy, "isBuySide should report whether the side buys")
		})
	}
}

func TestSimulateOrder(t *testing.T) {
	t.Parallel()
	s, name, pair := newOrderbookTestServer(t)
	for _, tc := range []struct {
		name, side, wantStatus string
		wantErr                error
	}{
		{name: "buy", side: "buy", wantStatus: "Buying"},
		{name: "bid", side: "BID", wantStatus: "Buying"},
		{name: "sell", side: "sell", wantStatus: "Selling"},
		{name: "ask", side: "Ask", wantStatus: "Selling"},
		{name: "empty side", wantErr: order.ErrSideIsInvalid},
		{name: "long", side: "long", wantErr: order.ErrSideIsInvalid},
		{name: "short", side: "short", wantErr: order.ErrSideIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, err := s.SimulateOrder(t.Context(), &gctrpc.SimulateOrderRequest{Exchange: name, Pair: pair, Amount: 1, Side: tc.side})
			require.ErrorIs(t, err, tc.wantErr, "SimulateOrder must return the expected error")
			if tc.wantErr == nil {
				assert.Truef(t, strings.HasPrefix(resp.Status, tc.wantStatus), "SimulateOrder should simulate the requested side, status: %s", resp.Status)
			}
		})
	}
}

func TestWhaleBomb(t *testing.T) {
	t.Parallel()
	s, name, pair := newOrderbookTestServer(t)
	for _, tc := range []struct {
		name, side, wantStatus string
		priceTarget            float64
		wantErr                error
	}{
		{name: "buy", side: "buy", priceTarget: 2, wantStatus: "Buying"},
		{name: "bid", side: "BID", priceTarget: 2, wantStatus: "Buying"},
		{name: "sell", side: "sell", priceTarget: 1, wantStatus: "Selling"},
		{name: "ask", side: "Ask", priceTarget: 1, wantStatus: "Selling"},
		{name: "empty side", priceTarget: 1, wantErr: order.ErrSideIsInvalid},
		{name: "long", side: "long", priceTarget: 1, wantErr: order.ErrSideIsInvalid},
		{name: "short", side: "short", priceTarget: 1, wantErr: order.ErrSideIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, err := s.WhaleBomb(t.Context(), &gctrpc.WhaleBombRequest{Exchange: name, Pair: pair, AssetType: asset.Spot.String(), PriceTarget: tc.priceTarget, Side: tc.side})
			require.ErrorIs(t, err, tc.wantErr, "WhaleBomb must return the expected error")
			if tc.wantErr == nil {
				assert.Truef(t, strings.HasPrefix(resp.Status, tc.wantStatus), "WhaleBomb should simulate the requested side, status: %s", resp.Status)
			}
		})
	}
}

type orderInfoExchange struct {
	exchange.IBotExchange
	detail order.Detail
}

func (o *orderInfoExchange) GetOrderInfo(context.Context, string, currency.Pair, asset.Item) (*order.Detail, error) {
	detail := o.detail
	return &detail, nil
}

func TestCheckIntervalCount(t *testing.T) {
	t.Parallel()
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		startOffset time.Duration
		end         time.Time
		interval    time.Duration
		wantErr     error
		wantMessage string
	}{
		{name: "below the limit", end: start.Add(99 * time.Hour), interval: time.Hour},
		{name: "at the limit", end: start.Add(100 * time.Hour), interval: time.Hour},
		{name: "above the limit", end: start.Add(101 * time.Hour), interval: time.Hour, wantErr: errRangeTooLarge, wantMessage: "101 exceeds 100"},
		{name: "partial interval counts", end: start.Add(100*time.Hour + time.Minute), interval: time.Hour, wantErr: errRangeTooLarge, wantMessage: "101 exceeds 100"},
		{name: "sub-second range at the limit", end: start.Add(100 * time.Millisecond), interval: time.Millisecond},
		{name: "sub-second range above the limit", end: start.Add(101 * time.Millisecond), interval: time.Millisecond, wantErr: errRangeTooLarge},
		{name: "nanosecond interval within one second", end: start.Add(100 * time.Millisecond), interval: time.Nanosecond, wantErr: errRangeTooLarge},
		{name: "range crossing a second boundary", startOffset: 900 * time.Millisecond, end: start.Add(1100 * time.Millisecond), interval: 5 * time.Millisecond},
		{name: "fraction beyond whole seconds", end: start.Add(1500 * time.Millisecond), interval: 10 * time.Millisecond, wantErr: errRangeTooLarge},
		{name: "range longer than a duration can hold", end: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), interval: 10 * 365 * 24 * time.Hour, wantErr: errRangeTooLarge},
		{name: "long range within the limit", end: time.Date(2420, 1, 1, 0, 0, 0, 0, time.UTC), interval: 5 * 365 * 24 * time.Hour},
		{name: "unset interval", end: start.Add(1000 * time.Hour), wantErr: kline.ErrInvalidInterval, wantMessage: "interval: 0s"},
		{name: "negative interval", end: start.Add(1000 * time.Hour), interval: -time.Hour, wantErr: kline.ErrInvalidInterval, wantMessage: "interval: -1h0m0s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkIntervalCount(start.Add(tc.startOffset), tc.end, tc.interval, 100)
			require.ErrorIs(t, err, tc.wantErr, "checkIntervalCount must return the expected error")
			if tc.wantMessage != "" {
				assert.ErrorContains(t, err, tc.wantMessage, "checkIntervalCount should say what it rejects")
			}
		})
	}
}

func TestSetExchangePair(t *testing.T) {
	t.Parallel()
	btcusd, ltcusd := currency.NewBTCUSD(), currency.NewPair(currency.LTC, currency.USD)
	newServer := func(t *testing.T, runtimeAvailable currency.Pairs) (*RPCServer, *exchange.Base, *currency.PairsManager) {
		t.Helper()
		em := NewExchangeManager()
		b := newFakeExchange(t, em, map[asset.Item]currency.Pairs{asset.Spot: runtimeAvailable})
		b.CurrencyPairs.Pairs[asset.Spot].Enabled = currency.Pairs{btcusd}
		cfgPairs := &currency.PairsManager{Pairs: map[asset.Item]*currency.PairStore{asset.Spot: {
			AssetEnabled:  true,
			Available:     currency.Pairs{btcusd, ltcusd},
			Enabled:       currency.Pairs{btcusd},
			ConfigFormat:  &currency.PairFormat{Uppercase: true},
			RequestFormat: &currency.PairFormat{Uppercase: true},
		}}}
		cfg := &config.Config{Exchanges: []config.Exchange{{Name: b.Name, CurrencyPairs: cfgPairs}}}
		return &RPCServer{Engine: &Engine{Config: cfg, ExchangeManager: em}}, b, cfgPairs
	}
	request := func(name string, enable bool) *gctrpc.SetExchangePairRequest {
		return &gctrpc.SetExchangePairRequest{
			Exchange:  name,
			AssetType: asset.Spot.String(),
			Pairs:     []*gctrpc.CurrencyPair{{Base: ltcusd.Base.String(), Quote: ltcusd.Quote.String()}},
			Enable:    enable,
		}
	}

	t.Run("enable", func(t *testing.T) {
		t.Parallel()
		s, b, cfgPairs := newServer(t, currency.Pairs{btcusd, ltcusd})
		_, err := s.SetExchangePair(t.Context(), request(b.Name, true))
		require.NoError(t, err, "SetExchangePair must not error")
		for name, manager := range map[string]*currency.PairsManager{"config": cfgPairs, "exchange": &b.CurrencyPairs} {
			enabled, err := manager.GetPairs(asset.Spot, true)
			require.NoErrorf(t, err, "GetPairs must not error for the %s", name)
			assert.Truef(t, enabled.Contains(ltcusd, true), "pair should be enabled in the %s", name)
		}
	})

	t.Run("pair missing from the running exchange leaves the config unchanged", func(t *testing.T) {
		t.Parallel()
		s, b, cfgPairs := newServer(t, currency.Pairs{btcusd})
		_, err := s.SetExchangePair(t.Context(), request(b.Name, true))
		require.Error(t, err, "SetExchangePair must error when the exchange lacks the pair")
		enabled, err := cfgPairs.GetPairs(asset.Spot, true)
		require.NoError(t, err, "GetPairs must not error")
		assert.False(t, enabled.Contains(ltcusd, true), "config should not enable a pair the exchange rejected")
	})

	t.Run("disable", func(t *testing.T) {
		t.Parallel()
		s, b, cfgPairs := newServer(t, currency.Pairs{btcusd, ltcusd})
		for _, enable := range []bool{true, false} {
			_, err := s.SetExchangePair(t.Context(), request(b.Name, enable))
			require.NoErrorf(t, err, "SetExchangePair must not error for enable %t", enable)
		}
		for name, manager := range map[string]*currency.PairsManager{"config": cfgPairs, "exchange": &b.CurrencyPairs} {
			enabled, err := manager.GetPairs(asset.Spot, true)
			require.NoErrorf(t, err, "GetPairs must not error for the %s", name)
			assert.Falsef(t, enabled.Contains(ltcusd, true), "pair should be disabled in the %s", name)
		}
	})

	t.Run("pair not enabled on the running exchange stays enabled in the config", func(t *testing.T) {
		t.Parallel()
		s, b, cfgPairs := newServer(t, currency.Pairs{btcusd, ltcusd})
		cfgPairs.Pairs[asset.Spot].Enabled = currency.Pairs{btcusd, ltcusd}
		_, err := s.SetExchangePair(t.Context(), request(b.Name, false))
		require.ErrorIs(t, err, errSpecificPairNotEnabled, "SetExchangePair must error when the exchange has not enabled the pair")
		enabled, err := cfgPairs.GetPairs(asset.Spot, true)
		require.NoError(t, err, "GetPairs must not error")
		assert.True(t, enabled.Contains(ltcusd, true), "config should keep a pair the exchange could not disable")
	})

	t.Run("config sharing the pair manager of the running exchange", func(t *testing.T) {
		t.Parallel()
		em := NewExchangeManager()
		b := newFakeExchange(t, em, map[asset.Item]currency.Pairs{asset.Spot: {btcusd, ltcusd}})
		b.CurrencyPairs.Pairs[asset.Spot].Enabled = currency.Pairs{btcusd}
		cfg := &config.Config{Exchanges: []config.Exchange{{Name: b.Name, CurrencyPairs: &b.CurrencyPairs}}}
		s := &RPCServer{Engine: &Engine{Config: cfg, ExchangeManager: em}}
		configFormat, err := cfg.GetPairFormat(b.Name, asset.Spot)
		require.NoError(t, err, "GetPairFormat must not error")
		require.NotEmpty(t, configFormat.Delimiter, "config format must have a delimiter for the stored pair to show it")
		for _, enable := range []bool{true, false} {
			_, err := s.SetExchangePair(t.Context(), request(b.Name, enable))
			require.NoErrorf(t, err, "SetExchangePair must not error for enable %t", enable)
			enabled, err := b.CurrencyPairs.GetPairs(asset.Spot, true)
			require.NoError(t, err, "GetPairs must not error")
			require.Equalf(t, enable, enabled.Contains(ltcusd, true), "pair must be enabled %t", enable)
			if enable {
				stored, err := enabled.DeriveFrom(ltcusd.String())
				require.NoError(t, err, "DeriveFrom must not error")
				assert.Equal(t, ltcusd.Format(configFormat).String(), stored.String(), "pair should be stored in the config's format")
			}
		}
	})
}

// newWebsocketTestServer returns a server with one exchange, with or without a websocket manager
func newWebsocketTestServer(t *testing.T, withWebsocket bool) (s *RPCServer, exchangeName string) {
	t.Helper()
	em := NewExchangeManager()
	b := newFakeExchange(t, em, map[asset.Item]currency.Pairs{asset.Spot: {currency.NewBTCUSD()}})
	b.Websocket = nil
	if withWebsocket {
		b.Websocket = websocket.NewManager()
	}
	cfg := &config.Config{Exchanges: []config.Exchange{{Name: b.Name, Features: &config.FeaturesConfig{}}}}
	return &RPCServer{Engine: &Engine{Config: cfg, ExchangeManager: em}}, b.Name
}

func TestWebsocketSetEnabled(t *testing.T) {
	t.Parallel()
	s, name := newWebsocketTestServer(t, false)
	_, err := s.WebsocketSetEnabled(t.Context(), &gctrpc.WebsocketSetEnabledRequest{Exchange: name, Enable: true})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketSetEnabled should return the exchange's websocket error")

	t.Run("repeated disables correct a stale flag during config saves", func(t *testing.T) {
		t.Parallel()
		s, name := newWebsocketTestServer(t, true)
		cfg, err := s.Config.GetExchangeConfig(name)
		require.NoError(t, err, "exchange configuration must exist")
		cfg.Features.Enabled.Websocket = true
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				resp, err := s.WebsocketSetEnabled(t.Context(), &gctrpc.WebsocketSetEnabledRequest{Exchange: name})
				assert.ErrorIs(t, err, websocket.ErrAlreadyDisabled, "the RPC should preserve the manager's error")
				assert.Nil(t, resp, "a refused disable should have no success response")
			})
			wg.Go(func() {
				assert.NoError(t, s.Config.Save(func() (io.Writer, error) { return io.Discard, nil }), "concurrent config saves should succeed")
			})
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "concurrent websocket disables and config saves must finish within five seconds")
		}
		assert.False(t, cfg.Features.Enabled.Websocket, "the saved flag should reflect the manager's final state")
	})

	for _, tc := range []struct {
		name             string
		connectErr       error
		subscribeErr     error
		wantConnected    bool
		wantResponseData string
	}{
		{name: "connected websocket stays enabled after a refused subscription", subscribeErr: errExpectedTestError, wantConnected: true},
		{name: "websocket stays enabled for the connection monitor after a refused connection", connectErr: errExpectedTestError},
		{name: "websocket is saved as enabled after an accepted subscription", wantConnected: true, wantResponseData: "websocket enabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, name := newWebsocketTestServer(t, true)
			ex, err := s.GetExchangeByName(name)
			require.NoError(t, err, "exchange must be registered")
			w, err := ex.GetWebsocket()
			require.NoError(t, err, "websocket manager must exist")
			cfg, err := s.Config.GetExchangeConfig(name)
			require.NoError(t, err, "exchange configuration must exist")
			cfg.WebsocketTrafficTimeout = time.Hour
			require.NoError(t, w.Setup(&websocket.ManagerSetup{ExchangeConfig: cfg, Features: &protocol.Features{}, UseMultiConnectionManagement: true}), "managed websocket must initialise")
			server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, mockws.EchoHandler))
			require.NoError(t, w.SetupNewConnection(&websocket.ConnectionSetup{
				URL: "ws" + strings.TrimPrefix(server.URL, "http"),
				Connector: func(ctx context.Context, conn websocket.Connection) error {
					if tc.connectErr != nil {
						return tc.connectErr
					}
					return conn.Dial(ctx, dialer, nil, nil)
				},
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return subscription.List{{Channel: subscription.TickerChannel}}, nil
				},
				Subscriber: func(_ context.Context, conn websocket.Connection, subs subscription.List) error {
					if tc.subscribeErr != nil {
						return tc.subscribeErr
					}
					return w.AddSuccessfulSubscriptions(conn, subs...)
				},
				Handler: func(context.Context, websocket.Connection, []byte) error { return nil },
			}), "managed connection must register")
			t.Cleanup(func() {
				if err := w.Disable(); err != nil {
					assert.ErrorIs(t, err, websocket.ErrAlreadyDisabled, "websocket should disable")
				}
				if err := w.Shutdown(); err != nil {
					assert.ErrorIs(t, err, websocket.ErrNotConnected, "websocket should shut down")
				}
			})
			resp, err := s.WebsocketSetEnabled(t.Context(), &gctrpc.WebsocketSetEnabledRequest{Exchange: name, Enable: true})
			require.ErrorIs(t, err, cmp.Or(tc.connectErr, tc.subscribeErr), "RPC must report the enable outcome")
			assert.Equal(t, tc.wantResponseData, resp.GetData(), "response should describe the enable outcome")
			assert.Equal(t, tc.wantConnected, w.IsConnected(), "connection state should match the enable outcome")
			assert.True(t, cfg.Features.Enabled.Websocket, "saved configuration should reflect the enabled websocket")
			_, err = s.WebsocketSetEnabled(t.Context(), &gctrpc.WebsocketSetEnabledRequest{Exchange: name, Enable: true})
			require.ErrorIs(t, err, websocket.ErrWebsocketAlreadyEnabled, "RPC must refuse to enable the websocket again")
			assert.True(t, cfg.Features.Enabled.Websocket, "saved configuration should still reflect the enabled websocket")
			_, err = s.WebsocketSetEnabled(t.Context(), &gctrpc.WebsocketSetEnabledRequest{Exchange: name})
			require.NoError(t, err, "RPC must disable the websocket")
			assert.False(t, cfg.Features.Enabled.Websocket, "saved configuration should reflect the disabled websocket")
		})
	}
}

func TestWebsocketGetSubscriptions(t *testing.T) {
	t.Parallel()

	t.Run("websocket unsupported", func(t *testing.T) {
		t.Parallel()
		s, name := newWebsocketTestServer(t, false)
		_, err := s.WebsocketGetSubscriptions(t.Context(), &gctrpc.WebsocketGetSubscriptionsRequest{Exchange: name})
		assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketGetSubscriptions should return the exchange's websocket error")
	})

	t.Run("websocket supported", func(t *testing.T) {
		t.Parallel()
		s, name := newWebsocketTestServer(t, true)
		resp, err := s.WebsocketGetSubscriptions(t.Context(), &gctrpc.WebsocketGetSubscriptionsRequest{Exchange: name})
		require.NoError(t, err, "WebsocketGetSubscriptions must not error")
		assert.Equal(t, name, resp.Exchange, "response should name the exchange")
	})
}

func TestGetExchangeInfo(t *testing.T) {
	t.Parallel()
	s := &RPCServer{Engine: &Engine{Config: &config.Config{Exchanges: []config.Exchange{{
		Name:          "fake",
		ProxyAddress:  "http://user:password@localhost:1337",
		CurrencyPairs: &currency.PairsManager{},
	}}}}}
	resp, err := s.GetExchangeInfo(t.Context(), &gctrpc.GenericExchangeNameRequest{Exchange: "fake"})
	require.NoError(t, err, "GetExchangeInfo must not error")
	assert.Equal(t, "fake", resp.Name, "Name should be correct")
	assert.Equal(t, "http://localhost:1337", resp.HttpProxy, "HttpProxy should be the proxy's origin")
}

func TestWebsocketGetInfo(t *testing.T) {
	t.Parallel()

	t.Run("websocket unsupported", func(t *testing.T) {
		t.Parallel()
		s, name := newWebsocketTestServer(t, false)
		_, err := s.WebsocketGetInfo(t.Context(), &gctrpc.WebsocketGetInfoRequest{Exchange: name})
		assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketGetInfo should return the exchange's websocket error")
	})

	t.Run("websocket supported", func(t *testing.T) {
		t.Parallel()
		s, name := newWebsocketTestServer(t, true)
		exch, err := s.GetExchangeByName(name)
		require.NoError(t, err, "GetExchangeByName must not error")
		w, err := exch.GetWebsocket()
		require.NoError(t, err, "GetWebsocket must not error")
		require.NoError(t, w.SetProxyAddress(t.Context(), "http://user:password@localhost:1337"), "SetProxyAddress must not error")
		require.NoError(t, w.SetWebsocketURL("wss://localhost:1337/ws?listenKey=key", false, false), "SetWebsocketURL must not error")
		resp, err := s.WebsocketGetInfo(t.Context(), &gctrpc.WebsocketGetInfoRequest{Exchange: name})
		require.NoError(t, err, "WebsocketGetInfo must not error")
		assert.Equal(t, "http://localhost:1337", resp.ProxyAddress, "ProxyAddress should be the proxy's origin")
		assert.Equal(t, "wss://localhost:1337/ws", resp.RunningUrl, "RunningUrl should be the URL without its query")
	})
}

func TestWebsocketSetProxy(t *testing.T) {
	t.Parallel()

	t.Run("websocket unsupported", func(t *testing.T) {
		t.Parallel()
		s, name := newWebsocketTestServer(t, false)
		_, err := s.WebsocketSetProxy(t.Context(), &gctrpc.WebsocketSetProxyRequest{Exchange: name, Proxy: "http://localhost:1337"})
		assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketSetProxy should return the exchange's websocket error")
	})

	t.Run("refused address", func(t *testing.T) {
		t.Parallel()
		s, name := newWebsocketTestServer(t, true)
		_, err := s.WebsocketSetProxy(t.Context(), &gctrpc.WebsocketSetProxyRequest{Exchange: name, Proxy: "localhost:1337"})
		assert.ErrorIs(t, err, common.ErrInvalidURL, "WebsocketSetProxy should return ErrInvalidURL for a refused address")
	})

	for name, address := range map[string]string{"websocket supported": "http://localhost:1337", "proxy with a user": "http://user:password@localhost:1337"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, exchName := newWebsocketTestServer(t, true)
			resp, err := s.WebsocketSetProxy(t.Context(), &gctrpc.WebsocketSetProxyRequest{Exchange: exchName, Proxy: address})
			require.NoError(t, err, "WebsocketSetProxy must not error")
			assert.Equal(t, "new proxy has been set [http://localhost:1337] for "+exchName+" websocket connection", resp.Data, "response should name the proxy's origin and the exchange")
			exch, err := s.GetExchangeByName(exchName)
			require.NoError(t, err, "GetExchangeByName must not error")
			assert.Equal(t, address, exch.GetBase().Websocket.GetProxyAddress(), "the whole address should be used")
		})
	}
}

func TestWebsocketSetURL(t *testing.T) {
	t.Parallel()

	t.Run("websocket unsupported", func(t *testing.T) {
		t.Parallel()
		s, name := newWebsocketTestServer(t, false)
		_, err := s.WebsocketSetURL(t.Context(), &gctrpc.WebsocketSetURLRequest{Exchange: name, Url: "wss://localhost:1337"})
		assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketSetURL should return the exchange's websocket error")
	})

	for _, tc := range []struct{ name, address, exp string }{
		{name: "websocket supported", address: "wss://localhost:1337", exp: "wss://localhost:1337"},
		{name: "URL with a query", address: "wss://localhost:1337/ws?listenKey=key", exp: "wss://localhost:1337/ws"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, exchName := newWebsocketTestServer(t, true)
			resp, err := s.WebsocketSetURL(t.Context(), &gctrpc.WebsocketSetURLRequest{Exchange: exchName, Url: tc.address})
			require.NoError(t, err, "WebsocketSetURL must not error")
			assert.Equal(t, "new URL has been set ["+tc.exp+"] for "+exchName+" websocket connection", resp.Data, "response should name the URL without its query and the exchange")
			exch, err := s.GetExchangeByName(exchName)
			require.NoError(t, err, "GetExchangeByName must not error")
			assert.Equal(t, tc.address, exch.GetBase().Websocket.GetWebsocketURL(), "the whole URL should be used")
		})
	}
}

func TestRPCStatusCode(t *testing.T) {
	t.Parallel()
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	ranges, err := kline.CalculateCandleDateRanges(start, start.Add(2*time.Hour), kline.OneHour, 0)
	require.NoError(t, err, "CalculateCandleDateRanges must not error")
	candleTimeMismatch := ranges.SetHasDataFromCandles([]kline.Candle{{Time: start.Add(time.Minute)}})
	require.Error(t, candleTimeMismatch, "SetHasDataFromCandles must reject a candle away from its interval start")
	for _, tc := range []struct {
		name string
		err  error
		want codes.Code
	}{
		{name: "unmapped error", err: errExpectedTestError, want: codes.Unknown},
		{name: "candle away from its interval start", err: candleTimeMismatch, want: codes.Unknown},
		{name: "missing pair", err: errCurrencyPairUnset, want: codes.InvalidArgument},
		{name: "wrapped validation error", err: fmt.Errorf("%w GetOpenInterestRequest", common.ErrNilPointer), want: codes.InvalidArgument},
		{name: "order lookup missing an order", err: upstreamError{fmt.Errorf("error whilst trying to retrieve info for order 1: %w", ErrOrderNotFound)}, want: codes.Unknown},
		{name: "wrapped exchange refusal", err: fmt.Errorf("cancel: %w", upstreamError{common.ErrNilPointer}), want: codes.Unknown},
		{name: "order manager not started", err: upstreamError{fmt.Errorf("order manager %w", ErrSubSystemNotStarted)}, want: codes.FailedPrecondition},
		{name: "order manager not started behind a missing order", err: upstreamError{fmt.Errorf("%w: %w", ErrOrderNotFound, ErrSubSystemNotStarted)}, want: codes.FailedPrecondition},
		{name: "marked error joined with another", err: errors.Join(errExpectedTestError, upstreamError{ErrOrderNotFound}), want: codes.Unknown},
		{name: "exchange without the function", err: upstreamError{common.ErrFunctionNotSupported}, want: codes.Unimplemented},
		{name: "unknown exchange", err: fmt.Errorf("%s %w", testExchange, ErrExchangeNotFound), want: codes.NotFound},
		{name: "subsystem not started", err: fmt.Errorf("order manager %w", ErrSubSystemNotStarted), want: codes.FailedPrecondition},
		{name: "unsupported function", err: common.ErrFunctionNotSupported, want: codes.Unimplemented},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, rpcStatusCode(tc.err), "rpcStatusCode should return the expected code")
		})
	}

	for _, group := range []struct {
		want codes.Code
		errs []error
	}{
		{want: codes.Unimplemented, errs: []error{common.ErrFunctionNotSupported, common.ErrNotYetImplemented}},
		{want: codes.NotFound, errs: []error{ErrExchangeNotFound, errExchangeNotLoaded, ErrOrderNotFound, errJobNotFound, currency.ErrPairNotFound}},
		{want: codes.FailedPrecondition, errs: []error{
			ErrSubSystemNotStarted, ErrNilSubsystem, errExchangeNotEnabled, errCurrencyNotEnabled, errSpecificPairNotEnabled,
			errShutdownNotAllowed, asset.ErrNotEnabled, currency.ErrPairNotEnabled, database.ErrDatabaseSupportDisabled,
			exchange.ErrCredentialsAreEmpty, exchange.ErrAuthenticationSupportNotEnabled,
		}},
		{want: codes.InvalidArgument, errs: []error{
			errInvalidArguments, errCurrencyPairUnset, errOtherPairUnset, errInvalidTimes, errAssetTypeUnset,
			errCurrencyNotSpecified, errCurrencyPairInvalid, errNilRequestData, errInvalidStrategy, errDuplicateOrderID,
			errRangeTooLarge, errInvalidDecimalPlaces, errIntervalNotWholeSeconds, errNicknameIDUnset, errOnlyNicknameOrID,
			ErrOrderIDCannotBeEmpty, common.ErrExchangeNameNotSet, common.ErrNilPointer, common.ErrDateUnset, common.ErrStartAfterEnd,
			common.ErrStartEqualsEnd, common.ErrStartAfterTimeNow, common.ErrAddressIsEmptyOrInvalid,
			asset.ErrNotSupported, currency.ErrCurrencyPairEmpty, currency.ErrCurrencyCodeEmpty,
			order.ErrSideIsInvalid, order.ErrTypeIsInvalid, order.ErrUnsupportedOrderType, order.ErrPairIsEmpty,
			kline.ErrInvalidInterval, kline.ErrUnsupportedInterval,
			kline.ErrInvalidPeriod, kline.ErrNotEnoughData, kline.ErrInvalidMovingAverageType,
			futures.ErrNotFuturesAsset, futures.ErrGetFundingDataRequired, withdraw.ErrRequestCannotBeNil,
		}},
	} {
		for _, err := range group.errs {
			t.Run(group.want.String()+" "+err.Error(), func(t *testing.T) {
				t.Parallel()
				wrapped := fmt.Errorf("handler: %w", err)
				assert.Equal(t, group.want, rpcStatusCode(wrapped), "rpcStatusCode should return the code documented for the error")
				wantMarked := group.want
				if wantMarked == codes.NotFound || wantMarked == codes.InvalidArgument {
					wantMarked = codes.Unknown
				}
				assert.Equal(t, wantMarked, rpcStatusCode(upstreamError{wrapped}), "rpcStatusCode should keep only what the server or exchange cannot do for an upstream error")
			})
		}
	}
}

// cancelExchange records the cancels it is sent, runs onCancel while it handles each, and answers them with cancelErr,
// and answers a cancel all without its parameter with the error given, as Kucoin's and Poloniex's wrappers refuse one
// with common.ErrNilPointer
type cancelExchange struct {
	exchange.IBotExchange
	cancelAllErr error
	cancelErr    error
	cancelled    []string
	onCancel     func()
}

func (e *cancelExchange) CancelOrder(_ context.Context, c *order.Cancel) error {
	e.cancelled = append(e.cancelled, c.OrderID)
	if e.onCancel != nil {
		e.onCancel()
	}
	return e.cancelErr
}

func (e *cancelExchange) CancelAllOrders(_ context.Context, c *order.Cancel) (order.CancelAllResponse, error) {
	if c == nil && e.cancelAllErr != nil {
		return order.CancelAllResponse{}, e.cancelAllErr
	}
	return order.CancelAllResponse{Status: map[string]string{"1": order.Cancelled.String()}}, nil
}

// newCancelServer returns a server whose exchange records cancels, and whose order manager holds the orders given and
// runs when started is set
func newCancelServer(t *testing.T, cancelAllErr error, started bool, tracked ...string) (*RPCServer, *cancelExchange) {
	t.Helper()
	setup := NewExchangeManager()
	b := newFakeExchange(t, setup, map[asset.Item]currency.Pairs{asset.Spot: {currency.NewBTCUSD()}})
	base, err := setup.GetExchangeByName(b.Name)
	require.NoError(t, err, "GetExchangeByName must not error")
	exch := &cancelExchange{IBotExchange: base, cancelAllErr: cancelAllErr}
	em := NewExchangeManager()
	require.NoError(t, em.Add(exch), "Add must not error")
	om, err := SetupOrderManager(em, &CommunicationManager{}, &sync.WaitGroup{}, &config.OrderManager{})
	require.NoError(t, err, "SetupOrderManager must not error")
	om.started.Store(started)
	for _, id := range tracked {
		_, err = om.orderStore.upsert(newCancelTestOrder(b.Name, id))
		require.NoError(t, err, "upsert must not error")
	}
	return &RPCServer{Engine: &Engine{Config: &config.Config{}, ExchangeManager: em, OrderManager: om}}, exch
}

// newCancelTestOrder returns an open spot BTC/USD order on the exchange given, as newCancelServer's order manager holds
func newCancelTestOrder(exchangeName, id string) *order.Detail {
	return &order.Detail{
		Exchange: exchangeName, OrderID: id, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Status: order.New, Side: order.Buy, Type: order.Limit, Amount: 1, Price: 1,
	}
}

func TestRPCServerCancelOrder(t *testing.T) {
	t.Parallel()
	btcusd := &gctrpc.CurrencyPair{Base: "BTC", Quote: "USD"}
	for _, tc := range []struct {
		name               string
		exchange           string
		pair               *gctrpc.CurrencyPair
		side               string
		stopped            bool
		tracked            []string
		syncedDuringCancel bool
		cancelErr          error
		wantCancelled      []string
		wantCode           codes.Code
		wantHeld           order.Status
	}{
		{name: "order the order manager holds", pair: btcusd, tracked: []string{"1"}, wantCancelled: []string{"1"}, wantCode: codes.OK, wantHeld: order.Cancelled},
		{name: "order the order manager does not hold beside one it does", pair: btcusd, tracked: []string{"2"}, wantCancelled: []string{"1"}, wantCode: codes.OK, wantHeld: order.New},
		{name: "order the order manager does not hold on an exchange without orders", pair: btcusd, wantCancelled: []string{"1"}, wantCode: codes.OK},
		{name: "exchange refusing an order the order manager does not hold", pair: btcusd, cancelErr: errExpectedTestError, wantCancelled: []string{"1"}, wantCode: codes.Unknown},
		{name: "order the order manager gains while the exchange cancels it", pair: btcusd, syncedDuringCancel: true, wantCancelled: []string{"1"}, wantCode: codes.OK, wantHeld: order.Cancelled},
		{name: "order manager not started", pair: btcusd, stopped: true, wantCode: codes.FailedPrecondition},
		{name: "unknown exchange", exchange: "unknown", pair: btcusd, wantCode: codes.NotFound},
		{name: "request without a pair", wantCode: codes.InvalidArgument},
		{name: "request with an unknown side", pair: btcusd, side: "sideways", wantCode: codes.InvalidArgument},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, exch := newCancelServer(t, nil, !tc.stopped, tc.tracked...)
			exch.cancelErr = tc.cancelErr
			held := tc.tracked
			if tc.syncedDuringCancel {
				held = append(slices.Clone(held), "1")
				exch.onCancel = func() {
					_, err := s.OrderManager.orderStore.upsert(newCancelTestOrder(exch.GetName(), "1"))
					assert.NoError(t, err, "upsert should not error")
				}
			}
			resp, err := s.CancelOrder(t.Context(), &gctrpc.CancelOrderRequest{
				Exchange:  cmp.Or(tc.exchange, exch.GetName()),
				OrderId:   "1",
				Pair:      tc.pair,
				AssetType: asset.Spot.String(),
				Side:      cmp.Or(tc.side, order.Buy.String()),
			})
			assert.Equal(t, tc.wantCancelled, exch.cancelled, "CancelOrder should send the exchange only a checked request")
			if tc.wantCode == codes.OK {
				require.NoError(t, err, "CancelOrder must not error once the exchange has cancelled the order")
				assert.Equal(t, "order 1 cancelled", resp.Data, "CancelOrder should report the order cancelled")
				for _, id := range held {
					od, err := s.OrderManager.orderStore.getByExchangeAndID(exch.GetName(), id)
					require.NoErrorf(t, err, "getByExchangeAndID must not error for order %s", id)
					assert.Equalf(t, tc.wantHeld, od.Status, "CancelOrder should mark held order %s cancelled only when it is the order cancelled", id)
				}
				return
			}
			require.Error(t, err, "CancelOrder must error")
			if tc.cancelErr != nil {
				assert.ErrorIs(t, err, tc.cancelErr, "CancelOrder should return the exchange's refusal")
			}
			assert.Equal(t, tc.wantCode, rpcStatusCode(err), "CancelOrder should report a request problem only for its own checks")
		})
	}

	t.Run("every request error from the exchange", func(t *testing.T) {
		t.Parallel()
		for _, target := range requestErrors(t) {
			t.Run(target.Error(), func(t *testing.T) {
				t.Parallel()
				s, exch := newCancelServer(t, nil, true, "1")
				exch.cancelErr = fmt.Errorf("venue reply: %w", target)
				_, err := s.CancelOrder(t.Context(), &gctrpc.CancelOrderRequest{
					Exchange:  exch.GetName(),
					OrderId:   "1",
					Pair:      &gctrpc.CurrencyPair{Base: "BTC", Quote: "USD"},
					AssetType: asset.Spot.String(),
					Side:      order.Buy.String(),
				})
				require.ErrorIsf(t, err, target, "CancelOrder must return the exchange's error %v", target)
				assert.Equalf(t, codes.Unknown, rpcStatusCode(err), "CancelOrder should answer Unknown for the exchange's error %v", target)
			})
		}
	})

	em := NewExchangeManager()
	exch := &cancelRecordingExchange{IBotExchange: newBTCUSDTSpotExchange(t, em)}
	require.NoError(t, em.Add(exch), "Add must not error")
	om, err := SetupOrderManager(em, &CommunicationManager{}, &sync.WaitGroup{}, &config.OrderManager{})
	require.NoError(t, err, "SetupOrderManager must not error")
	om.started.Store(true)
	require.NoError(t, om.orderStore.add(&order.Detail{Exchange: exch.GetName(), OrderID: "1", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Type: order.StopLimit, Side: order.Sell, Status: order.New}), "add must not error")
	s := &RPCServer{Engine: &Engine{ExchangeManager: em, OrderManager: om}}

	pair := &gctrpc.CurrencyPair{Delimiter: "-", Base: currency.BTC.String(), Quote: currency.USDT.String()}
	ethUSDT := &gctrpc.CurrencyPair{Delimiter: "-", Base: currency.ETH.String(), Quote: currency.USDT.String()}
	ctx := t.Context()
	// Cases share the server, order manager and exchange, and CancelOrder is called again after them, so they run in order
	for _, tc := range []struct {
		name string
		req  *gctrpc.CancelOrderRequest
		err  error
	}{
		{name: "no pair", req: &gctrpc.CancelOrderRequest{Exchange: exch.GetName(), OrderId: "1", AssetType: "spot", Side: "SELL"}, err: errCurrencyPairUnset},
		{name: "an unknown asset", req: &gctrpc.CancelOrderRequest{Exchange: exch.GetName(), OrderId: "1", Pair: pair, AssetType: "bogus", Side: "SELL"}, err: asset.ErrNotSupported},
		{name: "an exchange that is not loaded", req: &gctrpc.CancelOrderRequest{Exchange: "unknown", OrderId: "1", Pair: pair, AssetType: "spot", Side: "SELL"}, err: ErrExchangeNotFound},
		{name: "a pair the exchange does not list", req: &gctrpc.CancelOrderRequest{Exchange: exch.GetName(), OrderId: "1", Pair: ethUSDT, AssetType: "spot", Side: "SELL"}, err: errCurrencyPairInvalid},
		{name: "an unknown side", req: &gctrpc.CancelOrderRequest{Exchange: exch.GetName(), OrderId: "1", Pair: pair, AssetType: "spot", Side: "SIDEWAYS"}, err: order.ErrSideIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := s.CancelOrder(ctx, tc.req)
			assert.ErrorIsf(t, err, tc.err, "CancelOrder should reject %s", tc.name)
			assert.Nilf(t, resp, "CancelOrder should not respond to %s", tc.name)
		})
	}
	assert.Nil(t, exch.cancelled, "CancelOrder should not send a rejected request to the exchange")

	resp, err := s.CancelOrder(t.Context(), &gctrpc.CancelOrderRequest{Exchange: exch.GetName(), AccountId: "main", OrderId: "1", Pair: pair, AssetType: "spot", Side: "SELL"})
	require.NoError(t, err, "CancelOrder must not error")
	assert.Equal(t, &gctrpc.GenericResponse{Status: MsgStatusSuccess, Data: "order 1 cancelled"}, resp, "CancelOrder should report the order cancelled")
	btcUSDT := currency.NewPairWithDelimiter(currency.BTC.String(), currency.USDT.String(), "-")
	exp := []order.Cancel{{Exchange: exch.GetName(), AccountID: "main", OrderID: "1", Type: order.StopLimit, Side: order.Sell, Pair: btcUSDT, AssetType: asset.Spot}}
	assert.Equal(t, exp, exch.cancelled, "CancelOrder should send the exchange the stored order's type")

	resp, err = s.CancelOrder(t.Context(), &gctrpc.CancelOrderRequest{Exchange: exch.GetName(), OrderId: "2", Pair: pair, AssetType: "spot", Side: "SELL"})
	require.NoError(t, err, "CancelOrder must not error once the exchange has cancelled an order the order manager does not hold")
	assert.Equal(t, &gctrpc.GenericResponse{Status: MsgStatusSuccess, Data: "order 2 cancelled"}, resp, "CancelOrder should report the order cancelled")
}

func TestRPCServerCancelAllOrders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		exchange     string
		cancelAllErr error
		wantCode     codes.Code
	}{
		{name: "exchange taking a cancel all without parameters", wantCode: codes.OK},
		{name: "exchange refusing a cancel all without parameters", cancelAllErr: common.ErrNilPointer, wantCode: codes.Unknown},
		{name: "exchange without a cancel all", cancelAllErr: common.ErrFunctionNotSupported, wantCode: codes.Unimplemented},
		{name: "exchange refusing with a pair it cannot find", cancelAllErr: currency.ErrPairNotFound, wantCode: codes.Unknown},
		{name: "unknown exchange", exchange: "unknown", wantCode: codes.NotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, exch := newCancelServer(t, tc.cancelAllErr, true)
			resp, err := s.CancelAllOrders(t.Context(), &gctrpc.CancelAllOrdersRequest{Exchange: cmp.Or(tc.exchange, exch.GetName())})
			if tc.wantCode == codes.OK {
				require.NoError(t, err, "CancelAllOrders must not error")
				assert.Equal(t, int64(1), resp.Count, "CancelAllOrders should count the cancelled orders")
				return
			}
			require.Error(t, err, "CancelAllOrders must error")
			if tc.cancelAllErr != nil {
				assert.ErrorIs(t, err, tc.cancelAllErr, "CancelAllOrders should return the exchange's error")
			}
			assert.Equal(t, tc.wantCode, rpcStatusCode(err), "CancelAllOrders should report a request problem only for its own checks")
		})
	}

	t.Run("every request error from the exchange", func(t *testing.T) {
		t.Parallel()
		for _, target := range requestErrors(t) {
			t.Run(target.Error(), func(t *testing.T) {
				t.Parallel()
				s, exch := newCancelServer(t, fmt.Errorf("venue reply: %w", target), true)
				_, err := s.CancelAllOrders(t.Context(), &gctrpc.CancelAllOrdersRequest{Exchange: exch.GetName()})
				require.ErrorIsf(t, err, target, "CancelAllOrders must return the exchange's error %v", target)
				assert.Equalf(t, codes.Unknown, rpcStatusCode(err), "CancelAllOrders should answer Unknown for the exchange's error %v", target)
			})
		}
	})
}

func TestUpstreamErrorUnwrap(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("cancel: %w", ErrOrderNotFound)
	assert.Equal(t, err, upstreamError{err}.Unwrap(), "Unwrap should return the error it marks")
	assert.ErrorIs(t, upstreamError{err}, ErrOrderNotFound, "an upstream error should match the errors it carries")
}

// upstreamErrorExchange answers order lookups, open order requests, balance updates and position order requests with the
// error given, as an exchange does when it cannot parse the venue's reply. Without one, it reports a position order of
// the side given for each pair requested, and answers the ticker lookup that tracking the position leads to with
// tickerErr
type upstreamErrorExchange struct {
	exchange.IBotExchange
	err           error
	positionSide  order.Side
	tickerErr     error
	tickerLookups int
}

func (e *upstreamErrorExchange) GetOrderInfo(context.Context, string, currency.Pair, asset.Item) (*order.Detail, error) {
	return nil, e.err
}

func (e *upstreamErrorExchange) GetActiveOrders(context.Context, *order.MultiOrderRequest) (order.FilteredOrders, error) {
	return nil, e.err
}

func (e *upstreamErrorExchange) UpdateAccountBalances(context.Context, asset.Item) (accounts.SubAccounts, error) {
	return nil, e.err
}

func (e *upstreamErrorExchange) GetFuturesPositionOrders(_ context.Context, req *futures.PositionsRequest) ([]futures.PositionResponse, error) {
	if e.err != nil {
		return nil, e.err
	}
	resp := make([]futures.PositionResponse, len(req.Pairs))
	for i, p := range req.Pairs {
		resp[i] = futures.PositionResponse{
			Asset:  req.Asset,
			Pair:   p,
			Orders: []order.Detail{{Exchange: e.GetName(), OrderID: "1", AssetType: req.Asset, Pair: p, Side: e.positionSide, Price: 1, Amount: 1, Date: time.Now()}},
		}
	}
	return resp, nil
}

func (e *upstreamErrorExchange) GetCachedTicker(p currency.Pair, a asset.Item) (*ticker.Price, error) {
	e.tickerLookups++
	if e.tickerErr != nil {
		return nil, e.tickerErr
	}
	return e.IBotExchange.GetCachedTicker(p, a)
}

// newUpstreamErrorServer returns a server whose exchange answers with the error given and supports futures positions,
// and whose order manager runs and tracks futures positions
func newUpstreamErrorServer(t *testing.T, err error) (*RPCServer, *upstreamErrorExchange) {
	t.Helper()
	setup := NewExchangeManager()
	b := newFakeExchange(t, setup, map[asset.Item]currency.Pairs{asset.Spot: {currency.NewBTCUSD()}, asset.Futures: {currency.NewBTCUSD()}})
	b.Features.Supports.FuturesCapabilities.Positions = true
	b.Features.Supports.FuturesCapabilities.OrderManagerPositionTracking = true
	base, getErr := setup.GetExchangeByName(b.Name)
	require.NoError(t, getErr, "GetExchangeByName must not error")
	em := NewExchangeManager()
	exch := &upstreamErrorExchange{IBotExchange: base, err: err}
	require.NoError(t, em.Add(exch), "Add must not error")
	om, setupErr := SetupOrderManager(em, &CommunicationManager{}, &sync.WaitGroup{}, &config.OrderManager{ActivelyTrackFuturesPositions: true, FuturesTrackingSeekDuration: time.Hour})
	require.NoError(t, setupErr, "SetupOrderManager must not error")
	om.started.Store(true)
	return &RPCServer{Engine: &Engine{Config: &config.Config{}, ExchangeManager: em, OrderManager: om}}, exch
}

// requestErrors returns the errors rpcStatusCode answers NotFound or InvalidArgument for, which the order manager and
// exchanges can also return for reasons of their own
func requestErrors(t *testing.T) []error {
	t.Helper()
	var errs []error
	for _, group := range rpcErrorCodes {
		if group.code == codes.NotFound || group.code == codes.InvalidArgument {
			errs = append(errs, group.errs...)
		}
	}
	require.Contains(t, errs, ErrOrderNotFound, "requestErrors must include the NotFound group")
	require.Contains(t, errs, common.ErrNilPointer, "requestErrors must include the InvalidArgument group")
	return errs
}

func TestExchangeAssetPair(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()
	b := newFakeExchange(t, em, map[asset.Item]currency.Pairs{asset.Spot: {currency.NewBTCUSD(), currency.NewPair(currency.LTC, currency.USD)}})
	b.CurrencyPairs.Pairs[asset.Spot].Enabled = currency.Pairs{currency.NewBTCUSD()}
	s := &RPCServer{Engine: &Engine{ExchangeManager: em}}
	btcusd := &gctrpc.CurrencyPair{Base: "BTC", Quote: "USD"}
	for _, tc := range []struct {
		name     string
		exchange string
		asset    string
		pair     *gctrpc.CurrencyPair
		wantErr  error
	}{
		{name: "missing pair is reported first", exchange: "unknown", asset: "meow", wantErr: errCurrencyPairUnset},
		{name: "unknown asset is reported before the exchange", exchange: "unknown", asset: "meow", pair: btcusd, wantErr: asset.ErrNotSupported},
		{name: "unknown exchange", exchange: "unknown", asset: "spot", pair: btcusd, wantErr: ErrExchangeNotFound},
		{name: "asset the exchange has not enabled", exchange: b.Name, asset: "futures", pair: btcusd, wantErr: asset.ErrNotSupported},
		{name: "available pair which is not enabled", exchange: b.Name, asset: "spot", pair: &gctrpc.CurrencyPair{Base: "LTC", Quote: "USD"}, wantErr: errCurrencyNotEnabled},
		{name: "pair the exchange lacks", exchange: b.Name, asset: "spot", pair: &gctrpc.CurrencyPair{Base: "XRP", Quote: "USD"}, wantErr: errCurrencyPairInvalid},
		{name: "enabled pair", exchange: b.Name, asset: "spot", pair: btcusd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exch, a, pair, err := s.exchangeAssetPair(tc.exchange, tc.asset, tc.pair)
			require.ErrorIs(t, err, tc.wantErr, "exchangeAssetPair must return the expected error")
			if tc.wantErr != nil {
				return
			}
			assert.Equal(t, b.Name, exch.GetName(), "exchangeAssetPair should return the named exchange")
			assert.Equal(t, asset.Spot, a, "exchangeAssetPair should return the asset type")
			assert.True(t, pair.Equal(currency.NewBTCUSD()), "exchangeAssetPair should return the pair")
		})
	}
}
