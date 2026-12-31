package portfolio

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/common"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/exchange"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/compliance"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/holdings"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/risk"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/size"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/event"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/fill"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/kline"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/order"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/signal"
	"github.com/thrasher-corp/gocryptotrader/backtester/funding"
	gctcommon "github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/binance"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	gctkline "github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	gctorder "github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

const testExchange = "binance"

var leet = decimal.NewFromInt(1337)

// newPortfolio returns a portfolio that trades BTC-USDT as an asset, and an event for that pair
func newPortfolio(a asset.Item) (*Portfolio, *event.Base) {
	ev := &event.Base{Exchange: testExchange, CurrencyPair: currency.NewBTCUSDT(), AssetType: a}
	return &Portfolio{exchangeAssetPairPortfolioSettings: map[key.ExchangeAssetPair]*Settings{
		key.NewExchangeAssetPair(testExchange, a, ev.Pair()): {HoldingsSnapshots: make(map[int64]*holdings.Holding)},
	}}, ev
}

func TestReset(t *testing.T) {
	t.Parallel()
	p := &Portfolio{
		exchangeAssetPairPortfolioSettings: make(map[key.ExchangeAssetPair]*Settings),
	}
	err := p.Reset()
	assert.NoError(t, err)

	if p.exchangeAssetPairPortfolioSettings == nil {
		t.Error("expected a map")
	}

	p = nil
	err = p.Reset()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestSetup(t *testing.T) {
	t.Parallel()
	_, err := Setup(nil, nil, decimal.NewFromInt(-1))
	assert.ErrorIs(t, err, errSizeManagerUnset)

	_, err = Setup(&size.Size{}, nil, decimal.NewFromInt(-1))
	assert.ErrorIs(t, err, errNegativeRiskFreeRate)

	_, err = Setup(&size.Size{}, nil, decimal.NewFromInt(1))
	assert.ErrorIs(t, err, errRiskManagerUnset)

	var p *Portfolio
	p, err = Setup(&size.Size{}, &risk.Risk{}, decimal.NewFromInt(1))
	assert.NoError(t, err)

	if !p.riskFreeRate.Equal(decimal.NewFromInt(1)) {
		t.Error("expected 1")
	}
}

func TestSetupCurrencySettingsMap(t *testing.T) {
	t.Parallel()
	p := &Portfolio{}
	err := p.SetCurrencySettingsMap(nil)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	err = p.SetCurrencySettingsMap(&exchange.Settings{})
	assert.ErrorIs(t, err, errExchangeUnset)

	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff})
	assert.ErrorIs(t, err, errAssetUnset)

	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot})
	assert.ErrorIs(t, err, errCurrencyPairUnset)

	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: currency.NewBTCUSDT()})
	assert.NoError(t, err)
}

func TestSetHoldingsForTimestamp(t *testing.T) {
	t.Parallel()
	p := &Portfolio{}

	err := p.SetHoldingsForTimestamp(&holdings.Holding{})
	assert.ErrorIs(t, err, errHoldingsNoTimestamp)

	tt := time.Now()

	err = p.SetHoldingsForTimestamp(&holdings.Holding{Timestamp: tt})
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: currency.NewBTCUSDT()})
	assert.NoError(t, err)

	err = p.SetHoldingsForTimestamp(&holdings.Holding{
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSDT(),
		Timestamp: tt,
	})
	assert.NoError(t, err)

	err = p.SetHoldingsForTimestamp(&holdings.Holding{
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSDT(),
		Timestamp: tt,
	})
	assert.NoError(t, err)

	t.Run("the holdings stored last are the latest", func(t *testing.T) {
		t.Parallel()
		s, err := p.getSettings(testExchange, asset.Spot, currency.NewBTCUSDT())
		require.NoError(t, err, "getSettings must not error")
		// A strategy can date a signal after the next candle, and candles can be from before 1970
		for _, at := range []time.Time{tt.Add(time.Hour), tt, tt, time.Date(1969, 1, 1, 0, 0, 0, 0, time.UTC)} {
			h := &holdings.Holding{Exchange: testExchange, Asset: asset.Spot, Pair: currency.NewBTCUSDT(), Timestamp: at}
			require.NoError(t, p.SetHoldingsForTimestamp(h), "SetHoldingsForTimestamp must not error")
			latest, err := s.GetLatestHoldings()
			require.NoError(t, err, "GetLatestHoldings must not error")
			assert.Same(t, h, latest, "GetLatestHoldings should return the holdings stored last")
		}
	})
}

func TestGetLatestHoldingsForAllCurrencies(t *testing.T) {
	t.Parallel()
	p := &Portfolio{}
	h := p.GetLatestHoldingsForAllCurrencies()
	if len(h) != 0 {
		t.Error("expected 0")
	}
	tt := time.Now()
	err := p.SetHoldingsForTimestamp(&holdings.Holding{
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSDT(),
		Timestamp: tt,
	})
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: currency.NewBTCUSDT()})
	assert.NoError(t, err)

	h = p.GetLatestHoldingsForAllCurrencies()
	if len(h) != 0 {
		t.Errorf("received %v, expected %v", len(h), 0)
	}
	err = p.SetHoldingsForTimestamp(&holdings.Holding{
		Offset:    1,
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSDT(),
		Timestamp: tt,
	})
	assert.NoError(t, err)

	h = p.GetLatestHoldingsForAllCurrencies()
	if len(h) != 1 {
		t.Errorf("received %v, expected %v", len(h), 1)
	}
	err = p.SetHoldingsForTimestamp(&holdings.Holding{
		Offset:    1,
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSDT(),
		Timestamp: tt,
	})
	assert.NoError(t, err)

	h = p.GetLatestHoldingsForAllCurrencies()
	if len(h) != 1 {
		t.Errorf("received %v, expected %v", len(h), 1)
	}

	t.Run("two pairs", func(t *testing.T) {
		t.Parallel()
		err := p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: currency.NewBTCUSD()})
		require.NoError(t, err, "SetCurrencySettingsMap must not error")
		err = p.SetHoldingsForTimestamp(&holdings.Holding{Offset: 1, Exchange: testExchange, Asset: asset.Spot, Pair: currency.NewBTCUSD(), Timestamp: tt})
		require.NoError(t, err, "SetHoldingsForTimestamp must not error")
		assert.Len(t, p.GetLatestHoldingsForAllCurrencies(), 2, "every pair's holdings should be returned")
	})
}

func TestViewHoldingAtTimePeriod(t *testing.T) {
	t.Parallel()
	p := Portfolio{}
	tt := time.Now()
	s := &signal.Signal{
		Base: &event.Base{
			Time:         tt,
			Exchange:     testExchange,
			AssetType:    asset.Spot,
			CurrencyPair: currency.NewBTCUSDT(),
		},
	}
	_, err := p.ViewHoldingAtTimePeriod(s)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: currency.NewBTCUSDT()})
	assert.NoError(t, err)

	_, err = p.ViewHoldingAtTimePeriod(s)
	assert.ErrorIs(t, err, errNoHoldings)

	err = p.SetHoldingsForTimestamp(&holdings.Holding{
		Offset:    1,
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSDT(),
		Timestamp: tt,
	})
	assert.NoError(t, err)

	err = p.SetHoldingsForTimestamp(&holdings.Holding{
		Offset:    2,
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSDT(),
		Timestamp: tt.Add(time.Hour),
	})
	assert.NoError(t, err)

	var h *holdings.Holding
	h, err = p.ViewHoldingAtTimePeriod(s)
	if err != nil {
		t.Fatal(err)
	}
	if !h.Timestamp.Equal(tt) {
		t.Errorf("expected %v received %v", tt, h.Timestamp)
	}
}

