package orderbook

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func testSetup() Book {
	return Book{
		Exchange: "a",
		Pair:     currency.NewBTCUSD(),
		Asks:     []Level{{Price: 7000, Amount: 1}, {Price: 7001, Amount: 2}},
		Bids:     []Level{{Price: 6999, Amount: 1}, {Price: 6998, Amount: 2}},
	}
}

func TestWhaleBomb(t *testing.T) {
	t.Parallel()
	b := testSetup()

	_, err := b.WhaleBomb(-1, true)
	require.ErrorIs(t, err, errPriceTargetInvalid)

	result, err := b.WhaleBomb(7001, true) // <- This price should not be wiped out on the book.
	require.NoError(t, err)

	if result.Amount != 7000 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 7000)
	}

	if result.MaximumPrice != 7001 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 7001)
	}

	if result.MinimumPrice != 7000 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 7000)
	}

	if result.PercentageGainOrLoss != 0.014285714285714287 {
		t.Fatalf("received: '%v' but expected: '%v'", result.PercentageGainOrLoss, 0.014285714285714287)
	}

	result, err = b.WhaleBomb(7000.5, true) // <- Slot between prices will lift to next ask level
	assert.NoError(t, err)

	if result.Amount != 7000 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 7000)
	}

	if result.MaximumPrice != 7001 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 7001)
	}

	if result.MinimumPrice != 7000 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 7000)
	}

	if result.PercentageGainOrLoss != 0.014285714285714287 {
		t.Fatalf("received: '%v' but expected: '%v'", result.PercentageGainOrLoss, 0.014285714285714287)
	}

	result, err = b.WhaleBomb(7002, true) // <- exceed available quotations
	require.NoError(t, err)

	if !strings.Contains(result.Status, fullLiquidityUsageWarning) {
		t.Fatal("expected status to contain liquidity warning")
	}

	result, err = b.WhaleBomb(7000, true) // <- Book should not move
	require.NoError(t, err)

	if result.Amount != 0 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 0)
	}

	if result.MaximumPrice != 7000 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 7000)
	}

	if result.MinimumPrice != 7000 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 7000)
	}

	if result.PercentageGainOrLoss != 0 {
		t.Fatalf("received: '%v' but expected: '%v'", result.PercentageGainOrLoss, 0)
	}

	_, err = b.WhaleBomb(6000, true)
	require.ErrorIs(t, err, errCannotShiftPrice)

	_, err = b.WhaleBomb(-1, false)
	require.ErrorIs(t, err, errPriceTargetInvalid)

	result, err = b.WhaleBomb(6998, false) // <- This price should not be wiped out on the book.
	require.NoError(t, err)

	if result.Amount != 1 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 1)
	}

	if result.MaximumPrice != 6999 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 6999)
	}

	if result.MinimumPrice != 6998 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 6998)
	}

	if result.PercentageGainOrLoss != -0.014287755393627661 {
		t.Fatalf("received: '%v' but expected: '%v'", result.PercentageGainOrLoss, -0.014287755393627661)
	}

	result, err = b.WhaleBomb(6998.5, false) // <- Slot between prices will drop to next bid level
	assert.NoError(t, err)

	if result.Amount != 1 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 1)
	}

	if result.MaximumPrice != 6999 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 6999)
	}

	if result.MinimumPrice != 6998 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 6998)
	}

	if result.PercentageGainOrLoss != -0.014287755393627661 {
		t.Fatalf("received: '%v' but expected: '%v'", result.PercentageGainOrLoss, -0.014287755393627661)
	}

	result, err = b.WhaleBomb(6997, false) // <- exceed available quotations
	require.NoError(t, err)

	if !strings.Contains(result.Status, fullLiquidityUsageWarning) {
		t.Fatal("expected status to contain liquidity warning")
	}

	result, err = b.WhaleBomb(6999, false) // <- Book should not move
	require.NoError(t, err)

	if result.Amount != 0 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 0)
	}

	if result.MaximumPrice != 6999 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 6999)
	}

	if result.MinimumPrice != 6999 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 6999)
	}

	if result.PercentageGainOrLoss != 0 {
		t.Fatalf("received: '%v' but expected: '%v'", result.PercentageGainOrLoss, 0)
	}

	_, err = b.WhaleBomb(7500, false)
	require.ErrorIs(t, err, errCannotShiftPrice)
}

