package exchange

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/common"
	"github.com/thrasher-corp/gocryptotrader/backtester/data"
	"github.com/thrasher-corp/gocryptotrader/backtester/data/kline"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/event"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/fill"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/order"
	"github.com/thrasher-corp/gocryptotrader/backtester/funding"
	gctcommon "github.com/thrasher-corp/gocryptotrader/common"
	gctconfig "github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/engine"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/binance"
	"github.com/thrasher-corp/gocryptotrader/exchanges/binanceus"
	"github.com/thrasher-corp/gocryptotrader/exchanges/btcmarkets"
	"github.com/thrasher-corp/gocryptotrader/exchanges/currencystate"
	gctkline "github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	gctorder "github.com/thrasher-corp/gocryptotrader/exchanges/order"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

const testExchange = "okx"

type fakeFund struct{}

var leet = decimal.NewFromInt(1337)

func (f *fakeFund) GetPairReader() (funding.IPairReader, error) {
	i, err := funding.CreateItem(testExchange, asset.Spot, currency.BTC, leet, leet)
	if err != nil {
		return nil, err
	}
	j, err := funding.CreateItem(testExchange, asset.Spot, currency.USDT, leet, leet)
	if err != nil {
		return nil, err
	}
	return funding.CreatePair(i, j)
}

func (f *fakeFund) GetCollateralReader() (funding.ICollateralReader, error) {
	i, err := funding.CreateItem(testExchange, asset.Futures, currency.BTC, leet, leet)
	if err != nil {
		return nil, err
	}
	j, err := funding.CreateItem(testExchange, asset.Futures, currency.USDT, leet, leet)
	if err != nil {
		return nil, err
	}
	return funding.CreateCollateral(i, j)
}