func TestUpdateHoldings(t *testing.T) {
	t.Parallel()
	p := Portfolio{}
	err := p.UpdateHoldings(nil, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	err = p.UpdateHoldings(&kline.Kline{}, nil)
	assert.ErrorIs(t, err, funding.ErrFundsNotFound)

	bc, err := funding.CreateItem(testExchange, asset.Spot, currency.BTC, decimal.NewFromInt(1), decimal.Zero)
	if err != nil {
		t.Fatal(err)
	}
	qc, err := funding.CreateItem(testExchange, asset.Spot, currency.USDT, decimal.NewFromInt(100), decimal.Zero)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := funding.CreatePair(bc, qc)
	assert.NoError(t, err)

	b := &event.Base{}
	err = p.UpdateHoldings(&kline.Kline{
		Base: b,
	}, pair)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	tt := time.Now()
	err = p.SetHoldingsForTimestamp(&holdings.Holding{
		Offset:    1,
		Exchange:  testExchange,
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSDT(),
		Timestamp: tt,
	})
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: currency.NewBTCUSDT()})
	assert.NoError(t, err)

	b.Time = tt
	b.Exchange = testExchange
	b.CurrencyPair = currency.NewBTCUSDT()
	b.AssetType = asset.Spot
	err = p.UpdateHoldings(&kline.Kline{
		Base: b,
	}, pair)
	assert.NoError(t, err)

	t.Run("futures holdings cannot start from a spot pair's funds", func(t *testing.T) {
		t.Parallel()
		p, ev := newPortfolio(asset.USDTMarginedFutures)
		err := p.UpdateHoldings(&kline.Kline{Base: ev}, pair)
		assert.ErrorIs(t, err, funding.ErrNotCollateral, "UpdateHoldings should return the expected error")
	})

	t.Run("a later candle leaves earlier holdings alone", func(t *testing.T) {
		t.Parallel()
		second, third := *b, *b // an event made outside a run has no offset
		second.Time = tt.Add(time.Hour)
		third.Time, third.Offset = tt.Add(2*time.Hour), 3
		for _, later := range []*event.Base{&second, &third} {
			require.NoError(t, p.UpdateHoldings(&kline.Kline{Base: later, Close: leet}, pair), "UpdateHoldings must not error")
		}
		for ev, value := range map[*event.Base]string{b: "100", &second: "1437", &third: "1437"} {
			h, err := p.ViewHoldingAtTimePeriod(&kline.Kline{Base: ev})
			require.NoError(t, err, "ViewHoldingAtTimePeriod must not error")
			assert.Equal(t, ev.GetTime(), h.Timestamp, "each candle should have its own holdings")
			assert.Equal(t, ev.GetOffset(), h.Offset, "holdings should have their candle's offset")
			assert.Equal(t, value, h.TotalValue.String(), "holdings should be valued at their candle's close")
		}
	})
}

func TestGetComplianceManager(t *testing.T) {
	t.Parallel()
	p := Portfolio{}
	_, err := p.getComplianceManager("", asset.Empty, currency.EMPTYPAIR)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: currency.NewBTCUSDT()})
	assert.NoError(t, err)

	var cm *compliance.Manager
	cm, err = p.getComplianceManager(testExchange, asset.Spot, currency.NewBTCUSDT())
	assert.NoError(t, err)

	if cm == nil {
		t.Error("expected not nil")
	}
}

func TestAddComplianceSnapshot(t *testing.T) {
	t.Parallel()
	p := Portfolio{}
	err := p.addComplianceSnapshot(nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	err = p.addComplianceSnapshot(&fill.Fill{
		Base: &event.Base{},
	})
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: currency.NewBTCUSDT()})
	assert.NoError(t, err)

	err = p.addComplianceSnapshot(&fill.Fill{
		Base: &event.Base{
			Exchange:     testExchange,
			CurrencyPair: currency.NewBTCUSDT(),
			AssetType:    asset.Spot,
		},
		Order: &gctorder.Detail{
			Exchange:  testExchange,
			Pair:      currency.NewBTCUSDT(),
			AssetType: asset.Spot,
		},
	})
	assert.NoError(t, err)
}

func TestOnFill(t *testing.T) {
	t.Parallel()
	p := Portfolio{}
	_, err := p.OnFill(nil, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	f := &fill.Fill{
		Base: &event.Base{
			Exchange:     testExchange,
			CurrencyPair: currency.NewBTCUSDT(),
			AssetType:    asset.Spot,
		},
		Order: &gctorder.Detail{
			Exchange:  testExchange,
			Pair:      currency.NewBTCUSDT(),
			AssetType: asset.Spot,
		},
	}
	_, err = p.OnFill(f, nil)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: currency.NewBTCUSDT()})
	assert.NoError(t, err)

	b, err := funding.CreateItem(testExchange, asset.Spot, currency.BTC, decimal.NewFromInt(1), decimal.Zero)
	if err != nil {
		t.Fatal(err)
	}
	q, err := funding.CreateItem(testExchange, asset.Spot, currency.USDT, decimal.NewFromInt(100), decimal.Zero)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := funding.CreatePair(b, q)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.OnFill(f, pair)
	assert.ErrorIs(t, err, errHoldingsNoTimestamp)

	f.Time = time.Now()
	_, err = p.OnFill(f, pair)
	assert.NoError(t, err)

	f.Direction = gctorder.Buy
	_, err = p.OnFill(f, pair)
	assert.NoError(t, err)

	t.Run("futures holdings cannot start from a spot pair's funds", func(t *testing.T) {
		t.Parallel()
		p, ev := newPortfolio(asset.USDTMarginedFutures)
		_, err := p.OnFill(&fill.Fill{Base: ev}, pair)
		assert.ErrorIs(t, err, funding.ErrNotCollateral, "OnFill should return the expected error")
	})

	for _, tc := range []struct {
		name     string
		interval gctkline.Interval
		shift    time.Duration
	}{
		{name: "daily fills", interval: gctkline.OneDay},
		{name: "monthly fills", interval: gctkline.OneMonth},
		{name: "yearly fills", interval: gctkline.OneYear},
		{name: "fills a strategy dated before their candles", interval: gctkline.OneMonth, shift: -time.Hour},
		{name: "fills a strategy dated like the next candle", interval: gctkline.OneDay, shift: gctkline.OneDay.Duration()},
		{name: "fills a strategy dated after the next candle", interval: gctkline.OneMonth, shift: gctkline.ThreeMonth.Duration()},
	} {
		// Events made outside a run have no offset. The fourth fill has no candle, like one that closes a live run.
		for _, offsets := range [][]int64{{0, 0, 0}, {1, 2, 3, 4}} {
			t.Run(fmt.Sprintf("%s add up at offsets %v", tc.name, offsets), func(t *testing.T) {
				t.Parallel()
				p, ev := newPortfolio(asset.Spot)
				ev.Interval = tc.interval
				at := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
				candles := make([]*kline.Kline, 3)
				for i, offset := range offsets {
					ev.Offset, ev.Time = offset, at
					if i < len(candles) {
						candles[i] = &kline.Kline{Base: new(*ev), Close: leet}
						require.NoError(t, p.UpdateHoldings(candles[i], pair), "UpdateHoldings must not error")
					}
					ev.Time = at.Add(tc.shift)
					_, err := p.OnFill(&fill.Fill{Base: new(*ev), Direction: gctorder.Buy, ClosePrice: leet, Order: &gctorder.Detail{Amount: 1, Price: 1337, Fee: 2}}, pair)
					require.NoError(t, err, "OnFill must not error")
					at = tc.interval.End(at)
				}
				for i := range candles {
					h, err := p.ViewHoldingAtTimePeriod(candles[i])
					require.NoError(t, err, "ViewHoldingAtTimePeriod must not error")
					assert.Equal(t, strconv.Itoa(i+1), h.BoughtAmount.String(), "a candle's holdings should include its own fill and no later one")
				}
				h := p.GetLatestHoldingsForAllCurrencies()
				require.Len(t, h, 1, "one pair must have holdings")
				assert.Equal(t, strconv.Itoa(len(offsets)), h[0].BoughtAmount.String(), "every fill's amount should count")
				assert.Equal(t, strconv.Itoa(2*len(offsets)), h[0].TotalFees.String(), "every fill's fee should count")
			})
		}
	}
}