func TestSimulateOrder(t *testing.T) {
	t.Parallel()
	b := testSetup()

	// Invalid
	_, err := b.SimulateOrder(-8000, true)
	require.ErrorIs(t, err, errQuoteAmountInvalid)

	_, err = (&Book{}).SimulateOrder(1337, true)
	require.ErrorIs(t, err, errNoLiquidity)

	// Full liquidity used
	result, err := b.SimulateOrder(21002, true)
	require.NoError(t, err)

	if result.Amount != 3 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 3)
	}

	if result.MinimumPrice != 7000 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 7000)
	}

	if result.MaximumPrice != 7001 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 7001)
	}

	if !strings.Contains(result.Status, fullLiquidityUsageWarning) {
		t.Fatalf("received: '%v' but expected string to contain: '%v'", result.Status, fullLiquidityUsageWarning)
	}

	if len(result.Orders) != 2 {
		t.Fatalf("received: '%v' but expected: '%v'", len(result.Orders), 2)
	}

	// Exceed full liquidity used
	result, err = b.SimulateOrder(21003, true)
	require.NoError(t, err)
	assert.Contains(t, result.Status, "Buying using 21002.000000 USD", "status should exclude the unspent quote when liquidity runs out")

	if result.Amount != 3 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 3)
	}

	if result.MinimumPrice != 7000 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 7000)
	}

	if result.MaximumPrice != 7001 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 7001)
	}

	if !strings.Contains(result.Status, fullLiquidityUsageWarning) {
		t.Fatalf("received: '%v' but expected string to contain: '%v'", result.Status, fullLiquidityUsageWarning)
	}

	if len(result.Orders) != 2 {
		t.Fatalf("received: '%v' but expected: '%v'", len(result.Orders), 2)
	}

	// First level
	result, err = b.SimulateOrder(7000, true)
	require.NoError(t, err)

	if result.Amount != 1 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 1)
	}

	if result.MinimumPrice != 7000 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 7000)
	}

	if result.MaximumPrice != 7001 { // A full level is wiped out and this one should be preserved.
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 7001)
	}

	if strings.Contains(result.Status, fullLiquidityUsageWarning) {
		t.Fatalf("received: '%v' but expected string to contain: '%v'", result.Status, "NO WARNING")
	}

	if len(result.Orders) != 1 {
		t.Fatalf("received: '%v' but expected: '%v'", len(result.Orders), 1)
	}

	// Half of first tranch
	result, err = b.SimulateOrder(3500, true)
	require.NoError(t, err)
	assert.Contains(t, result.Status, "Buying using 3500.000000 USD", "status should report the cost of the partial first ask")

	if result.Amount != .5 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, .5)
	}

	if result.MinimumPrice != 7000 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 7000)
	}

	if result.MaximumPrice != 7000 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 7000)
	}

	if strings.Contains(result.Status, fullLiquidityUsageWarning) {
		t.Fatalf("received: '%v' but expected string to contain: '%v'", result.Status, "NO WARNING")
	}

	if len(result.Orders) != 1 {
		t.Fatalf("received: '%v' but expected: '%v'", len(result.Orders), 1)
	}

	if result.Orders[0].Amount != 0.5 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Orders[0].Amount, 0.5)
	}

	for _, tc := range []struct {
		name   string
		budget float64
		spent  string
	}{
		{"exactly the first ask", 7000, "7000.000000"},
		{"one dollar short of both asks", 21001, "21001.000000"},
		{"exactly both asks", 21002, "21002.000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := b.SimulateOrder(tc.budget, true)
			require.NoError(t, err, "SimulateOrder must not error")
			assert.Contains(t, got.Status, "Buying using "+tc.spent+" USD", "status should report the whole budget as spent")
		})
	}

	// Half of second level
	result, err = b.SimulateOrder(14001, true)
	require.NoError(t, err)
	assert.Contains(t, result.Status, "Buying using 14001.000000 USD", "status should include the full first ask and only the filled part of the second")

	if result.Amount != 2 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 2)
	}

	if result.MinimumPrice != 7000 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 7000)
	}

	if result.MaximumPrice != 7001 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 7001)
	}

	if strings.Contains(result.Status, fullLiquidityUsageWarning) {
		t.Fatalf("received: '%v' but expected string to contain: '%v'", result.Status, "NO WARNING")
	}

	if len(result.Orders) != 2 {
		t.Fatalf("received: '%v' but expected: '%v'", len(result.Orders), 1)
	}

	if result.Orders[1].Amount != 1 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Orders[1].Amount, 1)
	}

	// Hitting bids

	// Invalid

	_, err = (&Book{}).SimulateOrder(-1, false)
	require.ErrorIs(t, err, errBaseAmountInvalid)

	_, err = (&Book{}).SimulateOrder(2, false)
	require.ErrorIs(t, err, errNoLiquidity)

	// Full liquidity used
	result, err = b.SimulateOrder(3, false)
	require.NoError(t, err)

	if result.Amount != 20995 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 20995)
	}

	if result.MaximumPrice != 6999 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 6999)
	}

	if result.MinimumPrice != 6998 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 6998)
	}

	if !strings.Contains(result.Status, fullLiquidityUsageWarning) {
		t.Fatalf("received: '%v' but expected string to contain: '%v'", result.Status, fullLiquidityUsageWarning)
	}

	if len(result.Orders) != 2 {
		t.Fatalf("received: '%v' but expected: '%v'", len(result.Orders), 2)
	}

	// Exceed full liquidity used
	result, err = b.SimulateOrder(3.1, false)
	require.NoError(t, err)

	if result.Amount != 20995 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 20995)
	}

	if result.MaximumPrice != 6999 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 6999)
	}

	if result.MinimumPrice != 6998 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 6998)
	}

	if !strings.Contains(result.Status, fullLiquidityUsageWarning) {
		t.Fatalf("received: '%v' but expected string to contain: '%v'", result.Status, fullLiquidityUsageWarning)
	}

	if len(result.Orders) != 2 {
		t.Fatalf("received: '%v' but expected: '%v'", len(result.Orders), 2)
	}

	// First level
	result, err = b.SimulateOrder(1, false)
	require.NoError(t, err)

	if result.Amount != 6999 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 6999)
	}

	if result.MaximumPrice != 6999 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 6999)
	}

	if result.MinimumPrice != 6998 { // A full level is wiped out and this one should be preserved.
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 6998)
	}

	if strings.Contains(result.Status, fullLiquidityUsageWarning) {
		t.Fatalf("received: '%v' but expected string to contain: '%v'", result.Status, "NO WARNING")
	}

	if len(result.Orders) != 1 {
		t.Fatalf("received: '%v' but expected: '%v'", len(result.Orders), 1)
	}

	// Half of first tranch
	result, err = b.SimulateOrder(.5, false)
	require.NoError(t, err)

	if result.Amount != 3499.5 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 3499.5)
	}

	if result.MinimumPrice != 6999 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 6999)
	}

	if result.MaximumPrice != 6999 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 6999)
	}

	if strings.Contains(result.Status, fullLiquidityUsageWarning) {
		t.Fatalf("received: '%v' but expected string to contain: '%v'", result.Status, "NO WARNING")
	}

	if len(result.Orders) != 1 {
		t.Fatalf("received: '%v' but expected: '%v'", len(result.Orders), 1)
	}

	if result.Orders[0].Amount != 0.5 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Orders[0].Amount, 0.5)
	}

	// Half of second level
	result, err = b.SimulateOrder(2, false)
	require.NoError(t, err)

	if result.Amount != 13997 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Amount, 13997)
	}

	if result.MaximumPrice != 6999 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MaximumPrice, 6999)
	}

	if result.MinimumPrice != 6998 {
		t.Fatalf("received: '%v' but expected: '%v'", result.MinimumPrice, 6998)
	}

	if strings.Contains(result.Status, fullLiquidityUsageWarning) {
		t.Fatalf("received: '%v' but expected string to contain: '%v'", result.Status, "NO WARNING")
	}

	if len(result.Orders) != 2 {
		t.Fatalf("received: '%v' but expected: '%v'", len(result.Orders), 2)
	}

	if result.Orders[1].Amount != 1 {
		t.Fatalf("received: '%v' but expected: '%v'", result.Orders[1].Amount, 1)
	}
}

