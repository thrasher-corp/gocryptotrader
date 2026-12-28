package size

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/exchange"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/event"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/order"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/signal"
	gctcommon "github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/binance"
	gctorder "github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func TestSizingAccuracy(t *testing.T) {
	t.Parallel()
	globalMinMax := exchange.MinMax{
		MaximumSize:  decimal.NewFromInt(1),
		MaximumTotal: decimal.NewFromInt(10),
	}
	sizer := Size{
		BuySide:  globalMinMax,
		SellSide: globalMinMax,
	}
	price := decimal.NewFromInt(10)
	availableFunds := decimal.NewFromInt(11)
	feeRate := decimal.MustFromFloat(0.02)
	buyLimit := decimal.NewFromInt(1)
	amountWithoutFee, _, err := sizer.calculateBuySize(price, availableFunds, feeRate, buyLimit, &globalMinMax)
	assert.NoError(t, err)

	totalWithFee := price.Mul(amountWithoutFee).Add(globalMinMax.MaximumTotal.Mul(feeRate))
	if !totalWithFee.Equal(globalMinMax.MaximumTotal) {
		t.Errorf("expected %v received %v", globalMinMax.MaximumTotal, totalWithFee)
	}
}

func TestSizingOverMaxSize(t *testing.T) {
	t.Parallel()
	globalMinMax := exchange.MinMax{
		MaximumSize:  decimal.MustFromFloat(0.5),
		MaximumTotal: decimal.NewFromInt(1337),
	}
	sizer := Size{
		BuySide:  globalMinMax,
		SellSide: globalMinMax,
	}
	price := decimal.NewFromInt(1338)
	availableFunds := decimal.NewFromInt(1338)
	feeRate := decimal.MustFromFloat(0.02)
	buyLimit := decimal.NewFromInt(1)
	amount, _, err := sizer.calculateBuySize(price, availableFunds, feeRate, buyLimit, &globalMinMax)
	assert.NoError(t, err)

	if amount.GreaterThan(globalMinMax.MaximumSize) {
		t.Error("greater than max")
	}
}

func TestSizingUnderMinSize(t *testing.T) {
	t.Parallel()
	globalMinMax := exchange.MinMax{
		MinimumSize:  decimal.NewFromInt(1),
		MaximumSize:  decimal.NewFromInt(2),
		MaximumTotal: decimal.NewFromInt(1337),
	}
	sizer := Size{
		BuySide:  globalMinMax,
		SellSide: globalMinMax,
	}
	price := decimal.NewFromInt(1338)
	availableFunds := decimal.NewFromInt(1338)
	feeRate := decimal.MustFromFloat(0.02)
	buyLimit := decimal.NewFromInt(1)
	_, _, err := sizer.calculateBuySize(price, availableFunds, feeRate, buyLimit, &globalMinMax)
	assert.ErrorIs(t, err, errLessThanMinimum)
}

func TestMaximumBuySizeEqualZero(t *testing.T) {
	t.Parallel()
	globalMinMax := exchange.MinMax{
		MinimumSize:  decimal.NewFromInt(1),
		MaximumTotal: decimal.NewFromInt(1437),
	}
	sizer := Size{
		BuySide:  globalMinMax,
		SellSide: globalMinMax,
	}
	price := decimal.NewFromInt(1338)
	availableFunds := decimal.NewFromInt(13380)
	feeRate := decimal.MustFromFloat(0.02)
	buyLimit := decimal.NewFromInt(1)
	amount, _, err := sizer.calculateBuySize(price, availableFunds, feeRate, buyLimit, &globalMinMax)
	if amount != buyLimit || err != nil {
		t.Errorf("expected: %v, received %v, err: %+v", buyLimit, amount, err)
	}
}

func TestMaximumSellSizeEqualZero(t *testing.T) {
	t.Parallel()
	globalMinMax := exchange.MinMax{
		MinimumSize:  decimal.NewFromInt(1),
		MaximumTotal: decimal.NewFromInt(1437),
	}
	sizer := Size{
		BuySide:  globalMinMax,
		SellSide: globalMinMax,
	}
	price := decimal.NewFromInt(1338)
	availableFunds := decimal.NewFromInt(13380)
	feeRate := decimal.MustFromFloat(0.02)
	sellLimit := decimal.NewFromInt(1)
	amount, _, err := sizer.calculateSellSize(price, availableFunds, feeRate, sellLimit, &globalMinMax)
	if amount != sellLimit || err != nil {
		t.Errorf("expected: %v, received %v, err: %+v", sellLimit, amount, err)
	}
}