func TestOnSignal(t *testing.T) {
	t.Parallel()
	p := Portfolio{}
	_, err := p.OnSignal(nil, nil, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	b := &event.Base{}
	s := &signal.Signal{
		Base: b,
	}
	_, err = p.OnSignal(s, &exchange.Settings{}, nil)
	assert.ErrorIs(t, err, errSizeManagerUnset)

	p.sizeManager = &size.Size{}

	_, err = p.OnSignal(s, &exchange.Settings{}, nil)
	assert.ErrorIs(t, err, errRiskManagerUnset)

	p.riskManager = &risk.Risk{}

	_, err = p.OnSignal(s, &exchange.Settings{}, nil)
	assert.ErrorIs(t, err, funding.ErrFundsNotFound)

	bc, err := funding.CreateItem(testExchange, asset.Spot, currency.BTC, leet, decimal.Zero)
	if err != nil {
		t.Fatal(err)
	}
	qc, err := funding.CreateItem(testExchange, asset.Spot, currency.USDT, leet, decimal.Zero)
	if err != nil {
		t.Fatal(err)
	}
	funds, err := funding.CreatePair(bc, qc)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.OnSignal(s, &exchange.Settings{}, funds)
	assert.ErrorIs(t, err, errInvalidDirection)

	s.Direction = gctorder.Buy
	_, err = p.OnSignal(s, &exchange.Settings{}, funds)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: currency.NewBTCUSD()})
	assert.NoError(t, err)

	b.Exchange = testExchange
	b.CurrencyPair = currency.NewBTCUSD()
	b.AssetType = asset.Spot
	s = &signal.Signal{
		Base:      b,
		Direction: gctorder.Buy,
	}
	var resp *order.Order
	resp, err = p.OnSignal(s, &exchange.Settings{}, funds)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Reasons) != 2 {
		t.Error("expected issue")
	}

	s.Direction = gctorder.Sell
	_, err = p.OnSignal(s, &exchange.Settings{}, funds)
	assert.NoError(t, err)

	if len(resp.Reasons) != 4 {
		t.Error("expected issue")
	}

	s.Direction = gctorder.MissingData
	_, err = p.OnSignal(s, &exchange.Settings{}, funds)
	assert.NoError(t, err)

	s.Direction = gctorder.Buy
	err = p.SetHoldingsForTimestamp(&holdings.Holding{
		Exchange:  "lol",
		Asset:     asset.Spot,
		Pair:      currency.NewBTCUSD(),
		Timestamp: time.Now(),
		QuoteSize: leet,
	})
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	cs := &exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: currency.NewBTCUSD()}
	err = p.SetCurrencySettingsMap(cs)
	assert.NoError(t, err)

	resp, err = p.OnSignal(s, &exchange.Settings{}, funds)
	assert.NoError(t, err)

	if resp.Direction != gctorder.CouldNotBuy {
		t.Errorf("expected common.CouldNotBuy, received %v", resp.Direction)
	}

	s.ClosePrice = decimal.NewFromInt(10)
	s.Direction = gctorder.Buy
	s.Amount = decimal.NewFromInt(1)
	resp, err = p.OnSignal(s, &exchange.Settings{}, funds)
	assert.NoError(t, err)

	if resp.Amount.IsZero() {
		t.Error("expected an amount to be sized")
	}

	bc, err = funding.CreateItem(testExchange, asset.Futures, currency.BTC, leet, decimal.Zero)
	if err != nil {
		t.Fatal(err)
	}
	qc, err = funding.CreateItem(testExchange, asset.Futures, currency.USD, leet, decimal.Zero)
	if err != nil {
		t.Fatal(err)
	}
	collateralFunds, err := funding.CreateCollateral(bc, qc)
	assert.NoError(t, err)

	s.AssetType = asset.Futures
	cs.Asset = asset.Futures

	err = p.SetCurrencySettingsMap(cs)
	assert.ErrorIs(t, err, gctcommon.ErrNotYetImplemented)

	s.Direction = gctorder.Long
	_, err = p.OnSignal(s, cs, collateralFunds)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	cp := currency.NewBTCUSD()
	_, err = p.getSettings(testExchange, asset.Futures, cp)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	exchangeSettings := &Settings{}
	exchangeSettings.FuturesTracker, err = futures.SetupMultiPositionTracker(&futures.MultiPositionTrackerSetup{
		Exchange:           testExchange,
		Asset:              asset.Futures,
		Pair:               cp,
		Underlying:         currency.USD,
		CollateralCurrency: currency.USD,
		OfflineCalculation: true,
	})
	assert.NoError(t, err)

	err = exchangeSettings.FuturesTracker.TrackNewOrder(&gctorder.Detail{
		Price:         1337,
		Amount:        1337,
		Exchange:      testExchange,
		OrderID:       "1337",
		ClientOrderID: "1337",
		Type:          gctorder.Market,
		Side:          gctorder.Long,
		Status:        gctorder.AnyStatus,
		AssetType:     asset.Futures,
		Date:          time.Now(),
		Pair:          currency.NewBTCUSD(),
	})
	assert.NoError(t, err)

	s.Direction = gctorder.ClosePosition
	_, err = p.OnSignal(s, cs, collateralFunds)
	assert.ErrorIs(t, err, errNoPortfolioSettings)
}

func TestGetLatestHoldings(t *testing.T) {
	t.Parallel()
	s := &Settings{}
	_, err := s.GetLatestHoldings()
	assert.ErrorIs(t, err, errNoHoldings)

	tt := time.Now()
	s.latestHoldings = &holdings.Holding{Timestamp: tt}

	h, err := s.GetLatestHoldings()
	assert.NoError(t, err)

	if !h.Timestamp.Equal(tt) {
		t.Errorf("expected %v, received %v", tt, h.Timestamp)
	}

	for _, tc := range []struct {
		name  string
		first time.Time
		days  int
	}{
		{name: "one snapshot", first: tt, days: 1},
		{name: "two weeks of snapshots up to the start of 1970", first: time.Unix(0, 0).UTC().AddDate(0, 0, -13), days: 14},
	} {
		t.Run(tc.name+" filled in by a caller", func(t *testing.T) {
			t.Parallel()
			s := &Settings{HoldingsSnapshots: make(map[int64]*holdings.Holding)}
			for day := range tc.days {
				at := tc.first.AddDate(0, 0, day)
				s.HoldingsSnapshots[at.UnixNano()] = &holdings.Holding{Timestamp: at}
				h, err := s.GetLatestHoldings()
				require.NoError(t, err, "GetLatestHoldings must not error")
				assert.Equal(t, at, h.Timestamp, "the newest holdings should be returned")
			}
		})
	}
}