func TestGetAveragePrice(t *testing.T) {
	b := Book{
		Exchange: "Binance",
		Pair:     currency.NewBTCUSD(),
	}
	_, err := b.GetAveragePrice(false, 5)
	assert.ErrorIs(t, err, ErrNotEnoughLiquidity)

	b = Book{
		Asks: []Level{
			{Amount: 5, Price: 1},
			{Amount: 5, Price: 2},
			{Amount: 5, Price: 3},
			{Amount: 5, Price: 4},
		},
	}
	_, err = b.GetAveragePrice(true, -2)
	assert.ErrorIs(t, err, errAmountInvalid)

	avgPrice, err := b.GetAveragePrice(true, 15)
	require.NoError(t, err)
	assert.Equal(t, 2.0, avgPrice)

	avgPrice, err = b.GetAveragePrice(true, 18)
	require.NoError(t, err)
	assert.Equal(t, 2.333, math.Round(avgPrice*1000)/1000)

	_, err = b.GetAveragePrice(true, 25)
	assert.ErrorIs(t, err, ErrNotEnoughLiquidity)
}

func TestFindNominalAmount(t *testing.T) {
	b := Levels{
		{Amount: 5, Price: 1},
		{Amount: 5, Price: 2},
		{Amount: 5, Price: 3},
		{Amount: 5, Price: 4},
	}
	nomAmt, remainingAmt := b.FindNominalAmount(15)
	if nomAmt != 30 && remainingAmt != 0 {
		t.Errorf("invalid return")
	}
	b = Levels{}
	nomAmt, remainingAmt = b.FindNominalAmount(15)
	if nomAmt != 0 && remainingAmt != 30 {
		t.Errorf("invalid return")
	}
}