func (f *fakeFund) PairReleaser() (funding.IPairReleaser, error) {
	btc, err := funding.CreateItem(testExchange, asset.Spot, currency.BTC, leet, leet)
	if err != nil {
		return nil, err
	}
	usdt, err := funding.CreateItem(testExchange, asset.Spot, currency.USDT, leet, leet)
	if err != nil {
		return nil, err
	}
	p, err := funding.CreatePair(btc, usdt)
	if err != nil {
		return nil, err
	}
	err = p.Reserve(leet, gctorder.Buy)
	if err != nil {
		return nil, err
	}
	err = p.Reserve(leet, gctorder.Sell)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (f *fakeFund) CollateralReleaser() (funding.ICollateralReleaser, error) {
	i, err := funding.CreateItem(testExchange, asset.Futures, currency.BTC, decimal.Zero, decimal.Zero)
	if err != nil {
		return nil, err
	}
	j, err := funding.CreateItem(testExchange, asset.Futures, currency.USDT, decimal.Zero, decimal.Zero)
	if err != nil {
		return nil, err
	}
	return funding.CreateCollateral(i, j)
}

func (f *fakeFund) IncreaseAvailable(decimal.Decimal, gctorder.Side) {}
func (f *fakeFund) Release(decimal.Decimal, decimal.Decimal, gctorder.Side) error {
	return nil
}

func TestReset(t *testing.T) {
	t.Parallel()
	e := &Exchange{
		CurrencySettings: []Settings{
			{},
		},
	}
	err := e.Reset()
	assert.NoError(t, err)

	if len(e.CurrencySettings) > 0 {
		t.Error("expected no entries")
	}

	e = nil
	err = e.Reset()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestSetCurrency(t *testing.T) {
	t.Parallel()
	e := Exchange{}
	e.SetExchangeAssetCurrencySettings(asset.Empty, currency.EMPTYPAIR, &Settings{})
	if len(e.CurrencySettings) != 0 {
		t.Error("expected 0")
	}
	f := &binance.Exchange{}
	f.Name = testExchange
	cs := &Settings{
		Exchange:      f,
		UseRealOrders: true,
		Pair:          currency.NewBTCUSDT(),
		Asset:         asset.Spot,
	}
	e.SetExchangeAssetCurrencySettings(asset.Spot, currency.NewBTCUSDT(), cs)
	result, err := e.GetCurrencySettings(testExchange, asset.Spot, currency.NewBTCUSDT())
	assert.NoError(t, err)

	if !result.UseRealOrders {
		t.Error("expected true")
	}
	e.SetExchangeAssetCurrencySettings(asset.Spot, currency.NewBTCUSDT(), cs)
	if len(e.CurrencySettings) != 1 {
		t.Error("expected 1")
	}
}

func TestEnsureOrderFitsWithinHLV(t *testing.T) {
	t.Parallel()
	adjustedPrice, adjustedAmount := ensureOrderFitsWithinHLV(decimal.NewFromInt(123), decimal.NewFromInt(1), decimal.NewFromInt(100), decimal.NewFromInt(99), decimal.NewFromInt(10))
	if !adjustedAmount.Equal(decimal.NewFromInt(1)) {
		t.Error("expected 1")
	}
	if !adjustedPrice.Equal(decimal.NewFromInt(100)) {
		t.Error("expected 100")
	}

	adjustedPrice, adjustedAmount = ensureOrderFitsWithinHLV(decimal.NewFromInt(123), decimal.NewFromInt(1), decimal.NewFromInt(100), decimal.NewFromInt(99), decimal.MustFromFloat(0.8))
	if !adjustedAmount.Equal(decimal.MustFromFloat(0.799999992)) {
		t.Errorf("received: %v, expected: %v", adjustedAmount, decimal.MustFromFloat(0.799999992))
	}
	if !adjustedPrice.Equal(decimal.NewFromInt(100)) {
		t.Error("expected 100")
	}
}

func TestCalculateExchangeFee(t *testing.T) {
	t.Parallel()
	fee := calculateExchangeFee(decimal.NewFromInt(1), decimal.NewFromInt(1), decimal.MustFromFloat(0.1))
	if !fee.Equal(decimal.MustFromFloat(0.1)) {
		t.Error("expected 0.1")
	}
	fee = calculateExchangeFee(decimal.NewFromInt(2), decimal.MustFromFloat(1), decimal.MustFromFloat(0.005))
	if !fee.Equal(decimal.MustFromFloat(0.01)) {
		t.Error("expected 0.01")
	}
	t.Run("a fee that rounds", func(t *testing.T) {
		t.Parallel()
		price, amount, rate := decimal.MustFromString("0.123456789012"), decimal.MustFromString("2.00001778"), decimal.MustFromString("0.003")
		assert.Equal(t, amount.Mul(price).Mul(rate).String(), calculateExchangeFee(price, amount, rate).String(), "calculateExchangeFee should round a fee as sizing does")
	})
}

func TestPlaceOrder(t *testing.T) {
	t.Parallel()
	bot := &engine.Engine{}

	em := engine.NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err, "NewExchangeByName must not error")
	exch = testexch.OfflineIfMocked(exch)

	exch.SetDefaults()
	exchB := exch.GetBase()
	exchB.States = currencystate.NewCurrencyStates()
	err = em.Add(exch)
	require.NoError(t, err, "Add exchange must not error")
	bot.OrderManager, err = engine.SetupOrderManager(em, &engine.CommunicationManager{}, &bot.ServicesWG, &gctconfig.OrderManager{})
	require.NoError(t, err, "SetupOrderManager must not error")
	err = bot.OrderManager.Start(t.Context())
	require.NoError(t, err, "Start must not error")

	e := Exchange{}
	_, err = e.placeOrder(t.Context(), decimal.NewFromInt(1), decimal.NewFromInt(1), decimal.Zero, false, true, nil, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)
	f := &fill.Fill{
		Base: &event.Base{},
	}
	_, err = e.placeOrder(t.Context(), decimal.NewFromInt(1), decimal.NewFromInt(1), decimal.Zero, false, true, f, bot.OrderManager)
	assert.ErrorIs(t, err, gctcommon.ErrExchangeNameNotSet)

	f.Exchange = testExchange
	require.NoError(t, exch.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error")

	_, err = e.placeOrder(t.Context(), decimal.NewFromInt(1), decimal.NewFromInt(1), decimal.Zero, false, true, f, bot.OrderManager)
	assert.ErrorIs(t, err, gctorder.ErrPairIsEmpty)

	f.CurrencyPair = currency.NewBTCUSDT()
	f.AssetType = asset.Spot
	f.Direction = gctorder.Buy
	id, err := e.placeOrder(t.Context(), decimal.NewFromInt(1), decimal.NewFromInt(1), decimal.Zero, false, true, f, bot.OrderManager)
	require.NoError(t, err, "placeOrder must not error")
	placed, err := bot.OrderManager.GetByExchangeAndID(testExchange, id)
	require.NoError(t, err, "GetByExchangeAndID must not error")
	assert.Equal(t, 1.0, placed.QuoteAmount, "quote amount should be the order's value")
	assert.Equal(t, id, placed.ClientOrderID, "client order ID should be the order's ID")
	_, err = e.placeOrder(t.Context(), decimal.NewFromInt(1), decimal.NewFromInt(1), decimal.Zero, true, true, f, bot.OrderManager)
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty)

	// the exchanges that need a quote amount or a client order ID
	for _, name := range []string{"bybit", "gate", "htx", "kucoin", "lbank"} {
		exch, err := em.NewExchangeByName(name)
		require.NoErrorf(t, err, "NewExchangeByName must not error for %s", name)
		exch.SetDefaults()
		require.NoErrorf(t, em.Add(exch), "Add must not error for %s", name)
		for a, sides := range map[asset.Item][]gctorder.Side{asset.Spot: {gctorder.Buy, gctorder.Sell}, asset.Futures: {gctorder.Long, gctorder.Short}} {
			for _, side := range sides {
				t.Run("simulated "+a.String()+" "+side.Lower()+" on "+name, func(t *testing.T) {
					t.Parallel()
					f := &fill.Fill{Base: &event.Base{Exchange: name, Time: time.Now(), CurrencyPair: currency.NewBTCUSDT(), AssetType: a}, Direction: side}
					id, err := e.placeOrder(t.Context(), decimal.MustFromFloat(1.005), decimal.MustFromFloat(0.012345678), decimal.NewFromInt(1), false, false, f, bot.OrderManager)
					require.NoError(t, err, "placeOrder must not error")
					placed, err := bot.OrderManager.GetByExchangeAndID(name, id)
					require.NoError(t, err, "GetByExchangeAndID must not error")
					assert.Equal(t, 0.01240740639, placed.QuoteAmount, "quote amount should be the order's value without its fee")
					assert.Equal(t, id, placed.ClientOrderID, "client order ID should be the order's ID")
				})
			}
		}
	}
}

func TestExecuteOrder(t *testing.T) {
	t.Parallel()
	bot := &engine.Engine{}

	em := engine.NewExchangeManager()
	const testExchange = "binanceus"
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err, "NewExchangeByName must not error")
	exch = testexch.OfflineIfMocked(exch)
	exch.SetDefaults()
	exchB := exch.GetBase()
	exchB.States = currencystate.NewCurrencyStates()
	err = em.Add(exch)
	require.NoError(t, err, "ExchangeManager.Add exchange must not error")
	bot.OrderManager, err = engine.SetupOrderManager(em, &engine.CommunicationManager{}, &bot.ServicesWG, &gctconfig.OrderManager{})
	require.NoError(t, err, "engine.SetupOrderManager must not error")
	err = bot.OrderManager.Start(t.Context())
	require.NoError(t, err, "OrderManager.Start must not error")

	p := currency.NewBTCUSDT()
	a := asset.Spot
	require.NoError(t, exchB.CurrencyPairs.SetAssetEnabled(a, true), "SetAssetEnabled must not error")
	_, err = exch.UpdateOrderbook(t.Context(), p, a)
	require.NoError(t, err, "UpdateOrderbook must not error")
	f := &binanceus.Exchange{}
	f.Name = testExchange
	cs := Settings{
		Exchange:            f,
		UseRealOrders:       false,
		Pair:                p,
		Asset:               a,
		MakerFee:            decimal.MustFromFloat(0.01),
		TakerFee:            decimal.MustFromFloat(0.01),
		MaximumSlippageRate: decimal.NewFromInt(1),
	}
	e := Exchange{}
	ev := &event.Base{
		Exchange:     testExchange,
		Time:         time.Now(),
		Interval:     gctkline.FifteenMin,
		CurrencyPair: p,
		AssetType:    a,
	}
	o := &order.Order{
		Base:           ev,
		Direction:      gctorder.Buy,
		Amount:         decimal.NewFromInt(10),
		AllocatedFunds: decimal.NewFromInt(1337),
		ClosePrice:     decimal.NewFromInt(1),
	}

	item := &gctkline.Item{
		Exchange: testExchange,
		Pair:     p,
		Asset:    a,
		Interval: 0,
		Candles: []gctkline.Candle{
			{
				Close: 1,
				High:  1,
				Low:   1,
				Time:  time.Now(),
			},
		},
	}
	d := &kline.DataFromKline{
		Base: &data.Base{},
		Item: item,
	}
	err = d.Load()
	assert.NoError(t, err)

	_, err = d.Next()
	assert.NoError(t, err)

	_, err = e.ExecuteOrder(o, d, bot.OrderManager, &fakeFund{})
	assert.ErrorIs(t, err, errNoCurrencySettingsFound)

	cs.UseRealOrders = true
	cs.CanUseExchangeLimits = true
	o.Direction = gctorder.Sell
	e.CurrencySettings = []Settings{cs}
	_, err = e.ExecuteOrder(o, d, bot.OrderManager, &fakeFund{})
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty)

	o.LiquidatingPosition = true
	_, err = e.ExecuteOrder(o, d, bot.OrderManager, &fakeFund{})
	assert.NoError(t, err)

	o.AssetType = asset.Futures
	e.CurrencySettings[0].Asset = asset.Futures
	_, err = e.ExecuteOrder(o, d, bot.OrderManager, &fakeFund{})
	assert.NoError(t, err)

	o.LiquidatingPosition = false
	o.Amount = decimal.Zero
	o.AssetType = asset.Spot
	e.CurrencySettings[0].Asset = asset.Spot
	e.CurrencySettings[0].UseRealOrders = false
	_, err = e.ExecuteOrder(o, d, bot.OrderManager, &fakeFund{})
	assert.ErrorIs(t, err, gctorder.ErrAmountIsInvalid)
}