func TestGetSnapshotAtTime(t *testing.T) {
	t.Parallel()
	p := Portfolio{}
	b := &event.Base{}
	_, err := p.GetLatestOrderSnapshotForEvent(&kline.Kline{
		Base: b,
	})
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	cp := currency.NewPair(currency.XRP, currency.DOGE)
	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: cp})
	assert.NoError(t, err)

	tt := time.Now()
	s, ok := p.exchangeAssetPairPortfolioSettings[key.NewExchangeAssetPair(testExchange, asset.Spot, cp)]
	if !ok {
		t.Fatal("couldn't get settings")
	}
	err = s.ComplianceManager.AddSnapshot(&compliance.Snapshot{
		Orders: []compliance.SnapshotOrder{
			{
				Order: &gctorder.Detail{
					Exchange:  testExchange,
					AssetType: asset.Spot,
					Pair:      cp,
					Amount:    1337,
				},
			},
		},
	}, false)
	assert.NoError(t, err)

	b.Exchange = testExchange
	b.Time = tt
	b.Interval = gctkline.OneDay
	b.CurrencyPair = cp
	b.AssetType = asset.Spot
	e := &kline.Kline{
		Base: b,
	}

	ss, err := p.GetLatestOrderSnapshotForEvent(e)
	assert.NoError(t, err)

	if len(ss.Orders) != 1 {
		t.Fatal("expected 1")
	}
	if ss.Orders[0].Order.Amount != 1337 {
		t.Error("expected 1")
	}
}

func TestGetLatestSnapshot(t *testing.T) {
	t.Parallel()
	p := Portfolio{}
	_, err := p.GetLatestOrderSnapshots()
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	cp := currency.NewPair(currency.XRP, currency.DOGE)
	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: currency.NewPair(currency.XRP, currency.DOGE)})
	require.NoError(t, err, "SetCurrencySettingsMap must not error")
	s, ok := p.exchangeAssetPairPortfolioSettings[key.NewExchangeAssetPair(testExchange, asset.Spot, cp)]
	if !ok {
		t.Fatal("couldn't get settings")
	}
	err = s.ComplianceManager.AddSnapshot(&compliance.Snapshot{
		Orders: []compliance.SnapshotOrder{
			{
				Order: &gctorder.Detail{
					Exchange:  testExchange,
					AssetType: asset.Spot,
					Pair:      cp,
					Amount:    1337,
				},
			},
		},
	}, false)
	assert.NoError(t, err)

	_, err = p.GetLatestOrderSnapshots()
	assert.NoError(t, err)

	err = s.ComplianceManager.AddSnapshot(&compliance.Snapshot{
		Orders: []compliance.SnapshotOrder{
			{
				Order: &gctorder.Detail{
					Exchange:  testExchange,
					AssetType: asset.Spot,
					Pair:      cp,
					Amount:    1337,
				},
			},
		},
	}, false)
	assert.NoError(t, err)

	ss, err := p.GetLatestOrderSnapshots()
	assert.NoError(t, err)

	if len(ss) != 1 {
		t.Fatal("expected 1")
	}
	if len(ss[0].Orders) != 1 {
		t.Errorf("expected 1, received %v", len(ss[0].Orders))
	}
}

func TestCalculatePNL(t *testing.T) {
	p := &Portfolio{}
	ev := &kline.Kline{
		Base: &event.Base{},
	}
	err := p.UpdatePNL(ev, decimal.Zero)
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	exch := &binance.Exchange{}
	exch.Name = testExchange
	a := asset.Futures
	pair, err := currency.NewPairFromStrings("BTC", "1231")
	assert.NoError(t, err)

	err = p.SetCurrencySettingsMap(&exchange.Settings{
		Exchange:      exch,
		UseRealOrders: false,
		Pair:          pair,
		Asset:         a,
	})
	assert.ErrorIs(t, err, gctcommon.ErrNotYetImplemented)

	tt := time.Now().Add(time.Hour)
	tt0 := time.Now().Add(-time.Hour)
	ev.Exchange = exch.Name
	ev.AssetType = a
	ev.CurrencyPair = pair
	ev.Time = tt0

	err = p.UpdatePNL(ev, decimal.Zero)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	od := &gctorder.Detail{
		Price:     1336,
		Amount:    20,
		Exchange:  exch.Name,
		Side:      gctorder.Short,
		AssetType: a,
		Date:      tt0,
		Pair:      pair,
		OrderID:   "lol",
	}
	mpt, err := futures.SetupMultiPositionTracker(&futures.MultiPositionTrackerSetup{
		Exchange:           testExchange,
		Asset:              ev.AssetType,
		Pair:               ev.Pair(),
		Underlying:         currency.USDT,
		CollateralCurrency: currency.USDT,
		OfflineCalculation: true,
	})
	assert.NoError(t, err)

	s := &Settings{
		FuturesTracker: mpt,
	}

	p.exchangeAssetPairPortfolioSettings = make(map[key.ExchangeAssetPair]*Settings)
	p.exchangeAssetPairPortfolioSettings[key.NewExchangeAssetPair(testExchange, a, pair)] = s
	ev.Close = leet
	err = s.ComplianceManager.AddSnapshot(&compliance.Snapshot{
		Timestamp: tt0,
		Orders: []compliance.SnapshotOrder{
			{
				Order: od,
			},
		},
	}, false)
	assert.NoError(t, err)

	odCp := od.Copy()
	odCp.Price = od.Price - 1
	odCp.Side = gctorder.Long
	err = s.ComplianceManager.AddSnapshot(&compliance.Snapshot{
		Offset:    1,
		Timestamp: tt,
		Orders: []compliance.SnapshotOrder{
			{
				Order: od,
			},
			{
				Order: &odCp,
			},
		},
	}, false)
	assert.NoError(t, err)

	err = s.FuturesTracker.TrackNewOrder(od)
	assert.NoError(t, err)

	err = p.UpdatePNL(ev, decimal.NewFromInt(1))
	assert.NoError(t, err)

	pos := s.FuturesTracker.GetPositions()
	if len(pos) != 1 {
		t.Fatalf("expected one position, received '%v'", len(pos))
	}
	if len(pos[0].PNLHistory) == 0 {
		t.Fatal("expected a pnl entry 😎")
	}
	if !pos[0].UnrealisedPNL.Equal(decimal.NewFromInt(26700)) {
		// 20 orders * $1 difference * 1x leverage
		t.Errorf("expected 26700, received '%v'", pos[0].UnrealisedPNL)
	}
}