func TestLevelsCalculateExecution(t *testing.T) {
	t.Parallel()
	levels := Levels{
		{Price: 100, Amount: 2},
		{Price: 110, Amount: 3},
		{Price: 120, Amount: 5},
	}

	result, err := levels.CalculateExecution(decimal.NewFromInt(4), decimal.MustFromFloat(0.5))
	require.NoError(t, err, "CalculateExecution must not error for sufficient liquidity")
	assert.True(t, result.RequestedAmount.Equal(decimal.NewFromInt(4)), "requested amount should match")
	assert.True(t, result.ExecutedAmount.Equal(decimal.NewFromInt(4)), "executed amount should match")
	assert.True(t, result.RemainingAmount.IsZero(), "remaining amount should be zero")
	assert.True(t, result.BaseAmount.Equal(decimal.NewFromInt(2)), "base amount should include the multiplier")
	assert.True(t, result.QuoteAmount.Equal(decimal.NewFromInt(210)), "quote amount should match the book walk")
	assert.True(t, result.AveragePrice.Equal(decimal.NewFromInt(105)), "average price should be the VWAP")
	assert.True(t, result.MarginalPrice.Equal(decimal.NewFromInt(110)), "marginal price should be the final consumed level")
	assert.Equal(t, uint64(2), result.LevelsUsed, "levels used should match")
	assert.False(t, result.FullLiquidityUsed, "execution should leave liquidity on the book")

	result, err = levels.CalculateExecution(decimal.NewFromInt(2), decimal.NewFromInt(1))
	require.NoError(t, err, "CalculateExecution must not error at an exact level boundary")
	assert.True(t, result.MarginalPrice.Equal(decimal.NewFromInt(100)), "marginal price should identify the final consumed level")
	assert.False(t, result.FullLiquidityUsed, "an exact internal boundary should leave later levels available")

	result, err = levels.CalculateExecution(decimal.NewFromInt(10), decimal.NewFromInt(1))
	require.NoError(t, err, "CalculateExecution must not error when exactly consuming the book")
	assert.True(t, result.FullLiquidityUsed, "an execution consuming the final level should report full liquidity use")

	result, err = levels.CalculateExecution(decimal.NewFromInt(6), decimal.NewFromInt(1))
	require.NoError(t, err, "CalculateExecution must not error when partially consuming the final level")
	assert.Equal(t, uint64(3), result.LevelsUsed, "execution should reach the final level")
	assert.True(t, result.RemainingAmount.IsZero(), "requested amount should be filled")
	assert.False(t, result.FullLiquidityUsed, "a partially consumed final level should leave liquidity available")
}

func TestLevelsCalculateExecutionAggregatesBeforeScaling(t *testing.T) {
	t.Parallel()
	levels := make(Levels, 10)
	for i := range levels {
		levels[i] = Level{StrAmount: "0.0000000001", Price: float64((i + 1) * 100)}
	}
	result, err := levels.CalculateExecution(decimal.MustFromString("0.000000001"), decimal.MustFromString("0.0000000001"))
	require.NoError(t, err, "CalculateExecution must not error when the aggregate is representable")
	assert.True(t, result.BaseAmount.Equal(decimal.MustFromString("0.0000000000000000001")), "base amount should retain the aggregate before scaling")
	assert.True(t, result.QuoteAmount.Equal(decimal.MustFromString("0.000000000000000055")), "quote amount should retain the aggregate before scaling")
	assert.True(t, result.AveragePrice.Equal(decimal.NewFromInt(550)), "average price should reflect all levels")

	for i := range levels {
		levels[i].StrAmount = "0.00000000015"
	}
	result, err = levels.CalculateExecution(decimal.MustFromString("0.0000000015"), decimal.MustFromString("0.0000000001"))
	require.NoError(t, err, "CalculateExecution must not error when scaled totals exceed the backend precision")
	assert.True(t, result.AveragePrice.Equal(decimal.NewFromInt(550)), "average price should not depend on the contract multiplier")

	result, err = levels.CalculateExecution(decimal.MustFromString("0.000000002"), decimal.MustFromString("0.0000000001"))
	require.ErrorIs(t, err, ErrNotEnoughLiquidity, "CalculateExecution must report insufficient liquidity with scaled totals")
	assert.True(t, result.AveragePrice.Equal(decimal.NewFromInt(550)), "partial execution average price should use unscaled totals")
}

