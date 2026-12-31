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

func TestCalculateBuySize(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		price   string
		funds   string
		feeRate string
		covered bool // the funds cover the quotient as it is rounded, and its fee
	}{
		{name: "a quotient rounded up", price: "6", funds: "10", feeRate: "0"},
		{name: "a quotient rounded down", price: "3", funds: "10", feeRate: "0", covered: true},
		{name: "an exact quotient", price: "4", funds: "10", feeRate: "0", covered: true},
		{name: "a quotient rounded up with a fee", price: "13", funds: "10", feeRate: "0.001", covered: true},
		{name: "a quotient rounded up with a fee and little left", price: "80000", funds: "0.00000001", feeRate: "0.001"},
		{name: "a quotient rounded up with too little left for the fee on the rounding", price: "100000", funds: "0.00000100099999999", feeRate: "0.001"},
		{name: "funds below the price of the smallest amount", price: "6", funds: "0.0000000000000004", feeRate: "0.001"},
		{name: "funds for an amount with a total that is cut to zero", price: "0.9", funds: "0.0000000000000000001", feeRate: "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			price, funds, feeRate := decimal.MustFromString(tc.price), decimal.MustFromString(tc.funds), decimal.MustFromString(tc.feeRate)
			amount, fee, err := new(Size).calculateBuySize(price, funds, feeRate, decimal.Zero, &exchange.MinMax{})
			require.NoError(t, err, "calculateBuySize must not error")
			assert.Truef(t, fee.Equal(amount.Mul(price).Mul(feeRate)), "the fee of %s should be for %s at %s", fee, amount, price)
			assert.Truef(t, amount.Mul(price).Add(fee).LessThanOrEqual(funds), "%s at %s with a fee of %s should cost no more than %s", amount, price, fee, funds)
			assert.Equalf(t, amount.IsZero(), amount.Mul(price).IsZero(), "%s at %s should cost something", amount, price)
			spendable := funds.Mul(decimal.NewFromInt(1).Sub(feeRate))
			assert.Truef(t, amount.Add(divisionRoundingUnit).Mul(price).GreaterThan(spendable), "a unit more than %s should cost more than %s at %s", amount, spendable, price)
			if tc.covered {
				assert.Truef(t, amount.Equal(spendable.Div(price)), "%s should be all of %s over %s", amount, spendable, price)
			}
			limited, _, err := new(Size).calculateBuySize(price, funds, feeRate, decimal.NewFromInt(100), &exchange.MinMax{MinimumSize: amount, MaximumSize: decimal.NewFromInt(100), MaximumTotal: decimal.NewFromInt(1000)})
			require.NoError(t, err, "calculateBuySize must not error for limits that the buy stays within")
			assert.Truef(t, limited.Equal(amount), "limits that a buy of %s stays within should not change it to %s", amount, limited)
		})
	}
	t.Run("a minimum buy that the funds cover with its fee", func(t *testing.T) {
		t.Parallel()
		price, funds, feeRate := decimal.MustFromString("75154.71"), decimal.MustFromString("7.520735514857"), decimal.MustFromString("0.0007")
		minimum := funds.Mul(decimal.NewFromInt(1).Sub(feeRate)).Div(price)
		amount, _, err := new(Size).calculateBuySize(price, funds, feeRate, decimal.Zero, &exchange.MinMax{MinimumSize: minimum})
		require.NoError(t, err, "calculateBuySize must not error")
		assert.Truef(t, amount.Equal(minimum), "%s should be the minimum of %s", amount, minimum)
	})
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