func TestTrackFuturesOrder(t *testing.T) {
	t.Parallel()
	p := &Portfolio{}
	_, err := p.TrackFuturesOrder(nil, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	_, err = p.TrackFuturesOrder(&fill.Fill{}, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	fundPair := &funding.SpotPair{}
	_, err = p.TrackFuturesOrder(&fill.Fill{}, fundPair)
	assert.ErrorIs(t, err, gctorder.ErrSubmissionIsNil)

	od := &gctorder.Detail{}
	_, err = p.TrackFuturesOrder(&fill.Fill{
		Order: od,
	}, fundPair)
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	od.AssetType = asset.Futures
	_, err = p.TrackFuturesOrder(&fill.Fill{
		Order: od,
	}, fundPair)
	assert.ErrorIs(t, err, funding.ErrNotCollateral)

	cp := currency.NewBTCUSD()
	od.Pair = cp
	od.Exchange = testExchange
	od.Side = gctorder.Short
	od.AssetType = asset.Futures
	od.Amount = 1
	od.Price = 0
	od.OrderID = od.Exchange
	od.Date = time.Now()
	contract, err := funding.CreateItem(od.Exchange, od.AssetType, od.Pair.Base, decimal.NewFromInt(9999), decimal.Zero)
	assert.NoError(t, err)

	collateral, err := funding.CreateItem(od.Exchange, od.AssetType, od.Pair.Quote, decimal.NewFromInt(9999), decimal.Zero)
	assert.NoError(t, err)

	err = collateral.IncreaseAvailable(decimal.NewFromInt(9999))
	assert.NoError(t, err)

	err = contract.IncreaseAvailable(decimal.NewFromInt(9999))
	assert.NoError(t, err)

	err = collateral.Reserve(leet)
	assert.NoError(t, err)

	err = contract.Reserve(leet)
	assert.NoError(t, err)

	collat, err := funding.CreateCollateral(contract, collateral)
	assert.NoError(t, err)

	_, err = p.TrackFuturesOrder(&fill.Fill{
		Order: od,
	}, collat)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	ff := &binance.Exchange{}
	ff.Name = od.Exchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Futures, Pair: cp})
	assert.ErrorIs(t, err, gctcommon.ErrNotYetImplemented)

	_, err = p.TrackFuturesOrder(&fill.Fill{
		Order: od,
		Base: &event.Base{
			Exchange:     od.Exchange,
			AssetType:    asset.Futures,
			CurrencyPair: cp,
		},
	}, collat)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	od.Side = gctorder.Long
	_, err = p.TrackFuturesOrder(&fill.Fill{
		Order: od,
		Base: &event.Base{
			Exchange:     od.Exchange,
			AssetType:    asset.Futures,
			CurrencyPair: cp,
			Time:         od.Date,
		},
	}, collat)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	_, err = p.TrackFuturesOrder(&fill.Fill{
		Order:      od,
		Liquidated: true,
		Base: &event.Base{
			Exchange:     od.Exchange,
			AssetType:    asset.Futures,
			CurrencyPair: cp,
			Time:         od.Date,
		},
	}, collat)
	assert.ErrorIs(t, err, errNoPortfolioSettings)
}

func TestNextHoldings(t *testing.T) {
	t.Parallel()
	item, err := funding.CreateItem(testExchange, asset.Spot, currency.BTC, leet, decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")
	pair, err := funding.CreatePair(item, item)
	require.NoError(t, err, "CreatePair must not error")

	s := &Settings{}
	_, err = s.nextHoldings(&kline.Kline{Base: &event.Base{AssetType: asset.USDTMarginedFutures}}, pair)
	require.ErrorIs(t, err, funding.ErrNotCollateral, "futures holdings must not start from a spot pair's funds")
	candle := &kline.Kline{Base: &event.Base{Offset: 1, AssetType: asset.Spot}}
	h, err := s.nextHoldings(candle, pair)
	require.NoError(t, err, "nextHoldings must not error")
	assert.Equal(t, int64(1), h.Offset, "the first holdings should belong to the event's candle")
	assert.Equal(t, leet, h.QuoteSize, "the first holdings should start from the funds")

	s.latestHoldings = &holdings.Holding{BoughtAmount: leet, SoldAmount: leet, TotalFees: leet}
	h, err = s.nextHoldings(candle, pair)
	require.NoError(t, err, "nextHoldings must not error")
	assert.Equal(t, s.latestHoldings, h, "later holdings should start from the latest")
	assert.NotSame(t, s.latestHoldings, h, "the last candle should keep its own holdings")
}

func TestHoldingsForEvent(t *testing.T) {
	t.Parallel()
	s := &Settings{}
	ev := &signal.Signal{Base: &event.Base{Offset: 2, AssetType: asset.USDTMarginedFutures}}
	_, err := s.holdingsForEvent(ev, &funding.SpotPair{})
	require.ErrorIs(t, err, funding.ErrNotCollateral, "futures holdings must not start from a spot pair's funds")

	s.latestHoldings = &holdings.Holding{Offset: 2, TotalFees: leet}
	h, err := s.holdingsForEvent(ev, nil)
	require.NoError(t, err, "holdingsForEvent must not error")
	assert.Same(t, s.latestHoldings, h, "an event should update the holdings of its own candle")

	for offset, name := range map[int64]string{
		1: "a liquidation at another pair's earlier candle",
		3: "the close of a live run",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, err := s.holdingsForEvent(&signal.Signal{Base: &event.Base{Offset: offset}}, nil)
			require.NoError(t, err, "holdingsForEvent must not error")
			assert.Equal(t, s.latestHoldings, h, "holdings without a candle should start from the latest")
			assert.NotSame(t, s.latestHoldings, h, "the last candle should keep its own holdings")
		})
	}
}

func TestGetHoldingsForTime(t *testing.T) {
	t.Parallel()
	s := &Settings{
		HoldingsSnapshots: make(map[int64]*holdings.Holding),
	}
	_, err := s.GetHoldingsForTime(time.Now())
	assert.ErrorIs(t, err, errNoHoldings)

	tt := time.Now()
	s.HoldingsSnapshots[tt.UnixNano()] = &holdings.Holding{
		Timestamp: tt,
		Offset:    1337,
	}
	_, err = s.GetHoldingsForTime(time.Unix(1337, 0))
	assert.ErrorIs(t, err, errNoHoldings)

	h, err := s.GetHoldingsForTime(tt)
	assert.NoError(t, err)

	if h.Timestamp.IsZero() && h.Offset != 1337 {
		t.Error("expected set holdings")
	}
}

func TestGetPositions(t *testing.T) {
	t.Parallel()
	p := &Portfolio{}
	_, err := p.GetPositions(nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	ev := &fill.Fill{
		Base: &event.Base{
			Exchange:     testExchange,
			CurrencyPair: currency.NewBTCUSD(),
			AssetType:    asset.Futures,
		},
	}
	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: ev.AssetType, Pair: ev.Pair()})
	assert.ErrorIs(t, err, gctcommon.ErrNotYetImplemented)

	_, err = p.GetPositions(ev)
	assert.ErrorIs(t, err, errNoPortfolioSettings)
}