func TestSizingErrors(t *testing.T) {
	t.Parallel()
	globalMinMax := exchange.MinMax{
		MinimumSize:  decimal.NewFromInt(1),
		MaximumSize:  decimal.NewFromInt(2),
		MaximumTotal: decimal.NewFromInt(1337),
	}
	sizer := Size{
		BuySide:  globalMinMax,
		SellSide: globalMinMax,
	}
	price := decimal.NewFromInt(1338)
	availableFunds := decimal.Zero
	feeRate := decimal.MustFromFloat(0.02)
	buyLimit := decimal.NewFromInt(1)
	_, _, err := sizer.calculateBuySize(price, availableFunds, feeRate, buyLimit, &globalMinMax)
	assert.ErrorIs(t, err, errNoFunds)
}

func TestCalculateSellSize(t *testing.T) {
	t.Parallel()
	globalMinMax := exchange.MinMax{
		MinimumSize:  decimal.NewFromInt(1),
		MaximumSize:  decimal.NewFromInt(2),
		MaximumTotal: decimal.NewFromInt(1337),
	}
	sizer := Size{
		BuySide:  globalMinMax,
		SellSide: globalMinMax,
	}
	price := decimal.NewFromInt(1338)
	availableFunds := decimal.Zero
	feeRate := decimal.MustFromFloat(0.02)
	sellLimit := decimal.NewFromInt(1)
	_, _, err := sizer.calculateSellSize(price, availableFunds, feeRate, sellLimit, &globalMinMax)
	assert.ErrorIs(t, err, errNoFunds)

	availableFunds = decimal.NewFromInt(1337)
	_, _, err = sizer.calculateSellSize(price, availableFunds, feeRate, sellLimit, &globalMinMax)
	assert.ErrorIs(t, err, errLessThanMinimum)

	price = decimal.NewFromInt(12)
	availableFunds = decimal.NewFromInt(1339)
	amount, fee, err := sizer.calculateSellSize(price, availableFunds, feeRate, sellLimit, &globalMinMax)
	assert.NoError(t, err)

	if !amount.Equal(sellLimit) {
		t.Errorf("received '%v' expected '%v'", amount, sellLimit)
	}
	if !amount.Mul(price).Mul(feeRate).Equal(fee) {
		t.Errorf("received '%v' expected '%v'", amount.Mul(price).Mul(feeRate), fee)
	}
}