func TestLevelsCalculateExecutionRetainsSubPrecisionLevelValues(t *testing.T) {
	t.Parallel()
	levels := make(Levels, 10)
	for i := range levels {
		levels[i] = Level{StrAmount: "0.0000000000000000001", StrPrice: "0.1"}
	}
	result, err := levels.CalculateExecution(decimal.MustFromString("0.000000000000000001"), decimal.NewFromInt(1))
	require.NoError(t, err, "CalculateExecution must aggregate sub-precision level values")
	assert.Equal(t, "0.0000000000000000001", result.QuoteAmount.String(), "quote amount should retain the representable aggregate")
	assert.Equal(t, "0.1", result.AveragePrice.String(), "average price should use the exact aggregate")
	assert.Equal(t, uint64(10), result.LevelsUsed, "all ten levels should contribute to the fill")

	result, err = levels[:1].CalculateExecution(decimal.MustFromString("0.0000000000000000001"), decimal.NewFromInt(10))
	require.NoError(t, err, "CalculateExecution must apply the multiplier before truncating the quote amount")
	assert.Equal(t, "0.0000000000000000001", result.QuoteAmount.String(), "quote amount should retain a scaled sub-precision value")

	levels = Levels{
		{StrAmount: "0.0000000000000000001", StrPrice: "0.1"},
		{StrAmount: "0.0000000000000000001", StrPrice: "0.2"},
	}
	result, err = levels.CalculateExecution(decimal.MustFromString("0.0000000000000000002"), decimal.NewFromInt(1))
	require.NoError(t, err, "CalculateExecution must average an aggregate beyond the backend precision")
	assert.Equal(t, "0.15", result.AveragePrice.String(), "average price should use the untruncated aggregate")

	levels = Levels{{StrAmount: "0.0000000000000000001", StrPrice: "0.0000000000000000001"}}
	result, err = levels.CalculateExecution(decimal.MustFromString("0.0000000000000000001"), decimal.MustFromString("10000000000000000000"))
	require.NoError(t, err, "CalculateExecution must apply a large multiplier before truncating the quote amount")
	assert.Equal(t, "0.0000000000000000001", result.QuoteAmount.String(), "quote amount should retain a product below the backend precision")
}

func TestLevelsCalculateExecutionStopsAtFill(t *testing.T) {
	t.Parallel()
	levels := Levels{{Price: 100, Amount: 1}, {Price: 0, Amount: 0}}
	result, err := levels.CalculateExecution(decimal.NewFromInt(1), decimal.NewFromInt(1))
	require.NoError(t, err, "CalculateExecution must not read levels beyond the fill")
	assert.Equal(t, uint64(1), result.LevelsUsed, "only the first level should be consumed")
}

func TestLevelsCalculateExecutionAveragePriceWithTruncatedQuote(t *testing.T) {
	t.Parallel()
	levels := Levels{
		{StrAmount: "0.00000001", StrPrice: "0.00000001"},
		{StrAmount: "0.00000001", StrPrice: "0.00000002"},
	}
	result, err := levels.CalculateExecution(decimal.MustFromString("0.00000002"), decimal.MustFromString("0.0001"))
	require.NoError(t, err, "CalculateExecution must not error when scaled quote truncates")
	assert.True(t, result.AveragePrice.Equal(decimal.MustFromString("0.000000015")), "average price should use the unscaled quote amount")
}

func TestLevelsCalculateExecutionExactValues(t *testing.T) {
	t.Parallel()
	levels := Levels{{
		Amount:    0.1,
		StrAmount: "0.100000000000000001",
		Price:     0.2,
		StrPrice:  "0.200000000000000003",
	}}
	amount := decimal.MustFromString("0.100000000000000001")

	result, err := levels.CalculateExecution(amount, decimal.NewFromInt(1))
	require.NoError(t, err, "CalculateExecution must use valid exact level values")
	assert.Equal(t, expectedExactExecutionQuoteAmount, result.QuoteAmount.String(),
		"quote amount should retain exact level precision")
	assert.True(t, result.AveragePrice.Equal(decimal.MustFromString("0.200000000000000003")),
		"average price should retain exact level precision")
	assert.True(t, result.FullLiquidityUsed, "execution of the entire single level should report full liquidity use")

	levels = Levels{{Amount: 1, Price: 1}, {Amount: 2, Price: 2}}
	result, err = levels.CalculateExecution(decimal.NewFromInt(3), decimal.NewFromInt(1))
	require.NoError(t, err, "CalculateExecution must use valid multi-level values")
	assert.Equal(t, expectedMultiLevelAveragePrice, result.AveragePrice.String(),
		"average price should use the selected implementation's division precision")
}