func TestGetLatestPNLForEvent(t *testing.T) {
	t.Parallel()
	p := &Portfolio{}
	_, err := p.GetLatestPNLForEvent(nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	ev := &fill.Fill{
		Base: &event.Base{
			Exchange:     testExchange,
			CurrencyPair: currency.NewBTCUSD(),
			AssetType:    asset.Futures,
		},
	}
	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: ev.AssetType, Pair: ev.Pair()})
	assert.ErrorIs(t, err, gctcommon.ErrNotYetImplemented)

	_, err = p.GetLatestPNLForEvent(ev)
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	mpt, err := futures.SetupMultiPositionTracker(&futures.MultiPositionTrackerSetup{
		Exchange:           testExchange,
		Asset:              ev.AssetType,
		Pair:               ev.Pair(),
		Underlying:         currency.USDT,
		CollateralCurrency: currency.USDT,
		OfflineCalculation: true,
	})
	require.NoError(t, err, "SetupMultiPositionTracker must not error")
	s := &Settings{
		FuturesTracker: mpt,
	}

	p.exchangeAssetPairPortfolioSettings = make(map[key.ExchangeAssetPair]*Settings)
	p.exchangeAssetPairPortfolioSettings[key.NewExchangeAssetPair(testExchange, asset.Futures, ev.Pair())] = s
	err = s.FuturesTracker.TrackNewOrder(&gctorder.Detail{
		Exchange:  ev.GetExchange(),
		AssetType: ev.AssetType,
		Pair:      ev.Pair(),
		Amount:    1,
		Price:     1,
		OrderID:   "one",
		Date:      time.Now(),
		Side:      gctorder.Buy,
	})
	require.NoError(t, err, "TrackNewOrder must not error")

	latest, err := p.GetLatestPNLForEvent(ev)
	require.NoError(t, err, "GetLatestPNLForEvent must not error")
	assert.NotNil(t, latest, "GetLatestPNLForEvent should return a non-nil result")
}

func TestGetFuturesSettingsFromEvent(t *testing.T) {
	t.Parallel()
	p := &Portfolio{}
	_, err := p.getFuturesSettingsFromEvent(nil)
	require.ErrorIs(t, err, common.ErrNilEvent)

	b := &event.Base{}
	_, err = p.getFuturesSettingsFromEvent(&fill.Fill{
		Base: b,
	})
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	b.Exchange = testExchange
	b.CurrencyPair = currency.NewBTCUSDT()
	b.AssetType = asset.Futures
	ev := &fill.Fill{
		Base: b,
	}
	_, err = p.getFuturesSettingsFromEvent(ev)
	require.ErrorIs(t, err, errNoPortfolioSettings)

	ff := &binance.Exchange{}
	ff.Name = testExchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: ev.AssetType, Pair: ev.Pair()})
	assert.ErrorIs(t, err, gctcommon.ErrNotYetImplemented)

	_, err = p.getFuturesSettingsFromEvent(ev)
	require.ErrorIs(t, err, errNoPortfolioSettings)

	_, err = p.getFuturesSettingsFromEvent(ev)
	require.ErrorIs(t, err, errNoPortfolioSettings)
}

func TestGetUnrealisedPNL(t *testing.T) {
	t.Parallel()
	p := PNLSummary{
		Exchange:           testExchange,
		Asset:              asset.Futures,
		Pair:               currency.NewBTCUSDT(),
		CollateralCurrency: currency.USDT,
		Offset:             1,
		Result: futures.PNLResult{
			Time:                  time.Now(),
			UnrealisedPNL:         leet,
			RealisedPNLBeforeFees: decimal.NewFromInt(1338),
			RealisedPNL:           decimal.NewFromInt(1339),
			Price:                 decimal.NewFromInt(1331),
			Exposure:              decimal.NewFromInt(1332),
			Direction:             gctorder.Short,
			Fee:                   decimal.NewFromInt(1333),
			IsLiquidated:          true,
		},
	}
	result := p.GetUnrealisedPNL()
	if !result.PNL.Equal(p.Result.UnrealisedPNL) {
		t.Errorf("received '%v' expected '%v'", result.PNL, p.Result.UnrealisedPNL)
	}
	if !result.Time.Equal(p.Result.Time) {
		t.Errorf("received '%v' expected '%v'", result.Time, p.Result.Time)
	}
	if !result.Currency.Equal(p.CollateralCurrency) {
		t.Errorf("received '%v' expected '%v'", result.Currency, p.CollateralCurrency)
	}
}

func TestGetRealisedPNL(t *testing.T) {
	t.Parallel()
	p := PNLSummary{
		Exchange:           testExchange,
		Asset:              asset.Futures,
		Pair:               currency.NewBTCUSDT(),
		CollateralCurrency: currency.USDT,
		Offset:             1,
		Result: futures.PNLResult{
			Time:                  time.Now(),
			UnrealisedPNL:         leet,
			RealisedPNLBeforeFees: decimal.NewFromInt(1338),
			RealisedPNL:           decimal.NewFromInt(1339),
			Price:                 decimal.NewFromInt(1331),
			Exposure:              decimal.NewFromInt(1332),
			Direction:             gctorder.Short,
			Fee:                   decimal.NewFromInt(1333),
			IsLiquidated:          true,
		},
	}
	result := p.GetRealisedPNL()
	if !result.PNL.Equal(p.Result.RealisedPNL) {
		t.Errorf("received '%v' expected '%v'", result.PNL, p.Result.RealisedPNL)
	}
	if !result.Time.Equal(p.Result.Time) {
		t.Errorf("received '%v' expected '%v'", result.Time, p.Result.Time)
	}
	if !result.Currency.Equal(p.CollateralCurrency) {
		t.Errorf("received '%v' expected '%v'", result.Currency, p.CollateralCurrency)
	}
}

func TestGetExposure(t *testing.T) {
	t.Parallel()
	p := PNLSummary{
		Exchange:           testExchange,
		Asset:              asset.Futures,
		Pair:               currency.NewBTCUSDT(),
		CollateralCurrency: currency.USDT,
		Offset:             1,
		Result: futures.PNLResult{
			Time:                  time.Now(),
			UnrealisedPNL:         leet,
			RealisedPNLBeforeFees: decimal.NewFromInt(1338),
			RealisedPNL:           decimal.NewFromInt(1339),
			Price:                 decimal.NewFromInt(1331),
			Exposure:              decimal.NewFromInt(1332),
			Direction:             gctorder.Short,
			Fee:                   decimal.NewFromInt(1333),
			IsLiquidated:          true,
		},
	}
	if !p.GetExposure().Equal(p.Result.Exposure) {
		t.Errorf("received '%v' expected '%v'", p.GetExposure(), p.Result.Exposure)
	}
}

func TestGetCollateralCurrency(t *testing.T) {
	t.Parallel()
	p := PNLSummary{
		Exchange:           testExchange,
		Asset:              asset.Futures,
		Pair:               currency.NewBTCUSDT(),
		CollateralCurrency: currency.USDT,
		Offset:             1,
		Result: futures.PNLResult{
			Time:                  time.Now(),
			UnrealisedPNL:         leet,
			RealisedPNLBeforeFees: decimal.NewFromInt(1338),
			RealisedPNL:           decimal.NewFromInt(1339),
			Price:                 decimal.NewFromInt(1331),
			Exposure:              decimal.NewFromInt(1332),
			Direction:             gctorder.Short,
			Fee:                   decimal.NewFromInt(1333),
			IsLiquidated:          true,
		},
	}
	result := p.GetCollateralCurrency()
	if !result.Equal(p.CollateralCurrency) {
		t.Errorf("received '%v' expected '%v'", result, p.CollateralCurrency)
	}
}