func TestSizeOrder(t *testing.T) {
	t.Parallel()
	s := Size{}
	_, _, err := s.SizeOrder(nil, decimal.Zero, nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	o := &order.Order{
		Base: &event.Base{
			Offset:         1,
			Exchange:       "binance",
			Time:           time.Now(),
			CurrencyPair:   currency.NewBTCUSDT(),
			UnderlyingPair: currency.NewBTCUSDT(),
			AssetType:      asset.Spot,
		},
	}
	cs := &exchange.Settings{}
	_, _, err = s.SizeOrder(o, decimal.Zero, cs)
	assert.ErrorIs(t, err, errNoFunds)

	_, _, err = s.SizeOrder(o, decimal.NewFromInt(1337), cs)
	assert.ErrorIs(t, err, errCannotAllocate)

	o.Direction = gctorder.Buy
	_, _, err = s.SizeOrder(o, decimal.NewFromInt(1337), cs)
	assert.ErrorIs(t, err, errCannotAllocate)

	o.ClosePrice = decimal.NewFromInt(1)
	s.BuySide.MaximumSize = decimal.NewFromInt(1)
	s.BuySide.MinimumSize = decimal.NewFromInt(1)
	_, _, err = s.SizeOrder(o, decimal.NewFromInt(1337), cs)
	assert.NoError(t, err)

	o.Amount = decimal.NewFromInt(1)
	o.Direction = gctorder.Sell
	_, _, err = s.SizeOrder(o, decimal.NewFromInt(1337), cs)
	assert.NoError(t, err)

	s.SellSide.MaximumSize = decimal.NewFromInt(1)
	s.SellSide.MinimumSize = decimal.NewFromInt(1)
	_, _, err = s.SizeOrder(o, decimal.NewFromInt(1337), cs)
	assert.NoError(t, err)

	o.Direction = gctorder.ClosePosition
	_, _, err = s.SizeOrder(o, decimal.NewFromInt(1337), cs)
	assert.NoError(t, err)

	// spot futures sizing
	o.FillDependentEvent = &signal.Signal{
		Base:               o.Base,
		MatchesOrderAmount: true,
		ClosePrice:         decimal.NewFromInt(1337),
	}
	exch := binance.Exchange{}
	// TODO adjust when Binance futures wrappers are implemented
	cs.Exchange = &exch
	_, _, err = s.SizeOrder(o, decimal.NewFromInt(1337), cs)
	assert.ErrorIs(t, err, gctcommon.ErrNotYetImplemented)

	o.ClosePrice = decimal.NewFromInt(1000000000)
	o.Amount = decimal.NewFromInt(1000000000)
	_, _, err = s.SizeOrder(o, decimal.NewFromInt(1337), cs)
	assert.ErrorIs(t, err, gctcommon.ErrNotYetImplemented)
}

func TestCalculateAmount(t *testing.T) {
	t.Parallel()
	var (
		minimumSize  = exchange.MinMax{MinimumSize: decimal.NewFromInt(1)}
		maximumSize  = exchange.MinMax{MaximumSize: decimal.NewFromInt(2)}
		maximumTotal = exchange.MinMax{MaximumTotal: decimal.NewFromInt(200)}
		minimumTwo   = exchange.MinMax{MinimumSize: decimal.NewFromInt(2)}
	)
	for _, tc := range []struct {
		name      string
		direction gctorder.Side
		price     float64 // 100 when unset
		zeroPrice bool
		available float64
		preset    float64
		buyLimit  float64
		sellLimit float64
		fee       float64
		currency  exchange.MinMax
		portfolio exchange.MinMax
		expected  string
		err       error
	}{
		{name: "pre-set buy without limits", direction: gctorder.Buy, available: 1000, preset: 5, expected: "5"},
		{name: "pre-set buy at the maximum size", direction: gctorder.Buy, available: 1000, preset: 2, fee: 0.01, currency: maximumSize, expected: "2"},
		{name: "pre-set buy whose fee brings it to the maximum total", direction: gctorder.Buy, available: 1000, preset: 1.6, fee: 0.25, portfolio: maximumTotal, expected: "1.6"},
		{name: "pre-set buy whose fee is over the maximum total", direction: gctorder.Buy, available: 1000, preset: 2, fee: 0.01, portfolio: maximumTotal, expected: "1.98"},
		{name: "pre-set buy over the currency's maximum size", direction: gctorder.Buy, available: 1000, preset: 5, currency: maximumSize, expected: "2"},
		{name: "pre-set buy over the portfolio's maximum size", direction: gctorder.Buy, available: 1000, preset: 5, portfolio: maximumSize, expected: "2"},
		{name: "pre-set buy over the currency's maximum total", direction: gctorder.Buy, available: 1000, preset: 5, currency: maximumTotal, expected: "2"},
		{name: "pre-set buy over the portfolio's maximum total", direction: gctorder.Buy, available: 1000, preset: 5, portfolio: maximumTotal, expected: "2"},
		{name: "pre-set buy at the minimum size", direction: gctorder.Buy, available: 1000, preset: 1, currency: minimumSize, expected: "1"},
		{name: "pre-set buy under the currency's minimum size", direction: gctorder.Buy, available: 1000, preset: 0.5, currency: minimumSize, err: errLessThanMinimum},
		{name: "pre-set buy under the portfolio's minimum size", direction: gctorder.Buy, available: 1000, preset: 0.5, portfolio: minimumSize, err: errLessThanMinimum},
		{name: "pre-set buy over the available funds", direction: gctorder.Buy, available: 300, preset: 5, expected: "3"},
		{name: "pre-set buy whose fee is over the available funds", direction: gctorder.Buy, available: 500, preset: 5, fee: 0.01, expected: "4.95"},
		{name: "pre-set long", direction: gctorder.Long, available: 1000, preset: 1, currency: maximumSize, expected: "1"},
		{name: "pre-set long over a maximum", direction: gctorder.Long, available: 1000, preset: 5, currency: maximumSize, expected: "2"},
		{name: "pre-set long whose fee is over the maximum total", direction: gctorder.Long, available: 1000, preset: 2, fee: 0.01, portfolio: maximumTotal, expected: "1.98"},
		{name: "pre-set short", direction: gctorder.Short, available: 1000, preset: 1, currency: maximumSize, expected: "1"},
		{name: "pre-set short over a maximum", direction: gctorder.Short, available: 1000, preset: 5, currency: maximumSize, expected: "2"},
		{name: "pre-set sell of part of the holding", direction: gctorder.Sell, available: 10, preset: 1, fee: 0.01, expected: "1"},
		{name: "pre-set sell of the whole holding", direction: gctorder.Sell, available: 10, preset: 10, fee: 0.01, expected: "10"},
		{name: "pre-set sell over the holding", direction: gctorder.Sell, available: 10, preset: 11, expected: "10"},
		{name: "pre-set sell at the maximum total before its fee", direction: gctorder.Sell, available: 10, preset: 2, fee: 0.01, portfolio: maximumTotal, expected: "2"},
		{name: "pre-set sell over a maximum", direction: gctorder.Sell, available: 10, preset: 5, portfolio: maximumTotal, expected: "2"},
		{name: "pre-set sell under a minimum", direction: gctorder.Sell, available: 10, preset: 0.5, portfolio: minimumSize, err: errLessThanMinimum},
		{name: "pre-set close of part of the position", direction: gctorder.ClosePosition, available: 10, preset: 1, expected: "1"},
		{name: "pre-set close over the position", direction: gctorder.ClosePosition, available: 10, preset: 11, expected: "10"},
		{name: "pre-set close is not limited", direction: gctorder.ClosePosition, available: 10, preset: 5, currency: maximumSize, portfolio: maximumTotal, expected: "5"},
		{name: "pre-set close over the position with a fee", direction: gctorder.ClosePosition, available: 10, preset: 11, fee: 0.01, expected: "10"},
		{name: "close of the whole position", direction: gctorder.ClosePosition, available: 10, fee: 0.01, expected: "10"},
		{name: "pre-set short at the maximum total before its fee", direction: gctorder.Short, available: 1000, preset: 2, fee: 0.01, portfolio: maximumTotal, expected: "2"},
		{name: "pre-set short over a maximum total", direction: gctorder.Short, available: 1000, preset: 3, fee: 0.01, portfolio: maximumTotal, expected: "1.98"},
		{name: "pre-set short whose fee is over the available funds", direction: gctorder.Short, available: 200, preset: 2, fee: 0.01, portfolio: maximumSize, expected: "1.98"},
		{name: "pre-set short at the minimum size, worth less than the available funds", direction: gctorder.Short, price: 0.5, available: 10, preset: 15, fee: 0.01, portfolio: exchange.MinMax{MinimumSize: decimal.NewFromInt(15)}, expected: "15"},
		{name: "pre-set buy at the minimum size and the maximum total", direction: gctorder.Buy, available: 202.1, preset: 2, fee: 0.01, currency: exchange.MinMax{MinimumSize: decimal.NewFromInt(2), MaximumTotal: decimal.NewFromInt(202)}, expected: "2"},
		{name: "pre-set buy at the maximum size just over the minimum size", direction: gctorder.Buy, available: 1000, preset: 2, fee: 0.01, portfolio: exchange.MinMax{MinimumSize: decimal.MustFromFloat(1.99), MaximumSize: decimal.NewFromInt(2)}, expected: "2"},
		{name: "pre-set buy at the minimum size, costing all the available funds", direction: gctorder.Buy, available: 125, preset: 1, fee: 0.25, currency: minimumSize, expected: "1"},
		{name: "pre-set long at the minimum size, costing all the available funds", direction: gctorder.Long, available: 202, preset: 2, fee: 0.01, currency: minimumTwo, expected: "2"},
		{name: "pre-set sell of the whole holding at the minimum size", direction: gctorder.Sell, available: 1, preset: 1, fee: 0.01, currency: minimumSize, expected: "1"},
		{name: "pre-set buy sized under the portfolio's minimum by the currency's maximum", direction: gctorder.Buy, available: 1000, preset: 5, fee: 0.01, currency: maximumSize, portfolio: exchange.MinMax{MinimumSize: decimal.MustFromFloat(1.99)}, err: errLessThanMinimum},
		{name: "pre-set sell sized under the currency's minimum by the portfolio's maximum", direction: gctorder.Sell, available: 10, preset: 5, fee: 0.01, currency: minimumTwo, portfolio: maximumSize, err: errLessThanMinimum},
		{name: "long sized under the currency's minimum by the portfolio's maximum", direction: gctorder.Long, available: 1000, fee: 0.01, currency: minimumTwo, portfolio: maximumSize, err: errLessThanMinimum},
		{name: "buy sized under the portfolio's minimum by the currency's maximum total", direction: gctorder.Buy, available: 202.1, fee: 0.01, currency: exchange.MinMax{MaximumTotal: decimal.NewFromInt(202)}, portfolio: minimumTwo, err: errLessThanMinimum},
		{name: "short sized under the currency's minimum by the portfolio's maximum", direction: gctorder.Short, available: 1000, fee: 0.01, currency: minimumTwo, portfolio: maximumSize, err: errLessThanMinimum},
		{name: "buy under the currency's minimum size", direction: gctorder.Buy, available: 100, currency: minimumTwo, err: errLessThanMinimum},
		{name: "buy whose size rounds to zero", direction: gctorder.Buy, price: 1e12, available: 1e-9, err: errCannotAllocate},
		{name: "sell over a maximum total", direction: gctorder.Sell, available: 10, fee: 0.01, portfolio: maximumTotal, expected: "1.98"},
		{name: "sell over a maximum with a minimum size", direction: gctorder.Sell, available: 10, fee: 0.01, portfolio: exchange.MinMax{MinimumSize: decimal.NewFromInt(1), MaximumSize: decimal.NewFromInt(3)}, expected: "2.97"},
		{name: "pre-set buy at a price of zero", direction: gctorder.Buy, zeroPrice: true, available: 10, preset: 1, err: errCannotAllocate},
		{name: "pre-set sell at a price of zero", direction: gctorder.Sell, zeroPrice: true, available: 10, preset: 1, err: errCannotAllocate},
		{name: "pre-set sell at a price below zero", direction: gctorder.Sell, price: -100, available: 10, preset: 1, err: errCannotAllocate},
		{name: "sell at a price below zero", direction: gctorder.Sell, price: -100, available: 10, err: errCannotAllocate},
		{name: "pre-set close of part of the position at a price of zero", direction: gctorder.ClosePosition, zeroPrice: true, available: 10, preset: 1, expected: "1"},
		{name: "pre-set sell at a fee rate of one", direction: gctorder.Sell, available: 10, preset: 1, fee: 1, err: errCannotAllocate},
		{name: "pre-set buy at a fee rate over one", direction: gctorder.Buy, available: 1000, preset: 1, fee: 1.1, err: errCannotAllocate},
		{name: "pre-set close of part of the position at a fee rate of one", direction: gctorder.ClosePosition, available: 10, preset: 1, fee: 1, expected: "1"},
		{name: "pre-set buy whose fee rounds", direction: gctorder.Buy, price: 0.123456789012, available: 10, preset: 2.00001778, fee: 0.003, expected: "2.00001778"},
		{name: "pre-set buy over the buy limit", direction: gctorder.Buy, available: 1000, preset: 2, buyLimit: 1, expected: "2"},
		{name: "sell limit", direction: gctorder.Sell, available: 10, buyLimit: 3, sellLimit: 2, expected: "2"},
		{name: "pre-set sell over the holding with a sell limit", direction: gctorder.Sell, available: 10, preset: 11, sellLimit: 2, expected: "2"},
		{name: "buy limit whose fee brings it to a maximum total", direction: gctorder.Buy, available: 1000, buyLimit: 1.6, fee: 0.25, currency: maximumTotal, expected: "1.6"},
		{name: "buy limit under both maximum totals", direction: gctorder.Buy, price: 50000, available: 100000, buyLimit: 0.003, fee: 0.01, currency: maximumTotal, portfolio: maximumTotal, expected: "0.003"},
		{name: "buy limit whose fee is over a maximum total", direction: gctorder.Buy, price: 0.5, available: 1000, buyLimit: 399, fee: 0.01, currency: maximumTotal, expected: "396"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			price, fee := decimal.NewFromInt(100), decimal.MustFromFloat(tc.fee)
			if tc.price != 0 || tc.zeroPrice {
				price = decimal.MustFromFloat(tc.price)
			}
			o := &order.Order{
				Base:      &event.Base{Exchange: "binance", CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot},
				Amount:    decimal.MustFromFloat(tc.preset),
				BuyLimit:  decimal.MustFromFloat(tc.buyLimit),
				SellLimit: decimal.MustFromFloat(tc.sellLimit),
			}
			// The side the direction does not use would change the result
			otherSide := exchange.MinMax{MinimumSize: decimal.NewFromInt(1000)}
			s := &Size{BuySide: tc.portfolio, SellSide: otherSide}
			cs := &exchange.Settings{TakerFee: fee, BuySide: tc.currency, SellSide: otherSide}
			if tc.direction == gctorder.Sell || tc.direction == gctorder.Short {
				s.BuySide, s.SellSide = s.SellSide, s.BuySide
				cs.BuySide, cs.SellSide = cs.SellSide, cs.BuySide
			}
			amount, gotFee, err := s.calculateAmount(tc.direction, price, decimal.MustFromFloat(tc.available), cs, o)
			require.ErrorIs(t, err, tc.err, "calculateAmount must return the expected error")
			if tc.err != nil {
				return
			}
			assert.Equal(t, tc.expected, amount.String(), "calculateAmount should return the expected amount")
			assert.Equal(t, amount.Mul(price).Mul(fee).String(), gotFee.String(), "calculateAmount should return the amount's fee")
		})
	}
}