func TestExecuteOrderBuySellSizeLimit(t *testing.T) {
	t.Parallel()
	bot := &engine.Engine{}
	em := engine.NewExchangeManager()
	const testExchange = "BTC Markets"
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err, "NewExchangeByName must not error")
	exch = testexch.OfflineIfMocked(exch)
	exch.SetDefaults()
	exchB := exch.GetBase()
	exchB.CurrencyPairs = currency.PairsManager{
		UseGlobalFormat: true,
		RequestFormat: &currency.PairFormat{
			Uppercase: true,
			Delimiter: currency.DashDelimiter,
		},
		Pairs: map[asset.Item]*currency.PairStore{
			asset.Spot: {
				AssetEnabled: true,
			},
		},
	}
	exchB.States = currencystate.NewCurrencyStates()
	err = em.Add(exch)
	require.NoError(t, err, "Add exchange must not error")
	bot.OrderManager, err = engine.SetupOrderManager(em, &engine.CommunicationManager{}, &bot.ServicesWG, &gctconfig.OrderManager{})
	require.NoError(t, err, "SetupOrderManager must not error")
	err = bot.OrderManager.Start(t.Context())
	require.NoError(t, err, "Start must not error")

	p := currency.NewPair(currency.BTC, currency.AUD)
	a := asset.Spot
	_, err = exch.UpdateOrderbook(t.Context(), p, a)
	require.NoError(t, err, "UpdateOrderbook must not error")

	err = exch.UpdateOrderExecutionLimits(t.Context(), asset.Spot)
	require.NoError(t, err, "UpdateOrderExecutionLimits must not error")

	l, err := exch.GetOrderExecutionLimits(a, p)
	require.NoError(t, err, "GetOrderExecutionLimits must not error")

	f := &btcmarkets.Exchange{}
	f.Name = testExchange
	cs := Settings{
		Exchange:      f,
		UseRealOrders: false,
		Pair:          p,
		Asset:         a,
		MakerFee:      decimal.MustFromFloat(0.01),
		TakerFee:      decimal.MustFromFloat(0.01),
		BuySide: MinMax{
			MaximumSize: decimal.MustFromFloat(0.01),
		},
		SellSide: MinMax{
			MaximumSize: decimal.MustFromFloat(0.1),
		},
		MaximumSlippageRate: decimal.NewFromInt(1),
		Limits:              l,
	}
	e := Exchange{
		CurrencySettings: []Settings{cs},
	}
	ev := &event.Base{
		Exchange:     testExchange,
		Time:         time.Now(),
		Interval:     gctkline.FifteenMin,
		CurrencyPair: p,
		AssetType:    a,
	}
	o := &order.Order{
		Base:           ev,
		Direction:      gctorder.Buy,
		Amount:         decimal.NewFromInt(10),
		AllocatedFunds: decimal.NewFromInt(1337),
	}

	d := &kline.DataFromKline{
		Base: &data.Base{},
		Item: &gctkline.Item{
			Exchange: testExchange,
			Pair:     p,
			Asset:    asset.Spot,
			Interval: gctkline.FifteenMin,
			Candles: []gctkline.Candle{
				{
					Close:  1,
					High:   1,
					Low:    1,
					Volume: 1,
					Time:   time.Now(),
				},
			},
		},
	}
	err = d.Load()
	require.NoError(t, err, "Load must not error")

	_, err = d.Next()
	require.NoError(t, err, "Next must not error")

	_, err = e.ExecuteOrder(o, d, bot.OrderManager, &fakeFund{})
	assert.ErrorIs(t, err, errExceededPortfolioLimit)

	o = &order.Order{
		Base:           ev,
		Direction:      gctorder.Buy,
		Amount:         decimal.NewFromInt(10),
		AllocatedFunds: decimal.NewFromInt(1337),
	}
	cs.BuySide.MaximumSize = decimal.Zero
	cs.BuySide.MinimumSize = decimal.MustFromFloat(0.01)
	e.CurrencySettings = []Settings{cs}
	_, err = e.ExecuteOrder(o, d, bot.OrderManager, &fakeFund{})
	assert.NoError(t, err, "ExecuteOrder should not error when limitReducedAmount adjusted to 0.99999999, direction BUY {MinimumSize:0.01 MaximumSize:0 MaximumTotal:0}")

	o = &order.Order{
		Base:           ev,
		Direction:      gctorder.Sell,
		Amount:         decimal.NewFromInt(10),
		AllocatedFunds: decimal.NewFromInt(1337),
	}
	cs.SellSide.MaximumSize = decimal.Zero
	cs.SellSide.MinimumSize = decimal.MustFromFloat(0.01)
	e.CurrencySettings = []Settings{cs}
	_, err = e.ExecuteOrder(o, d, bot.OrderManager, &fakeFund{})
	assert.NoError(t, err, "ExecuteOrder should not error when limitReducedAmount adjusted to 0.99999999, direction SELL {MinimumSize:0.01 MaximumSize:0 MaximumTotal:0}")

	o = &order.Order{
		Base:           ev,
		Direction:      gctorder.Sell,
		Amount:         decimal.MustFromFloat(0.5),
		AllocatedFunds: decimal.NewFromInt(1337),
	}
	cs.SellSide.MaximumSize = decimal.Zero
	cs.SellSide.MinimumSize = decimal.NewFromInt(1)
	e.CurrencySettings = []Settings{cs}
	_, err = e.ExecuteOrder(o, d, bot.OrderManager, &fakeFund{})
	assert.ErrorIs(t, err, errExceededPortfolioLimit)

	o = &order.Order{
		Base:           ev,
		Direction:      gctorder.Sell,
		Amount:         decimal.MustFromFloat(0.02),
		AllocatedFunds: decimal.MustFromFloat(0.01337),
		ClosePrice:     decimal.MustFromFloat(1337),
	}
	cs.SellSide.MaximumSize = decimal.Zero
	cs.SellSide.MinimumSize = decimal.MustFromFloat(0.01)

	cs.UseRealOrders = true
	cs.CanUseExchangeLimits = true
	o.Direction = gctorder.Sell

	e.CurrencySettings = []Settings{cs}
	_, err = e.ExecuteOrder(o, d, bot.OrderManager, &fakeFund{})
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty)

	spotOrder := func(side gctorder.Side, amount int64) *order.Order {
		return &order.Order{
			Base:            &event.Base{Exchange: testExchange, CurrencyPair: p, AssetType: a},
			Direction:       side,
			Amount:          decimal.NewFromInt(amount),
			AllocatedFunds:  decimal.NewFromInt(4),
			ClosePrice:      decimal.NewFromInt(1),
			ClosingPosition: side == gctorder.Sell,
		}
	}
	for _, tc := range []struct {
		name          string
		side          gctorder.Side
		amount        int64
		useRealOrders bool
		expected      gctorder.Side
		err           error
		base          string
		quote         string
	}{
		{name: "buy under the minimum size", side: gctorder.Buy, amount: 1, expected: gctorder.CouldNotBuy, err: errExceededPortfolioLimit, base: "10", quote: "5"},
		{name: "sell under the minimum size", side: gctorder.Sell, amount: 1, expected: gctorder.CouldNotSell, err: errExceededPortfolioLimit, base: "5", quote: "10"},
		{name: "real buy under the minimum size", side: gctorder.Buy, amount: 1, useRealOrders: true, expected: gctorder.CouldNotBuy, err: errExceededPortfolioLimit, base: "10", quote: "1"},
		{name: "real sell under the minimum size", side: gctorder.Sell, amount: 1, useRealOrders: true, expected: gctorder.CouldNotSell, err: errExceededPortfolioLimit, base: "1", quote: "10"},
		{name: "buy that cannot be placed", side: gctorder.Buy, amount: 2, expected: gctorder.CouldNotBuy, err: engine.ErrNilSubsystem, base: "10", quote: "5"},
		{name: "sell that cannot be placed", side: gctorder.Sell, amount: 2, expected: gctorder.CouldNotSell, err: engine.ErrNilSubsystem, base: "5", quote: "10"},
		{name: "real buy that returns an error", side: gctorder.Buy, amount: 2, useRealOrders: true, expected: gctorder.CouldNotBuy, err: exchange.ErrCredentialsAreEmpty, base: "10", quote: "1"},
		{name: "real sell that returns an error", side: gctorder.Sell, amount: 2, useRealOrders: true, expected: gctorder.CouldNotSell, err: exchange.ErrCredentialsAreEmpty, base: "1", quote: "10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			limits := MinMax{MinimumSize: decimal.NewFromInt(2)}
			e := Exchange{CurrencySettings: []Settings{{
				Exchange: f, Pair: p, Asset: a, BuySide: limits, SellSide: limits, Limits: l,
				UseRealOrders: tc.useRealOrders, CanUseExchangeLimits: true, SkipCandleVolumeFitting: true, MaximumSlippageRate: decimal.NewFromInt(1),
			}}}
			var om *engine.OrderManager
			if tc.useRealOrders {
				om = bot.OrderManager
			}
			funds := newReservedPair(t, tc.side, decimal.NewFromInt(9)) // 4 for this order and 5 for another
			resp, err := e.ExecuteOrder(spotOrder(tc.side, tc.amount), d, om, funds)
			require.ErrorIs(t, err, tc.err, "ExecuteOrder must return the expected error")
			assert.Equal(t, tc.expected, resp.GetDirection(), "ExecuteOrder should report that the order was not placed")
			assert.Equal(t, tc.base, funds.BaseAvailable().String(), "available base currency should be correct")
			assert.Equal(t, tc.quote, funds.QuoteAvailable().String(), "available quote currency should be correct")
		})
	}

	// these run one at a time, as they submit their orders to the same order manager
	for _, tc := range []struct {
		name  string
		side  gctorder.Side
		base  string
		quote string
	}{
		{name: "buy reduced to fit the candle's volume", side: gctorder.Buy, base: "10.99999999", quote: "8.9900000101"},
		{name: "sell reduced to fit the candle's volume", side: gctorder.Sell, base: "9.00000001", quote: "10.9899999901"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := Exchange{CurrencySettings: []Settings{{Exchange: f, Pair: p, Asset: a, TakerFee: decimal.MustFromFloat(0.01), MaximumSlippageRate: decimal.NewFromInt(1)}}}
			funds := newReservedPair(t, tc.side, decimal.NewFromInt(4))
			resp, err := e.ExecuteOrder(spotOrder(tc.side, 2), d, bot.OrderManager, funds)
			require.NoError(t, err, "ExecuteOrder must not error")
			assert.Equal(t, "0.99999999", resp.GetAmount().String(), "ExecuteOrder should return the amount placed")
			assert.Equal(t, "0.0099999999", resp.GetExchangeFee().String(), "ExecuteOrder should return the fee of the amount placed")
			assert.Equal(t, tc.base, funds.BaseAvailable().String(), "available base currency should be correct")
			assert.Equal(t, tc.quote, funds.QuoteAvailable().String(), "available quote currency should be correct")
		})
	}

	t.Run("an order that cannot be paid for", func(t *testing.T) {
		t.Parallel()
		e := Exchange{CurrencySettings: []Settings{{Exchange: f, Pair: p, Asset: a, SkipCandleVolumeFitting: true, MaximumSlippageRate: decimal.NewFromInt(1)}}}
		_, err := e.ExecuteOrder(spotOrder(gctorder.Buy, 2), d, bot.OrderManager, (*funding.SpotPair)(nil))
		assert.ErrorIs(t, err, funding.ErrNilPair, "ExecuteOrder should return the error of paying for the order")
	})
}