func TestLevelsCalculateExecutionInsufficientLiquidity(t *testing.T) {
	t.Parallel()
	levels := Levels{{Price: 100, Amount: 2}, {Price: 110, Amount: 3}}

	result, err := levels.CalculateExecution(decimal.NewFromInt(6), decimal.NewFromInt(1))
	require.ErrorIs(t, err, ErrNotEnoughLiquidity, "CalculateExecution must report insufficient liquidity")
	assert.True(t, result.ExecutedAmount.Equal(decimal.NewFromInt(5)), "executed amount should describe the partial fill")
	assert.True(t, result.RemainingAmount.Equal(decimal.NewFromInt(1)), "remaining amount should describe the shortfall")
	assert.True(t, result.BaseAmount.Equal(decimal.NewFromInt(5)), "base amount should describe the partial fill")
	assert.True(t, result.QuoteAmount.Equal(decimal.NewFromInt(530)), "quote amount should describe consumed liquidity")
	assert.True(t, result.AveragePrice.Equal(decimal.NewFromInt(106)), "average price should describe consumed liquidity")
	assert.True(t, result.MarginalPrice.Equal(decimal.NewFromInt(110)), "marginal price should describe the final consumed level")
	assert.Equal(t, uint64(2), result.LevelsUsed, "levels used should describe consumed liquidity")
	assert.True(t, result.FullLiquidityUsed, "insufficient execution should consume all liquidity")
}

func TestLevelsCalculateExecutionValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		levels     Levels
		amount     decimal.Decimal
		multiplier decimal.Decimal
		expected   error
		contains   string
	}{
		{
			name:       "zero amount",
			amount:     decimal.Zero,
			multiplier: decimal.NewFromInt(1),
			expected:   errAmountInvalid,
		},
		{
			name:       "negative amount",
			amount:     decimal.NewFromInt(-1),
			multiplier: decimal.NewFromInt(1),
			expected:   errAmountInvalid,
		},
		{
			name:       "invalid multiplier",
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.Zero,
			expected:   ErrInvalidContractMultiplier,
		},
		{
			name:       "negative multiplier",
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.NewFromInt(-1),
			expected:   ErrInvalidContractMultiplier,
		},
		{
			name:       "empty levels",
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.NewFromInt(1),
			expected:   errNoLiquidity,
		},
		{
			name:       "zero level amount",
			levels:     Levels{{Price: 1}},
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.NewFromInt(1),
			expected:   ErrOrderbookInvalid,
			contains:   `amount "0"`,
		},
		{
			name:       "negative level amount",
			levels:     Levels{{Amount: -1, Price: 1}},
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.NewFromInt(1),
			expected:   ErrOrderbookInvalid,
			contains:   "-1",
		},
		{
			name:       "NaN level amount",
			levels:     Levels{{Amount: math.NaN(), Price: 1}},
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.NewFromInt(1),
			expected:   ErrOrderbookInvalid,
			contains:   "NaN",
		},
		{
			name:       "infinite level amount",
			levels:     Levels{{Amount: math.Inf(1), Price: 1}},
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.NewFromInt(1),
			expected:   ErrOrderbookInvalid,
			contains:   "+Inf",
		},
		{
			name:       "zero level price",
			levels:     Levels{{Amount: 1}},
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.NewFromInt(1),
			expected:   ErrOrderbookInvalid,
			contains:   `price "0"`,
		},
		{
			name:       "negative level price",
			levels:     Levels{{Amount: 1, Price: -1}},
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.NewFromInt(1),
			expected:   ErrOrderbookInvalid,
			contains:   "-1",
		},
		{
			name:       "NaN level price",
			levels:     Levels{{Amount: 1, Price: math.NaN()}},
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.NewFromInt(1),
			expected:   ErrOrderbookInvalid,
			contains:   "NaN",
		},
		{
			name:       "invalid exact price",
			levels:     Levels{{Amount: 1, Price: 1, StrPrice: "invalid"}},
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.NewFromInt(1),
			expected:   ErrOrderbookInvalid,
			contains:   `price "invalid":`,
		},
		{
			name:       "infinite level price",
			levels:     Levels{{Amount: 1, Price: math.Inf(1)}},
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.NewFromInt(1),
			expected:   ErrOrderbookInvalid,
			contains:   "+Inf",
		},
		{
			name:       "invalid exact amount",
			levels:     Levels{{Amount: 1, StrAmount: "invalid", Price: 1}},
			amount:     decimal.NewFromInt(1),
			multiplier: decimal.NewFromInt(1),
			expected:   ErrOrderbookInvalid,
			contains:   `amount "invalid":`,
		},
	}
	for i := range tests {
		t.Run(tests[i].name, func(t *testing.T) {
			t.Parallel()
			_, err := tests[i].levels.CalculateExecution(tests[i].amount, tests[i].multiplier)
			assert.ErrorIs(t, err, tests[i].expected, "CalculateExecution should return the expected validation error")
			if tests[i].contains != "" {
				assert.ErrorContains(t, err, tests[i].contains, "CalculateExecution should identify the invalid input")
			}
		})
	}
}