func TestGetDirection(t *testing.T) {
	t.Parallel()
	p := PNLSummary{
		Exchange:           testExchange,
		Asset:              asset.Futures,
		Pair:               currency.NewBTCUSDT(),
		CollateralCurrency: currency.USDT,
		Offset:             1,
		Result: futures.PNLResult{
			Time:                  time.Now(),
			UnrealisedPNL:         leet,
			RealisedPNLBeforeFees: decimal.NewFromInt(1338),
			RealisedPNL:           decimal.NewFromInt(1339),
			Price:                 decimal.NewFromInt(1331),
			Exposure:              decimal.NewFromInt(1332),
			Direction:             gctorder.Short,
			Fee:                   decimal.NewFromInt(1333),
			IsLiquidated:          true,
		},
	}
	if p.GetDirection() != p.Result.Direction {
		t.Errorf("received '%v' expected '%v'", p.GetDirection(), p.Result.Direction)
	}
}

func TestCannotPurchase(t *testing.T) {
	t.Parallel()
	_, err := cannotPurchase(nil, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	s := &signal.Signal{
		Base: &event.Base{},
	}
	_, err = cannotPurchase(s, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	o := &order.Order{
		Base: &event.Base{},
	}
	s.Direction = gctorder.Buy
	result, err := cannotPurchase(s, o)
	require.NoError(t, err, "cannotPurchase must not error")
	assert.Equal(t, gctorder.CouldNotBuy, result.Direction)

	s.Direction = gctorder.Sell
	result, err = cannotPurchase(s, o)
	require.NoError(t, err, "cannotPurchase must not error")
	assert.Equal(t, gctorder.CouldNotSell, result.Direction)

	s.Direction = gctorder.Short
	result, err = cannotPurchase(s, o)
	require.NoError(t, err, "cannotPurchase must not error")
	assert.Equal(t, gctorder.CouldNotShort, result.Direction)

	s.Direction = gctorder.Long
	result, err = cannotPurchase(s, o)
	require.NoError(t, err, "cannotPurchase must not error")
	assert.Equal(t, gctorder.CouldNotLong, result.Direction)

	s.Direction = gctorder.UnknownSide
	result, err = cannotPurchase(s, o)
	require.NoError(t, err, "cannotPurchase must not error")
	assert.Equal(t, gctorder.DoNothing, result.Direction)
}

func TestCreateLiquidationOrdersForExchange(t *testing.T) {
	t.Parallel()

	p := &Portfolio{}
	_, err := p.CreateLiquidationOrdersForExchange(nil, nil)
	require.ErrorIs(t, err, common.ErrNilEvent)

	b := &event.Base{}

	ev := &kline.Kline{
		Base: b,
	}
	_, err = p.CreateLiquidationOrdersForExchange(ev, nil)
	require.ErrorIs(t, err, gctcommon.ErrNilPointer)

	funds := &funding.FundManager{}
	_, err = p.CreateLiquidationOrdersForExchange(ev, funds)
	require.NoError(t, err)

	ff := &binance.Exchange{}
	ff.Name = testExchange
	cp := currency.NewBTCUSDT()
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Futures, Pair: cp})
	assert.ErrorIs(t, err, gctcommon.ErrNotYetImplemented)

	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: ff, Asset: asset.Spot, Pair: cp})
	assert.NoError(t, err)

	ev.Exchange = ff.Name
	_, err = p.CreateLiquidationOrdersForExchange(ev, funds)
	require.NoError(t, err)

	_, err = p.getSettings(ff.Name, asset.Futures, cp)
	require.ErrorIs(t, err, errNoPortfolioSettings)

	od := &gctorder.Detail{
		Exchange:  ff.Name,
		AssetType: asset.Futures,
		Pair:      cp,
		Side:      gctorder.Long,
		OrderID:   "lol",
		Date:      time.Now(),
		Amount:    1337,
		Price:     1337,
	}

	mpt, err := futures.SetupMultiPositionTracker(&futures.MultiPositionTrackerSetup{
		Exchange:           testExchange,
		Asset:              od.AssetType,
		Pair:               cp,
		Underlying:         currency.USDT,
		CollateralCurrency: currency.USDT,
		OfflineCalculation: true,
	})
	assert.NoError(t, err)

	settings := &Settings{
		FuturesTracker: mpt,
	}

	err = settings.FuturesTracker.TrackNewOrder(od)
	assert.NoError(t, err)

	p.exchangeAssetPairPortfolioSettings = make(map[key.ExchangeAssetPair]*Settings)
	p.exchangeAssetPairPortfolioSettings[key.NewExchangeAssetPair(testExchange, asset.Spot, ev.Pair())] = settings

	ev.Exchange = ff.Name
	ev.AssetType = asset.Futures
	ev.CurrencyPair = cp
	_, err = p.CreateLiquidationOrdersForExchange(ev, funds)
	require.NoError(t, err)

	// spot order
	item, err := funding.CreateItem(ff.Name, asset.Spot, currency.BTC, decimal.Zero, decimal.Zero)
	require.NoError(t, err)

	err = funds.AddItem(item)
	require.NoError(t, err)

	err = item.IncreaseAvailable(leet)
	require.NoError(t, err)

	orders, err := p.CreateLiquidationOrdersForExchange(ev, funds)
	require.NoError(t, err)

	if len(orders) != 1 {
		t.Errorf("expected one order generated, received '%v'", len(orders))
	}
}

func TestGetPositionStatus(t *testing.T) {
	t.Parallel()
	p := PNLSummary{
		Result: futures.PNLResult{
			Status: gctorder.Rejected,
		},
	}
	status := p.GetPositionStatus()
	if gctorder.Rejected != status {
		t.Errorf("expected '%v' received '%v'", gctorder.Rejected, status)
	}
}