func TestApplySlippageToPrice(t *testing.T) {
	t.Parallel()
	resp, err := applySlippageToPrice(gctorder.Buy, decimal.NewFromInt(1), decimal.MustFromFloat(0.9))
	assert.NoError(t, err)

	if !resp.Equal(decimal.MustFromFloat(1.1)) {
		t.Errorf("received: %v, expected: %v", resp, decimal.MustFromFloat(1.1))
	}

	resp, err = applySlippageToPrice(gctorder.Sell, decimal.NewFromInt(1), decimal.MustFromFloat(0.9))
	assert.NoError(t, err)

	if !resp.Equal(decimal.MustFromFloat(0.9)) {
		t.Errorf("received: %v, expected: %v", resp, decimal.MustFromFloat(0.9))
	}

	resp, err = applySlippageToPrice(gctorder.Sell, decimal.NewFromInt(1), decimal.Zero)
	assert.NoError(t, err)

	if !resp.Equal(decimal.MustFromFloat(1)) {
		t.Errorf("received: %v, expected: %v", resp, decimal.MustFromFloat(1))
	}

	_, err = applySlippageToPrice(gctorder.UnknownSide, decimal.NewFromInt(1), decimal.MustFromFloat(0.9))
	assert.ErrorIs(t, err, gctorder.ErrSideIsInvalid)
}