func TestLevelDecimalNonFinite(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		value float64
		level Level
	}{
		{name: "NaN amount", value: math.NaN(), level: Level{Amount: math.NaN(), Price: 1}},
		{name: "positive infinity price", value: math.Inf(1), level: Level{Amount: 1, Price: math.Inf(1)}},
		{name: "negative infinity price", value: math.Inf(-1), level: Level{Amount: 1, Price: math.Inf(-1)}},
	}
	for i := range tests {
		t.Run(tests[i].name, func(t *testing.T) {
			t.Parallel()
			value, err := levelDecimal(tests[i].value, "")
			assert.ErrorIs(t, err, errNonFiniteValue, "levelDecimal should identify a non-finite value")
			assert.True(t, value.IsZero(), "levelDecimal should return zero for a non-finite value")

			_, err = (Levels{tests[i].level}).CalculateExecution(decimal.NewFromInt(1), decimal.NewFromInt(1))
			require.ErrorIs(t, err, ErrOrderbookInvalid, "CalculateExecution must report an invalid orderbook level")
			assert.ErrorIs(t, err, errNonFiniteValue, "CalculateExecution should preserve the underlying level validation error")
			assert.ErrorContains(t, err, errNonFiniteValue.Error(), "CalculateExecution should identify the non-finite value")
			assert.Equal(t, 1, strings.Count(err.Error(), ErrOrderbookInvalid.Error()), "CalculateExecution should report the orderbook sentinel only once")
		})
	}
}

func assertExecutionEqual(t *testing.T, got, want *ExecutionCalculation) {
	t.Helper()
	assert.Truef(t, got.RequestedAmount.Equal(want.RequestedAmount), "RequestedAmount should match: got %s want %s", got.RequestedAmount, want.RequestedAmount)
	assert.Truef(t, got.ExecutedAmount.Equal(want.ExecutedAmount), "ExecutedAmount should match: got %s want %s", got.ExecutedAmount, want.ExecutedAmount)
	assert.Truef(t, got.RemainingAmount.Equal(want.RemainingAmount), "RemainingAmount should match: got %s want %s", got.RemainingAmount, want.RemainingAmount)
	assert.Truef(t, got.BaseAmount.Equal(want.BaseAmount), "BaseAmount should match: got %s want %s", got.BaseAmount, want.BaseAmount)
	assert.Truef(t, got.QuoteAmount.Equal(want.QuoteAmount), "QuoteAmount should match: got %s want %s", got.QuoteAmount, want.QuoteAmount)
	assert.Truef(t, got.AveragePrice.Equal(want.AveragePrice), "AveragePrice should match: got %s want %s", got.AveragePrice, want.AveragePrice)
	assert.Truef(t, got.MarginalPrice.Equal(want.MarginalPrice), "MarginalPrice should match: got %s want %s", got.MarginalPrice, want.MarginalPrice)
	assert.Equal(t, want.LevelsUsed, got.LevelsUsed, "LevelsUsed should match")
	assert.Equal(t, want.FullLiquidityUsed, got.FullLiquidityUsed, "FullLiquidityUsed should match")
}