func TestCheckLiquidationStatus(t *testing.T) {
	t.Parallel()
	p := &Portfolio{}
	err := p.CheckLiquidationStatus(nil, nil, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	ev := &kline.Kline{
		Base: &event.Base{},
	}
	err = p.CheckLiquidationStatus(ev, nil, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	item := asset.Futures
	pair := currency.NewBTCUSDT()
	contract, err := funding.CreateItem(testExchange, item, pair.Base, decimal.NewFromInt(100), decimal.Zero)
	assert.NoError(t, err)

	collateral, err := funding.CreateItem(testExchange, item, pair.Quote, decimal.NewFromInt(100), decimal.Zero)
	assert.NoError(t, err)

	collat, err := funding.CreateCollateral(contract, collateral)
	assert.NoError(t, err)

	err = p.CheckLiquidationStatus(ev, collat, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	pnl := &PNLSummary{}
	err = p.CheckLiquidationStatus(ev, collat, pnl)
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	pnl.Asset = asset.Futures
	ev.AssetType = asset.Futures
	ev.Exchange = testExchange
	ev.CurrencyPair = pair
	exch := &binance.Exchange{}
	exch.Name = ev.Exchange
	err = p.SetCurrencySettingsMap(&exchange.Settings{Exchange: exch, Asset: asset.Futures, Pair: pair})
	assert.ErrorIs(t, err, gctcommon.ErrNotYetImplemented)

	_, err = p.getSettings(ev.Exchange, ev.AssetType, ev.Pair())
	assert.ErrorIs(t, err, errNoPortfolioSettings)

	od := &gctorder.Detail{
		Price:     1336,
		Amount:    20,
		Exchange:  exch.Name,
		Side:      gctorder.Short,
		AssetType: ev.AssetType,
		Date:      time.Now(),
		Pair:      pair,
		OrderID:   "lol",
	}
	mpt, err := futures.SetupMultiPositionTracker(&futures.MultiPositionTrackerSetup{
		Exchange:           testExchange,
		Asset:              ev.AssetType,
		Pair:               ev.Pair(),
		Underlying:         currency.USDT,
		CollateralCurrency: currency.USDT,
		OfflineCalculation: true,
	})
	assert.NoError(t, err)

	settings := &Settings{
		FuturesTracker: mpt,
	}

	err = settings.FuturesTracker.TrackNewOrder(od)
	assert.NoError(t, err)

	p.exchangeAssetPairPortfolioSettings = make(map[key.ExchangeAssetPair]*Settings)
	p.exchangeAssetPairPortfolioSettings[key.NewExchangeAssetPair(testExchange, asset.Futures, ev.Pair())] = settings
	err = p.CheckLiquidationStatus(ev, collat, pnl)
	assert.NoError(t, err)
}

func TestSetHoldingsForEvent(t *testing.T) {
	t.Parallel()
	p := &Portfolio{}
	err := p.SetHoldingsForEvent(nil, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	item, err := funding.CreateItem(testExchange, asset.Spot, currency.BTC, decimal.Zero, decimal.Zero)
	assert.NoError(t, err)

	cp, err := funding.CreatePair(item, item)
	assert.NoError(t, err)

	err = p.SetHoldingsForEvent(cp.FundReader(), nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	err = p.SetHoldingsForEvent(cp.FundReader(), nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	tt := time.Now()
	ev := &signal.Signal{
		Base: &event.Base{
			Exchange:     testExchange,
			CurrencyPair: currency.NewPair(currency.BTC, currency.BTC),
			AssetType:    asset.Spot,
			Time:         tt,
		},
	}
	f := &binance.Exchange{}
	f.SetDefaults()
	err = p.SetCurrencySettingsMap(&exchange.Settings{
		Exchange: f,
		Pair:     ev.Pair(),
		Asset:    ev.AssetType,
	})
	assert.NoError(t, err)

	err = p.SetHoldingsForEvent(cp.FundReader(), ev)
	assert.NoError(t, err)

	err = p.SetHoldingsForTimestamp(&holdings.Holding{
		Item:      currency.BTC,
		Pair:      ev.Pair(),
		Asset:     ev.AssetType,
		Exchange:  ev.Exchange,
		Timestamp: tt,
	})
	assert.NoError(t, err)

	err = p.SetHoldingsForEvent(cp.FundReader(), ev)
	assert.NoError(t, err)

	base, err := funding.CreateItem(testExchange, asset.Spot, currency.BTC, decimal.NewFromInt(3), decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")
	quote, err := funding.CreateItem(testExchange, asset.Spot, currency.USDT, decimal.NewFromInt(100), decimal.Zero)
	require.NoError(t, err, "CreateItem must not error")
	spot, err := funding.CreatePair(base, quote)
	require.NoError(t, err, "CreatePair must not error")
	collateral, err := funding.CreateCollateral(base, quote)
	require.NoError(t, err, "CreateCollateral must not error")

	t.Run("futures holdings cannot start from a spot pair's funds", func(t *testing.T) {
		t.Parallel()
		p, ev := newPortfolio(asset.USDTMarginedFutures)
		err := p.SetHoldingsForEvent(spot, &signal.Signal{Base: ev})
		assert.ErrorIs(t, err, funding.ErrNotCollateral, "SetHoldingsForEvent should return the expected error")
	})

	for _, tc := range []struct {
		name   string
		offset int64
		at     time.Time
	}{
		{name: "a fill dated after its candle", offset: 1, at: tt.Add(time.Minute)},
		{name: "a fill without an offset but with its candle's date", at: tt},
	} {
		t.Run(tc.name+" updates the candle's holdings", func(t *testing.T) {
			t.Parallel()
			p, ev := newPortfolio(asset.Spot)
			ev.Offset, ev.Time = tc.offset, tc.at
			candle := &holdings.Holding{Offset: tc.offset, Exchange: testExchange, Asset: asset.Spot, Pair: ev.Pair(), Timestamp: tt}
			require.NoError(t, p.SetHoldingsForTimestamp(candle), "SetHoldingsForTimestamp must not error")
			require.NoError(t, p.SetHoldingsForEvent(spot, &signal.Signal{Base: ev}), "SetHoldingsForEvent must not error")
			assert.Equal(t, "100", candle.QuoteSize.String(), "the candle's holdings should get the funds left")
		})
	}

	first := time.Date(2024, 1, 1, 0, 0, 0, 500, time.UTC)
	last, closing := first.Add(time.Hour), first.Add(2*time.Hour)
	for _, tc := range []struct {
		name      string
		asset     asset.Item
		funds     funding.IFundReader
		firstFill time.Time
		at        time.Time
	}{
		{name: "a spot close without a fill", asset: asset.Spot, funds: spot, firstFill: first, at: closing},
		{name: "a spot close without a fill when an earlier fill has its date", asset: asset.Spot, funds: spot, firstFill: closing, at: closing},
		{name: "a spot close without a fill dated just before the last fill", asset: asset.Spot, funds: spot, firstFill: first, at: last.Add(-time.Nanosecond)},
		{name: "a futures close without a fill", asset: asset.USDTMarginedFutures, funds: collateral, firstFill: first, at: closing},
	} {
		// Code outside GCT can leave the offsets out
		for _, offsets := range [][]int64{{0, 0, 0}, {1, 2, 3}} {
			t.Run(fmt.Sprintf("%s keeps the totals at offsets %v", tc.name, offsets), func(t *testing.T) {
				t.Parallel()
				p, ev := newPortfolio(tc.asset)
				ev.Offset, ev.Time = offsets[2], tc.at
				earlier := holdings.Holding{Offset: offsets[0], Exchange: testExchange, Asset: tc.asset, Pair: ev.Pair(), Timestamp: tc.firstFill, TotalFees: decimal.NewFromInt(2)}
				latest := earlier
				latest.Offset, latest.Timestamp, latest.TotalFees = offsets[1], last, decimal.NewFromInt(4)
				before := latest
				for _, h := range []*holdings.Holding{&earlier, &latest} {
					require.NoError(t, p.SetHoldingsForTimestamp(h), "SetHoldingsForTimestamp must not error")
				}
				require.NoError(t, p.SetHoldingsForEvent(tc.funds, &signal.Signal{Base: ev, ClosePrice: leet}), "SetHoldingsForEvent must not error")
				h := p.GetLatestHoldingsForAllCurrencies()
				require.Len(t, h, 1, "one pair must have holdings")
				assert.Equal(t, ev.GetOffset(), h[0].Offset, "the latest holdings should be the close's")
				assert.Equal(t, ev.GetTime(), h[0].Timestamp, "the latest holdings should have the close's date")
				assert.Equal(t, "4", h[0].TotalFees.String(), "every fee should still count")
				assert.Equal(t, "3", h[0].BaseSize.String(), "the base size should come from the funds")
				assert.Equal(t, "100", h[0].QuoteSize.String(), "the quote size should come from the funds")
				assert.Equal(t, "4111", h[0].TotalValue.String(), "the holdings should be valued at the closing price")
				assert.Equal(t, before, latest, "the last candle should keep its own holdings")
				ev.Time = last
				kept, err := p.ViewHoldingAtTimePeriod(&signal.Signal{Base: ev})
				require.NoError(t, err, "ViewHoldingAtTimePeriod must not error")
				assert.Equal(t, before, *kept, "the last candle's holdings should still be found by its date")
			})
		}
	}
}