func TestReduceAmountToFitPortfolioLimit(t *testing.T) {
	t.Parallel()
	initialPrice := decimal.NewFromInt(100)
	initialAmount := decimal.NewFromInt(10).Div(initialPrice)
	portfolioAdjustedTotal := initialAmount.Mul(initialPrice)
	adjustedPrice := decimal.NewFromInt(1000)
	amount := decimal.NewFromInt(2)
	finalAmount := reduceAmountToFitPortfolioLimit(adjustedPrice, amount, portfolioAdjustedTotal, gctorder.Buy)
	if !finalAmount.Mul(adjustedPrice).Equal(portfolioAdjustedTotal) {
		t.Errorf("expected value %v to match portfolio total %v", finalAmount.Mul(adjustedPrice), portfolioAdjustedTotal)
	}
	finalAmount = reduceAmountToFitPortfolioLimit(adjustedPrice, decimal.NewFromInt(133333333337), portfolioAdjustedTotal, gctorder.Sell)
	if finalAmount != portfolioAdjustedTotal {
		t.Errorf("expected value %v to match portfolio total %v", finalAmount, portfolioAdjustedTotal)
	}
	finalAmount = reduceAmountToFitPortfolioLimit(adjustedPrice, decimal.NewFromInt(1), portfolioAdjustedTotal, gctorder.Sell)
	if !finalAmount.Equal(decimal.NewFromInt(1)) {
		t.Errorf("expected value %v to match portfolio total %v", finalAmount, portfolioAdjustedTotal)
	}
}