func TestLevelsCalculateExecutionFastGenericParity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		levels     Levels
		amount     decimal.Decimal
		multiplier decimal.Decimal
	}{
		{
			name: "multi-level integer partial fill",
			levels: Levels{
				{Price: 100, Amount: 2},
				{Price: 110, Amount: 3},
				{Price: 120, Amount: 5},
			},
			amount:     decimal.NewFromInt(4),
			multiplier: decimal.MustFromFloat(0.5),
		},
		{
			name: "multi-level repeating VWAP",
			levels: Levels{
				{Price: 1, Amount: 1},
				{Price: 2, Amount: 1},
				{Price: 3, Amount: 5},
			},
			amount:     decimal.NewFromInt(3),
			multiplier: decimal.NewFromInt(1),
		},
		{
			name: "exact single level fill",
			levels: Levels{
				{Price: 100, Amount: 2},
				{Price: 110, Amount: 3},
			},
			amount:     decimal.NewFromInt(2),
			multiplier: decimal.NewFromInt(1),
		},
		{
			name: "exact full book exhaustion",
			levels: Levels{
				{Price: 100, Amount: 2},
				{Price: 110, Amount: 3},
			},
			amount:     decimal.NewFromInt(5),
			multiplier: decimal.MustFromString("0.25"),
		},
		{
			name: "insufficient liquidity partial fill",
			levels: Levels{
				{Price: 100, Amount: 2},
				{Price: 110, Amount: 3},
			},
			amount:     decimal.NewFromInt(8),
			multiplier: decimal.MustFromString("0.5"),
		},
		{
			name: "fractional float levels and order",
			levels: Levels{
				{Price: 100.25, Amount: 0.5},
				{Price: 101.75, Amount: 1.25},
				{Price: 103.125, Amount: 2.5},
			},
			amount:     decimal.MustFromString("1.75"),
			multiplier: decimal.MustFromString("0.125"),
		},
		{
			name: "fractional order amount with integer levels",
			levels: Levels{
				{Price: 100, Amount: 2},
				{Price: 101, Amount: 3},
			},
			amount:     decimal.MustFromString("2.123456789"),
			multiplier: decimal.MustFromString("0.123456789"),
		},
		{
			name: "high precision order and multiplier beyond 9 places",
			levels: Levels{
				{Price: 100, Amount: 2},
				{Price: 101, Amount: 3},
			},
			amount:     decimal.MustFromString("2.1234567891"),
			multiplier: decimal.MustFromString("0.1234567891"),
		},
		{
			name: "string exact integer and mixed exponent levels",
			levels: Levels{
				{StrAmount: "2", StrPrice: "100"},
				{StrAmount: "1.5e1", StrPrice: "1.05e2"},
				{StrAmount: "20", StrPrice: "110"},
			},
			amount:     decimal.NewFromInt(25),
			multiplier: decimal.MustFromString("0.5"),
		},
		{
			name: "shopspring int64 overflow upgrade mid-book",
			levels: Levels{
				{Price: 100, Amount: 2},
				{Price: 110, Amount: 3},
				{StrAmount: "5000000000", StrPrice: "5000000000"},
			},
			amount:     decimal.MustFromString("5000000005"),
			multiplier: decimal.MustFromString("0.5"),
		},
		{
			name: "shopspring final-level quote overflow upgrade",
			levels: Levels{
				{Price: 100, Amount: 2},
				{StrAmount: "1000000000", StrPrice: "10000000000"},
			},
			amount:     decimal.MustFromString("1000000002"),
			multiplier: decimal.NewFromInt(1),
		},
		{
			name: "large non-int64 order amount fallback",
			levels: Levels{
				{Price: 100, Amount: 2},
				{Price: 110, Amount: 3},
			},
			amount:     decimal.MustFromString("100000000000000000000"),
			multiplier: decimal.MustFromString("0.5"),
		},
		{
			name: "sub-precision string levels fallback",
			levels: Levels{
				{StrAmount: "0.0000000000000000001", StrPrice: "0.1"},
				{StrAmount: "0.0000000000000000001", StrPrice: "0.2"},
			},
			amount:     decimal.MustFromString("0.0000000000000000002"),
			multiplier: decimal.NewFromInt(1),
		},
		{
			name: "invalid level after fill is ignored",
			levels: Levels{
				{Price: 100, Amount: 2},
				{Price: -5, Amount: -1},
			},
			amount:     decimal.NewFromInt(2),
			multiplier: decimal.NewFromInt(1),
		},
		{
			name: "invalid negative string level returns error",
			levels: Levels{
				{Price: 100, Amount: 2},
				{StrAmount: "-3", StrPrice: "110"},
			},
			amount:     decimal.NewFromInt(4),
			multiplier: decimal.NewFromInt(1),
		},
	}

	for i := range cases {
		t.Run(cases[i].name, func(t *testing.T) {
			t.Parallel()
			got, gotErr := cases[i].levels.CalculateExecution(cases[i].amount, cases[i].multiplier)
			want, wantErr := calculateExecutionGeneric(cases[i].levels, cases[i].amount, cases[i].multiplier)
			if wantErr != nil {
				require.Error(t, gotErr, "CalculateExecution must return an error matching generic execution")
				if strings.Contains(wantErr.Error(), ErrNotEnoughLiquidity.Error()) {
					require.ErrorIs(t, gotErr, ErrNotEnoughLiquidity, "CalculateExecution must preserve ErrNotEnoughLiquidity")
				} else {
					require.ErrorIs(t, gotErr, ErrOrderbookInvalid, "CalculateExecution must preserve ErrOrderbookInvalid")
				}
			} else {
				require.NoError(t, gotErr, "CalculateExecution must succeed matching generic execution")
			}
			assertExecutionEqual(t, &got, &want)
		})
	}
}