func TestVerifyOrderWithinLimits(t *testing.T) {
	t.Parallel()
	err := verifyOrderWithinLimits(nil, decimal.Zero, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	err = verifyOrderWithinLimits(&fill.Fill{}, decimal.Zero, nil)
	assert.ErrorIs(t, err, errNilCurrencySettings)

	err = verifyOrderWithinLimits(&fill.Fill{}, decimal.Zero, &Settings{})
	assert.ErrorIs(t, err, errInvalidDirection)

	f := &fill.Fill{
		Direction: gctorder.Buy,
	}
	err = verifyOrderWithinLimits(f, decimal.Zero, &Settings{})
	assert.NoError(t, err)

	s := &Settings{
		BuySide: MinMax{
			MinimumSize: decimal.NewFromInt(1),
			MaximumSize: decimal.NewFromInt(1),
		},
	}
	f.Base = &event.Base{}
	err = verifyOrderWithinLimits(f, decimal.MustFromFloat(0.5), s)
	assert.ErrorIs(t, err, errExceededPortfolioLimit)

	f.Direction = gctorder.Buy
	err = verifyOrderWithinLimits(f, decimal.NewFromInt(2), s)
	assert.ErrorIs(t, err, errExceededPortfolioLimit)

	f.Direction = gctorder.Sell
	s.SellSide = MinMax{
		MinimumSize: decimal.NewFromInt(1),
		MaximumSize: decimal.NewFromInt(1),
	}
	err = verifyOrderWithinLimits(f, decimal.MustFromFloat(0.5), s)
	assert.ErrorIs(t, err, errExceededPortfolioLimit)

	f.Direction = gctorder.Sell
	err = verifyOrderWithinLimits(f, decimal.NewFromInt(2), s)
	assert.ErrorIs(t, err, errExceededPortfolioLimit)
}

// newReservedPair returns a pair that holds 10 of each currency, with an amount of the one that side spends reserved
func newReservedPair(tb testing.TB, side gctorder.Side, reserved decimal.Decimal) *funding.SpotPair {
	tb.Helper()
	ten := decimal.NewFromInt(10)
	base, err := funding.CreateItem(testExchange, asset.Spot, currency.BTC, ten, decimal.Zero)
	require.NoError(tb, err, "CreateItem must not error")
	quote, err := funding.CreateItem(testExchange, asset.Spot, currency.USDT, ten, decimal.Zero)
	require.NoError(tb, err, "CreateItem must not error")
	pair, err := funding.CreatePair(base, quote)
	require.NoError(tb, err, "CreatePair must not error")
	require.NoError(tb, pair.Reserve(reserved, side), "Reserve must not error")
	return pair
}

func TestReleaseReservedFunds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		side        gctorder.Side
		asset       asset.Item
		liquidating bool
		realOrders  bool
		allocated   int64
		base        string
		quote       string
		reasons     int
	}{
		{name: "spot buy", side: gctorder.Buy, asset: asset.Spot, allocated: 4, base: "10", quote: "10"},
		{name: "spot sell", side: gctorder.Sell, asset: asset.Spot, allocated: 4, base: "10", quote: "10"},
		{name: "more than is reserved", side: gctorder.Buy, asset: asset.Spot, allocated: 5, base: "10", quote: "6", reasons: 1},
		{name: "liquidation", side: gctorder.Sell, asset: asset.Spot, liquidating: true, allocated: 4, base: "6", quote: "10"},
		{name: "real order", side: gctorder.Sell, asset: asset.Spot, realOrders: true, allocated: 4, base: "6", quote: "10"},
		{name: "futures", side: gctorder.Buy, asset: asset.Futures, allocated: 4, base: "10", quote: "6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			funds := newReservedPair(t, tc.side, decimal.NewFromInt(4))
			f := &fill.Fill{Base: &event.Base{AssetType: tc.asset}}
			releaseReservedFunds(f, funds, &order.Order{Base: f.Base, Direction: tc.side, AllocatedFunds: decimal.NewFromInt(tc.allocated), LiquidatingPosition: tc.liquidating}, tc.realOrders)
			assert.Equal(t, tc.base, funds.BaseAvailable().String(), "available base currency should be correct")
			assert.Equal(t, tc.quote, funds.QuoteAvailable().String(), "available quote currency should be correct")
			assert.Len(t, f.Base.Reasons, tc.reasons, "a release that fails should give its reason")
		})
	}

	t.Run("no funds", func(t *testing.T) {
		t.Parallel()
		f := &fill.Fill{Base: &event.Base{AssetType: asset.Spot, Reasons: []string{"refused"}}}
		o := &order.Order{Base: f.Base, Direction: gctorder.Buy}
		releaseReservedFunds(f, nil, o, false)
		assert.Equal(t, []string{"refused"}, f.Base.Reasons, "releaseReservedFunds should do nothing without funds")
		releaseReservedFunds(f, (*funding.SpotPair)(nil), o, false)
		assert.Equal(t, []string{"refused", funding.ErrNilPair.Error()}, f.Base.Reasons, "releaseReservedFunds should add the reason it released nothing")
	})
}

func TestAllocateFundsPostOrder(t *testing.T) {
	t.Parallel()
	err := allocateFundsPostOrder(nil, nil, decimal.Zero, decimal.Zero, decimal.Zero, decimal.Zero)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	f := &fill.Fill{
		Base: &event.Base{
			AssetType: asset.Spot,
		},
		Direction: gctorder.Buy,
	}
	err = allocateFundsPostOrder(f, nil, decimal.Zero, decimal.Zero, decimal.Zero, decimal.Zero)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	for _, tc := range []struct {
		name      string
		side      gctorder.Side
		allocated int64
		amount    float64
		price     int64
		fee       float64
		base      string
		quote     string
		err       string
	}{
		{name: "buy with everything allocated", side: gctorder.Buy, allocated: 1, amount: 1, price: 1, base: "11", quote: "6"},
		{name: "sell of everything allocated", side: gctorder.Sell, allocated: 1, amount: 1, price: 1, base: "6", quote: "11"},
		{name: "buy", side: gctorder.Buy, allocated: 4, amount: 0.4, price: 2, fee: 0.1, base: "10.4", quote: "9.1"},
		{name: "bid", side: gctorder.Bid, allocated: 4, amount: 0.4, price: 2, fee: 0.1, base: "10.4", quote: "9.1"},
		{name: "sell", side: gctorder.Sell, allocated: 4, amount: 0.4, price: 2, fee: 0.1, base: "9.6", quote: "10.7"},
		{name: "ask", side: gctorder.Ask, allocated: 4, amount: 0.4, price: 2, fee: 0.1, base: "9.6", quote: "10.7"},
		{name: "buy with more than is reserved", side: gctorder.Buy, allocated: 5, amount: 0.4, price: 2, fee: 0.1, base: "10", quote: "6", err: "cannot allocate funds"},
		{name: "sell worth no more than its fee", side: gctorder.Sell, allocated: 4, amount: 0.4, price: 2, fee: 0.8, base: "9.6", quote: "10", err: "amount received less than or equal to zero"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			funds := newReservedPair(t, tc.side, decimal.NewFromInt(4))
			spotFill := &fill.Fill{Base: &event.Base{AssetType: asset.Spot}, Direction: tc.side}
			err := allocateFundsPostOrder(spotFill, funds, decimal.NewFromInt(tc.allocated), decimal.MustFromFloat(tc.amount), decimal.NewFromInt(tc.price), decimal.MustFromFloat(tc.fee))
			if tc.err == "" {
				require.NoError(t, err, "allocateFundsPostOrder must not error")
			} else {
				require.ErrorContains(t, err, tc.err, "allocateFundsPostOrder must return the expected error")
			}
			assert.Equal(t, tc.base, funds.BaseAvailable().String(), "available base currency should be correct")
			assert.Equal(t, tc.quote, funds.QuoteAvailable().String(), "available quote currency should be correct")
		})
	}

	one := decimal.NewFromInt(1)
	t.Run("a spot order without a side", func(t *testing.T) {
		t.Parallel()
		err := allocateFundsPostOrder(&fill.Fill{Base: &event.Base{AssetType: asset.Spot}, Direction: gctorder.DoNothing}, &fakeFund{}, one, one, one, decimal.Zero)
		assert.ErrorIs(t, err, common.ErrInvalidDataType, "allocateFundsPostOrder should return the expected error")
	})
	t.Run("a futures order without collateral", func(t *testing.T) {
		t.Parallel()
		err := allocateFundsPostOrder(&fill.Fill{Base: &event.Base{AssetType: asset.Futures}, Direction: gctorder.Short}, &funding.SpotPair{}, one, one, one, decimal.Zero)
		assert.ErrorIs(t, err, funding.ErrNotCollateral, "allocateFundsPostOrder should return the expected error")
	})

	f.AssetType = asset.Futures
	f.SetDirection(gctorder.Short)
	item3, err := funding.CreateItem(testExchange, asset.Futures, currency.BTC, decimal.NewFromInt(1337), decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")

	item4, err := funding.CreateItem(testExchange, asset.Futures, currency.USDT, decimal.NewFromInt(1337), decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")

	err = item3.Reserve(one)
	require.NoError(t, err, "Reserve must not error")

	err = item4.Reserve(one)
	require.NoError(t, err, "Reserve must not error")

	collateralPair, err := funding.CreateCollateral(item3, item4)
	require.NoError(t, err, "CreateCollateral must not error")

	err = allocateFundsPostOrder(f, collateralPair, one, one, one, decimal.Zero)
	require.NoError(t, err, "allocateFundsPostOrder must not error")

	f.SetDirection(gctorder.Long)
	err = allocateFundsPostOrder(f, collateralPair, one, one, one, decimal.Zero)
	assert.NoError(t, err, "allocateFundsPostOrder should not error")

	f.AssetType = asset.Margin
	err = allocateFundsPostOrder(f, collateralPair, one, one, one, decimal.Zero)
	assert.ErrorIs(t, err, common.ErrInvalidDataType)
}
