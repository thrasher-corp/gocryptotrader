package math

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func TestCalculateFee(t *testing.T) {
	t.Parallel()
	originalInput := float64(1)
	fee := float64(1)
	if expectedOutput, actualResult := 0.01, CalculateFee(originalInput, fee); expectedOutput != actualResult {
		t.Errorf(
			"Expected '%f'. Actual '%f'.", expectedOutput, actualResult)
	}
}

func TestCalculateAmountWithFee(t *testing.T) {
	t.Parallel()
	originalInput := float64(1)
	fee := float64(1)
	if actualResult, expectedOutput := CalculateAmountWithFee(originalInput, fee), 1.01; expectedOutput != actualResult {
		t.Errorf(
			"Expected '%f'. Actual '%f'.", expectedOutput, actualResult)
	}
}

func TestPercentageChange(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 3.3333333333333335, PercentageChange(9000, 9300))
	assert.Equal(t, -3.225806451612903, PercentageChange(9300, 9000))
	assert.True(t, math.IsNaN(PercentageChange(0, 0)))
	assert.Equal(t, 0.0, PercentageChange(1, 1))
	assert.Equal(t, 0.0, PercentageChange(-1, -1))
	assert.True(t, math.IsInf(PercentageChange(0, 1), 1))
	assert.Equal(t, -100., PercentageChange(1, 0))
}

func TestPercentageDifference(t *testing.T) {
	t.Parallel()
	require.Equal(t, 196.03960396039605, PercentageDifference(1, 100))
	require.Equal(t, 196.03960396039605, PercentageDifference(100, 1))
	require.Equal(t, 0.13605442176870758, PercentageDifference(1.469, 1.471))
	require.Equal(t, 0.13605442176870758, PercentageDifference(1.471, 1.469))
	require.Equal(t, 0.0, PercentageDifference(1.0, 1.0))
	require.True(t, math.IsNaN(PercentageDifference(0.0, 0.0)))
}

func BenchmarkPercentageDifference(b *testing.B) {
	for b.Loop() {
		PercentageDifference(1.469, 1.471)
	}
}

func TestPercentageDifferenceDecimal(t *testing.T) {
	t.Parallel()
	assert.Equal(t, expectedDecimalPercentageDifferenceLarge, PercentageDifferenceDecimal(decimal.MustFromFloat(1), decimal.MustFromFloat(100)).String(),
		"PercentageDifferenceDecimal should use the selected implementation's arithmetic")
	assert.Equal(t, expectedDecimalPercentageDifferenceLarge, PercentageDifferenceDecimal(decimal.MustFromFloat(100), decimal.MustFromFloat(1)).String(),
		"PercentageDifferenceDecimal should be independent of operand order")
	assert.Equal(t, expectedDecimalPercentageDifferenceSmall, PercentageDifferenceDecimal(decimal.MustFromFloat(1.469), decimal.MustFromFloat(1.471)).String(),
		"PercentageDifferenceDecimal should use the selected implementation's precision")
	assert.Equal(t, expectedDecimalPercentageDifferenceSmall, PercentageDifferenceDecimal(decimal.MustFromFloat(1.471), decimal.MustFromFloat(1.469)).String(),
		"PercentageDifferenceDecimal should be independent of operand order")
	assert.Equal(t, "0", PercentageDifferenceDecimal(decimal.MustFromFloat(1.0), decimal.MustFromFloat(1.0)).String(),
		"PercentageDifferenceDecimal should return zero for equal non-zero values")
	assert.Equal(t, "0", PercentageDifferenceDecimal(decimal.Zero, decimal.Zero).String(),
		"PercentageDifferenceDecimal should return zero for two zero values")
}

func BenchmarkDecimalPercentageDifference(b *testing.B) {
	d1, d2 := decimal.MustFromFloat(1.469), decimal.MustFromFloat(1.471)
	for b.Loop() {
		PercentageDifferenceDecimal(d1, d2)
	}
}

func TestPercentageChangeDecimal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		x        string
		y        string
		expected string
	}{
		{name: "increase", x: "100", y: "110", expected: "10"},
		{name: "decrease", x: "110", y: "99", expected: "-10"},
		{name: "drawdown", x: "200", y: "50", expected: "-75"},
		{name: "repeating decimal", x: "7e-10", y: "6e-10", expected: expectedDecimalPercentageChange},
		{name: "no change", x: "42.5", y: "42.5", expected: "0"},
		{name: "change to zero", x: "100", y: "0", expected: "-100"},
		{name: "negative reference", x: "-50", y: "-25", expected: "-50"},
		{name: "zero reference", x: "0", y: "5", expected: "0"},
	}
	for i := range tests {
		t.Run(tests[i].name, func(t *testing.T) {
			t.Parallel()
			result := PercentageChangeDecimal(
				decimal.MustFromString(tests[i].x),
				decimal.MustFromString(tests[i].y))
			assert.Equal(t, tests[i].expected, result.String(),
				"PercentageChangeDecimal should return the change from x to y as a percentage of x")
		})
	}
}

func TestSignedPercentageDifferenceDecimal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		x        string
		y        string
		expected string
	}{
		{name: "positive difference", x: "110", y: "100", expected: expectedDecimalSignedPercentageDifferenceLarge},
		{name: "negative difference", x: "100", y: "110", expected: "-" + expectedDecimalSignedPercentageDifferenceLarge},
		{name: "matching values", x: "42.5", y: "42.5", expected: "0"},
		{name: "zero sum", x: "0", y: "0", expected: "0"},
		{name: "cancelling values", x: "5", y: "-5", expected: "0"},
		{name: "negative sum and difference", x: "-3", y: "-1", expected: "-100"},
		{name: "negative sum and positive difference", x: "-1", y: "-3", expected: "100"},
		{name: "precision boundary", x: "1.471", y: "1.469", expected: expectedDecimalSignedPercentageDifferenceSmall},
	}
	for i := range tests {
		t.Run(tests[i].name, func(t *testing.T) {
			t.Parallel()
			result := SignedPercentageDifferenceDecimal(
				decimal.MustFromString(tests[i].x),
				decimal.MustFromString(tests[i].y))
			assert.Equal(t, tests[i].expected, result.String(),
				"SignedPercentageDifferenceDecimal should use the selected implementation's precision")
		})
	}
}

func TestCompareSignedPercentageDifferenceDecimal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		x        string
		y        string
		target   string
		expected int
	}{
		{name: "above target", x: "3", y: "1", target: "99", expected: 1},
		{name: "equal target", x: "3", y: "1", target: "100", expected: 0},
		{name: "below target", x: "3", y: "1", target: "101", expected: -1},
		{name: "negative difference", x: "1", y: "3", target: "-99", expected: -1},
		{name: "above zero target", x: "3", y: "1", target: "0", expected: 1},
		{name: "matching values below target", x: "42.5", y: "42.5", target: "1", expected: -1},
		{name: "zero sum", x: "0", y: "0", target: "1", expected: -1},
		{name: "cancelling values", x: "5", y: "-5", target: "1", expected: -1},
		{name: "cancelling values above negative target", x: "5", y: "-5", target: "-1", expected: 1},
		{name: "cancelling values equal zero target", x: "5", y: "-5", target: "0", expected: 0},
		{name: "negative sum and difference", x: "-3", y: "-1", target: "-100", expected: 0},
		{name: "negative sum and positive difference", x: "-1", y: "-3", target: "100", expected: 0},
		{name: "boundary above target", x: "1.471", y: "1.469", target: "0.13605442176870748", expected: 1},
		{name: "boundary above target udecimal", x: "2", y: "1", target: "66.6666666666666666666", expected: 1},
		{name: "negative sum boundary above target udecimal", x: "-1", y: "-2", target: "66.6666666666666666666", expected: 1},
		{name: "rounded value differs from comparator", x: "20.000000000000000001", y: "19.999999999999999999", target: "0.00000000000000001", expected: 0},
		{name: "negative sum rounded value differs from comparator", x: "-19.999999999999999999", y: "-20.000000000000000001", target: "0.00000000000000001", expected: 0},
		{name: "cross-product precision below target", x: "1.0000000000000000001", y: "1", target: "0.00000000000000001", expected: -1},
		{name: "negative difference above negative target", x: "1", y: "1.0000000000000000001", target: "-0.00000000000000001", expected: 1},
		{name: "negative sum cross-product precision", x: "-1", y: "-1.0000000000000000001", target: "0.00000000000000001", expected: -1},
		{name: "negative 19-place target just beyond combined limit", x: "-0.8", y: "1.2", target: "-1000.0000000000000000001", expected: 1},
		{name: "opposite signs cross-product precision equal target", x: "-0.0000000000000000001", y: "0.0000000000000000126", target: "-203.2", expected: 0},
	}
	for i := range tests {
		t.Run(tests[i].name, func(t *testing.T) {
			t.Parallel()
			result := CompareSignedPercentageDifferenceDecimal(
				decimal.MustFromString(tests[i].x),
				decimal.MustFromString(tests[i].y),
				decimal.MustFromString(tests[i].target))
			assert.Equal(t, tests[i].expected, result,
				"CompareSignedPercentageDifferenceDecimal should use standard comparison semantics")
		})
	}
}

func BenchmarkCompareSignedPercentageDifferenceDecimal(b *testing.B) {
	x := decimal.MustFromFloat(1.471)
	y := decimal.MustFromFloat(1.469)
	target := decimal.MustFromFloat(0.1)
	b.ReportAllocs()
	for b.Loop() {
		CompareSignedPercentageDifferenceDecimal(x, y, target)
	}
}

func BenchmarkCompareSignedPercentageDifferenceDecimalPrecisionFallback(b *testing.B) {
	x := decimal.MustFromString("1.0000000000000000001")
	y := decimal.NewFromInt(1)
	target := decimal.MustFromString("0.00000000000000001")
	b.ReportAllocs()
	for b.Loop() {
		CompareSignedPercentageDifferenceDecimal(x, y, target)
	}
}

func TestFractionalDigits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		text     string
		expected int
	}{
		{name: "integer", text: "12"},
		{name: "fraction", text: "12.34", expected: 2},
		{name: "trailing zeroes", text: "12.3400", expected: 4},
		{name: "small negative fraction", text: "-0.001", expected: 3},
		{name: "whole number", text: "10"},
		{name: "half", text: "0.5", expected: 1},
		{name: "ten places", text: "84.9371054562", expected: 10},
		{name: "binary residue", text: "0.30000000000000004", expected: 17},
		{name: "eighteen places", text: "0.000000000000000001", expected: 18},
		{name: "nineteen places", text: "0.0000000000000000001", expected: 19},
		{name: "twenty places", text: "0.00000000000000000001", expected: 20},
		{name: "zero fraction", text: "12.000", expected: 3},
		{name: "leading point", text: ".50", expected: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, FractionalDigits(tc.text), "FractionalDigits should count the digits after the decimal point")
		})
	}
}

func TestDecimalFromFloat(t *testing.T) {
	t.Parallel()
	for value, exp := range map[float64]string{
		0.1:                 "0.1",
		0.30000000000000004: "0.30000000000000004",
		123456.789:          "123456.789",
		-0.00000001:         "-0.00000001",
		1e21:                "1000000000000000000000",
		0:                   "0",
	} {
		d, err := DecimalFromFloat(value)
		require.NoErrorf(t, err, "DecimalFromFloat must not error for %v", value)
		assert.Equalf(t, exp, d.String(), "DecimalFromFloat should return the shortest decimal which rounds to %v", value)
	}
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		_, err := DecimalFromFloat(value)
		assert.ErrorIsf(t, err, errNonFiniteFloat, "DecimalFromFloat should error for %v", value)
	}
	for value, exp := range map[float64]string{
		1e-20:                       "0.00000000000000000001",
		math.SmallestNonzeroFloat64: "0." + strings.Repeat("0", 323) + "5",
	} {
		d, err := DecimalFromFloat(value)
		if fractionalDigits := len(exp) - len("0."); decimal.MaxFractionalDigits != 0 && decimal.MaxFractionalDigits < fractionalDigits {
			assert.Errorf(t, err, "DecimalFromFloat should error when the selected implementation cannot hold every digit of %v", value)
			continue
		}
		require.NoErrorf(t, err, "DecimalFromFloat must not error when the selected implementation holds every digit of %v", value)
		assert.Equalf(t, exp, d.String(), "DecimalFromFloat should keep every digit of %v", value)
	}
}

func TestDecimalSumOfFloats(t *testing.T) {
	t.Parallel()
	sum, err := DecimalSumOfFloats(0.1, 0.2)
	require.NoError(t, err, "DecimalSumOfFloats must not error")
	assert.Equal(t, "0.3", sum.String(), "DecimalSumOfFloats should add without float rounding error")
	sum, err = DecimalSumOfFloats(0.000123, -1.5)
	require.NoError(t, err, "DecimalSumOfFloats must not error for a negative value")
	assert.Equal(t, "-1.499877", sum.String(), "DecimalSumOfFloats should add a negative value")
	_, err = DecimalSumOfFloats(math.NaN(), 1)
	assert.ErrorIs(t, err, errNonFiniteFloat, "DecimalSumOfFloats should error for a non-finite first value")
	_, err = DecimalSumOfFloats(1, math.Inf(1))
	assert.ErrorIs(t, err, errNonFiniteFloat, "DecimalSumOfFloats should error for a non-finite second value")
}

func TestFloatQuotientOfDecimals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		dividend, divisor string
		exp               float64
	}{
		// Dividing the floats gives 2.9999999999999996
		{dividend: "0.3", divisor: "0.1", exp: 3},
		// Dividing the decimals at 16 decimal places gives 0.6666666666666667, which is not the nearest float
		{dividend: "2", divisor: "3", exp: 2.0 / 3.0},
		{dividend: "-1", divisor: "4", exp: -0.25},
		{dividend: "1", divisor: "0", exp: 0},
		{dividend: "0", divisor: "0", exp: 0},
	} {
		got := FloatQuotientOfDecimals(decimal.MustFromString(tc.dividend), decimal.MustFromString(tc.divisor))
		assert.Equalf(t, tc.exp, got, "FloatQuotientOfDecimals should return the nearest float to %s / %s", tc.dividend, tc.divisor)
	}
	// The default backend holds decimals with more fractional digits than math/big parses, which the other cannot hold
	if decimal.MaxFractionalDigits == 0 {
		// By default shopspring refuses to decode exponents beyond 10,000, so build 3e-1000001 with exact multiplication instead
		tiny := decimal.MustFromString("0.3")
		exponentStep := decimal.MustFromString("1e-10000")
		for range 100 {
			tiny = tiny.Mul(exponentStep)
		}
		assert.Zero(t, FloatQuotientOfDecimals(tiny, decimal.NewFromInt(1)), "FloatQuotientOfDecimals should return zero for a dividend math/big cannot parse")
		assert.Zero(t, FloatQuotientOfDecimals(decimal.NewFromInt(1), tiny), "FloatQuotientOfDecimals should return zero for a divisor math/big cannot parse")
	}
}

func TestCalculateNetProfit(t *testing.T) {
	t.Parallel()
	amount := float64(5)
	priceThen := float64(1)
	priceNow := float64(10)
	costs := float64(1)
	actualResult := CalculateNetProfit(amount, priceThen, priceNow, costs)
	if expectedOutput := float64(44); expectedOutput != actualResult {
		t.Errorf(
			"Expected '%f'. Actual '%f'.", expectedOutput, actualResult)
	}
}

func TestRoundFloat(t *testing.T) {
	t.Parallel()
	// mapping of input vs expected result : map[precision]map[testedValue]expectedOutput
	testTableValues := map[int]map[float64]float64{
		0: {
			2.23456789:  2,
			-2.23456789: -2,
		},
		1: {
			2.23456789:  2.2,
			-2.23456789: -2.2,
		},
		2: {
			2.23456789:  2.23,
			-2.23456789: -2.23,
		},
		4: {
			2.23456789:  2.2346,
			-2.23456789: -2.2346,
		},
		8: {
			2.23456781:  2.23456781,
			-2.23456781: -2.23456781,
		},
	}

	for precision, values := range testTableValues {
		for testInput, expectedOutput := range values {
			actualOutput := RoundFloat(testInput, precision)
			if actualOutput != expectedOutput {
				t.Errorf("RoundFloat Expected '%v'. Actual '%v' on precision %d",
					expectedOutput, actualOutput, precision)
			}
		}
	}
}

func TestSortinoRatio(t *testing.T) {
	t.Parallel()
	rfr := 0.001
	figures := []float64{0.10, 0.04, 0.15, -0.05, 0.20, -0.02, 0.08, -0.06, 0.13, 0.23}
	avg, err := ArithmeticMean(figures)
	if err != nil {
		t.Error(err)
	}
	_, err = SortinoRatio(nil, rfr, avg)
	assert.ErrorIs(t, err, errZeroValue)

	var r float64
	r, err = SortinoRatio(figures, rfr, avg)
	if err != nil {
		t.Error(err)
	}
	if r != 3.0377875479459906 {
		t.Errorf("expected 3.0377875479459906, received %v", r)
	}
	avg, err = FinancialGeometricMean(figures)
	if err != nil {
		t.Error(err)
	}
	r, err = SortinoRatio(figures, rfr, avg)
	if err != nil {
		t.Error(err)
	}
	if r != 2.8712802265603243 {
		t.Errorf("expected 2.525203164136098, received %v", r)
	}

	// this follows and matches the example calculation from
	// https://www.wallstreetmojo.com/sortino-ratio/
	example := []float64{
		0.1,
		0.12,
		0.07,
		-0.03,
		0.08,
		-0.04,
		0.15,
		0.2,
		0.12,
		0.06,
		-0.03,
		0.02,
	}
	avg, err = ArithmeticMean(example)
	if err != nil {
		t.Error(err)
	}
	r, err = SortinoRatio(example, 0.06, avg)
	if err != nil {
		t.Error(err)
	}
	if rr := math.Round(r*10) / 10; rr != 0.2 {
		t.Errorf("expected 0.2, received %v", rr)
	}
}

func TestInformationRatio(t *testing.T) {
	t.Parallel()
	figures := []float64{0.0665, 0.0283, 0.0911, 0.0008, -0.0203, -0.0978, 0.0164, -0.0537, 0.078, 0.0032, 0.0249, 0}
	comparisonFigures := []float64{0.0216, 0.0048, 0.036, 0.0303, 0.0043, -0.0694, 0.0179, -0.0918, 0.0787, 0.0297, 0.003, 0}
	avg, err := ArithmeticMean(figures)
	if err != nil {
		t.Error(err)
	}
	if avg != 0.01145 {
		t.Error(avg)
	}
	var avgComparison float64
	avgComparison, err = ArithmeticMean(comparisonFigures)
	if err != nil {
		t.Error(err)
	}
	if avgComparison != 0.005425 {
		t.Error(avgComparison)
	}

	eachDiff := make([]float64, len(figures))
	for i := range figures {
		eachDiff[i] = figures[i] - comparisonFigures[i]
	}
	stdDev, err := PopulationStandardDeviation(eachDiff)
	if err != nil {
		t.Error(err)
	}
	if stdDev != 0.028992588851865803 {
		t.Error(stdDev)
	}
	information := (avg - avgComparison) / stdDev
	if information != 0.20781172839666107 {
		t.Errorf("expected %v received %v", 0.20781172839666107, information)
	}
	var information2 float64
	information2, err = InformationRatio(figures, comparisonFigures, avg, avgComparison)
	if err != nil {
		t.Error(err)
	}
	if information != information2 {
		t.Error(information2)
	}

	_, err = InformationRatio(figures, []float64{1}, avg, avgComparison)
	assert.ErrorIs(t, err, errInformationBadLength)
}

func TestCalmarRatio(t *testing.T) {
	t.Parallel()
	_, err := CalmarRatio(0, 0, 0, 0)
	assert.ErrorIs(t, err, errCalmarHighest)

	var ratio float64
	ratio, err = CalmarRatio(50000, 15000, 0.2, 0.1)
	if err != nil {
		t.Error(err)
	}
	if ratio != 0.14285714285714288 {
		t.Error(ratio)
	}
}

func TestCAGR(t *testing.T) {
	t.Parallel()
	_, err := CompoundAnnualGrowthRate(
		0,
		0,
		0,
		0)
	assert.ErrorIs(t, err, errCAGRNoIntervals)

	_, err = CompoundAnnualGrowthRate(
		0,
		0,
		0,
		1)
	assert.ErrorIs(t, err, errCAGRZeroOpenValue)

	var cagr float64
	cagr, err = CompoundAnnualGrowthRate(
		100,
		147,
		1,
		1)
	if err != nil {
		t.Error(err)
	}
	if cagr != 47 {
		t.Error("expected 47%")
	}
	cagr, err = CompoundAnnualGrowthRate(
		100,
		147,
		365,
		365)
	if err != nil {
		t.Error(err)
	}
	if cagr != 47 {
		t.Error("expected 47%")
	}

	cagr, err = CompoundAnnualGrowthRate(
		100,
		200,
		1,
		20)
	if err != nil {
		t.Error(err)
	}
	if cagr != 3.5264923841377582 {
		t.Error("expected 3.53%")
	}
}

func TestCalculateSharpeRatio(t *testing.T) {
	t.Parallel()
	result, err := SharpeRatio(nil, 0, 0)
	assert.ErrorIs(t, err, errZeroValue)

	if result != 0 {
		t.Error("expected 0")
	}

	result, err = SharpeRatio([]float64{0.026}, 0.017, 0.026)
	if err != nil {
		t.Error(err)
	}
	if result != 0 {
		t.Error("expected 0")
	}

	// this follows and matches the example calculation (without rounding) from
	// https://www.educba.com/sharpe-ratio-formula/
	returns := []float64{
		-0.0005,
		-0.0065,
		-0.0113,
		0.0031,
		-0.0112,
		0.0056,
		0.0156,
		0.0048,
		0.0012,
		0.0038,
		-0.0008,
		0.0032,
		0,
		-0.0128,
		-0.0058,
		0.003,
		0.0042,
		0.0055,
		0.0009,
	}
	var avg float64
	avg, err = ArithmeticMean(returns)
	if err != nil {
		t.Error(err)
	}
	result, err = SharpeRatio(returns, -0.0017, avg)
	if err != nil {
		t.Error(err)
	}
	result = math.Round(result*100) / 100
	if result != 0.26 {
		t.Errorf("expected 0.26, received %v", result)
	}
}

func TestStandardDeviation2(t *testing.T) {
	t.Parallel()
	r := []float64{9, 2, 5, 4, 12, 7}
	mean, err := ArithmeticMean(r)
	require.NoError(t, err, "ArithmeticMean must not error")
	superMean := make([]float64, len(r))
	for i := range r {
		result := math.Pow(r[i]-mean, 2)
		superMean[i] = result
	}
	superMeany := (superMean[0] + superMean[1] + superMean[2] + superMean[3] + superMean[4] + superMean[5]) / 5
	manualCalculation := math.Sqrt(superMeany)
	var codeCalcu float64
	codeCalcu, err = SampleStandardDeviation(r)
	require.NoError(t, err, "SampleStandardDeviation must not error")
	assert.Truef(t, manualCalculation == codeCalcu || codeCalcu == 3.619, "SampleStandardDeviation should equal manual calculation or 3.619, got %v", codeCalcu)
}

func TestGeometricAverage(t *testing.T) {
	t.Parallel()
	values := []float64{1, 2, 3, 4, 5, 6, 7, 8}
	_, err := GeometricMean(nil)
	assert.ErrorIs(t, err, errZeroValue)

	var mean float64
	mean, err = GeometricMean(values)
	if err != nil {
		t.Error(err)
	}
	if mean != 3.764350599503129 {
		t.Errorf("expected %v, received %v", 3.95, mean)
	}

	values = []float64{15, 12, 13, 19, 10}
	mean, err = GeometricMean(values)
	if err != nil {
		t.Error(err)
	}
	if mean != 13.477020583645698 {
		t.Errorf("expected %v, received %v", 13.50, mean)
	}

	values = []float64{-1, 12, 13, 19, 10}
	mean, err = GeometricMean(values)
	assert.ErrorIs(t, err, errGeometricNegative)

	if mean != 0 {
		t.Errorf("expected %v, received %v", 0, mean)
	}
}

func TestFinancialGeometricAverage(t *testing.T) {
	t.Parallel()
	values := []float64{1, 2, 3, 4, 5, 6, 7, 8}
	_, err := FinancialGeometricMean(nil)
	assert.ErrorIs(t, err, errZeroValue)

	var mean float64
	mean, err = FinancialGeometricMean(values)
	if err != nil {
		t.Error(err)
	}
	if mean != 3.9541639996482028 {
		t.Errorf("expected %v, received %v", 3.95, mean)
	}

	values = []float64{15, 12, 13, 19, 10}
	mean, err = FinancialGeometricMean(values)
	if err != nil {
		t.Error(err)
	}
	if mean != 13.49849123325646 {
		t.Errorf("expected %v, received %v", 13.50, mean)
	}

	values = []float64{-1, 12, 13, 19, 10}
	mean, err = FinancialGeometricMean(values)
	if err != nil {
		t.Error(err)
	}
	if mean != 0 {
		t.Errorf("expected %v, received %v", 0, mean)
	}

	values = []float64{-2, 12, 13, 19, 10}
	_, err = FinancialGeometricMean(values)
	assert.ErrorIs(t, err, errNegativeValueOutOfRange)
}

func TestArithmeticAverage(t *testing.T) {
	t.Parallel()
	values := []float64{1, 2, 3, 4, 5, 6, 7, 8}
	_, err := ArithmeticMean(nil)
	assert.ErrorIs(t, err, errZeroValue)

	var avg float64
	avg, err = ArithmeticMean(values)
	if err != nil {
		t.Error(err)
	}
	if avg != 4.5 {
		t.Error("expected 4.5")
	}
}

func TestDecimalSortinoRatio(t *testing.T) {
	t.Parallel()
	rfr := decimal.MustFromFloat(0.001)
	figures := []decimal.Decimal{
		decimal.MustFromFloat(0.10),
		decimal.MustFromFloat(0.04),
		decimal.MustFromFloat(0.15),
		decimal.MustFromFloat(-0.05),
		decimal.MustFromFloat(0.20),
		decimal.MustFromFloat(-0.02),
		decimal.MustFromFloat(0.08),
		decimal.MustFromFloat(-0.06),
		decimal.MustFromFloat(0.13),
		decimal.MustFromFloat(0.23),
	}
	avg, err := DecimalArithmeticMean(figures)
	require.NoError(t, err)
	_, err = DecimalSortinoRatio(nil, rfr, avg)
	assert.ErrorIs(t, err, errZeroValue)

	r, err := DecimalSortinoRatio(figures, rfr, avg)
	assert.ErrorIs(t, err, ErrInexactConversion)
	rf, exact := r.Float64()
	assert.False(t, exact)
	assert.Equal(t, 3.0377875479459906, rf)

	avg, err = DecimalFinancialGeometricMean(figures)
	require.NoError(t, err)
	r, err = DecimalSortinoRatio(figures, rfr, avg)
	assert.ErrorIs(t, err, ErrInexactConversion)
	assert.Equal(t, expectedDecimalSortinoRatio, r.String(),
		"Sortino ratio should use the selected implementation's arithmetic")

	// this follows and matches the example calculation from
	// https://www.wallstreetmojo.com/sortino-ratio/
	example := []decimal.Decimal{
		decimal.MustFromFloat(0.1),
		decimal.MustFromFloat(0.12),
		decimal.MustFromFloat(0.07),
		decimal.MustFromFloat(-0.03),
		decimal.MustFromFloat(0.08),
		decimal.MustFromFloat(-0.04),
		decimal.MustFromFloat(0.15),
		decimal.MustFromFloat(0.2),
		decimal.MustFromFloat(0.12),
		decimal.MustFromFloat(0.06),
		decimal.MustFromFloat(-0.03),
		decimal.MustFromFloat(0.02),
	}
	avg, err = DecimalArithmeticMean(example)
	require.NoError(t, err)
	r, err = DecimalSortinoRatio(example, decimal.MustFromFloat(0.06), avg)
	assert.ErrorIs(t, err, ErrInexactConversion)
	assert.True(t, r.Round(1).Equal(decimal.MustFromFloat(0.2)))
}

func TestDecimalInformationRatio(t *testing.T) {
	t.Parallel()
	figures := []decimal.Decimal{
		decimal.MustFromFloat(0.0665),
		decimal.MustFromFloat(0.0283),
		decimal.MustFromFloat(0.0911),
		decimal.MustFromFloat(0.0008),
		decimal.MustFromFloat(-0.0203),
		decimal.MustFromFloat(-0.0978),
		decimal.MustFromFloat(0.0164),
		decimal.MustFromFloat(-0.0537),
		decimal.MustFromFloat(0.078),
		decimal.MustFromFloat(0.0032),
		decimal.MustFromFloat(0.0249),
		decimal.Zero,
	}
	comparisonFigures := []decimal.Decimal{
		decimal.MustFromFloat(0.0216),
		decimal.MustFromFloat(0.0048),
		decimal.MustFromFloat(0.036),
		decimal.MustFromFloat(0.0303),
		decimal.MustFromFloat(0.0043),
		decimal.MustFromFloat(-0.0694),
		decimal.MustFromFloat(0.0179),
		decimal.MustFromFloat(-0.0918),
		decimal.MustFromFloat(0.0787),
		decimal.MustFromFloat(0.0297),
		decimal.MustFromFloat(0.003),
		decimal.Zero,
	}
	avg, err := DecimalArithmeticMean(figures)
	require.NoError(t, err)
	assert.True(t, decimal.MustFromFloat(0.01145).Equal(avg))

	avgComparison, err := DecimalArithmeticMean(comparisonFigures)
	require.NoError(t, err)
	assert.True(t, decimal.MustFromFloat(0.005425).Equal(avgComparison))

	eachDiff := make([]decimal.Decimal, len(figures))
	for i := range figures {
		eachDiff[i] = figures[i].Sub(comparisonFigures[i])
	}
	stdDev, err := DecimalPopulationStandardDeviation(eachDiff)
	require.ErrorIs(t, err, ErrInexactConversion)
	assert.Equal(t, expectedDecimalInformationDeviation, stdDev.String(),
		"standard deviation should use the selected implementation's arithmetic")

	information := avg.Sub(avgComparison).Div(stdDev)
	assert.Equal(t, expectedDecimalInformationRatio, information.String(),
		"information ratio should use the selected implementation's arithmetic")

	information2, err := DecimalInformationRatio(figures, comparisonFigures, avg, avgComparison)
	require.NoError(t, err)
	assert.Equal(t, information, information2)

	_, err = DecimalInformationRatio(figures, []decimal.Decimal{decimal.NewFromInt(1)}, avg, avgComparison)
	assert.ErrorIs(t, err, errInformationBadLength)
}

func TestDecimalCalmarRatio(t *testing.T) {
	t.Parallel()
	_, err := DecimalCalmarRatio(decimal.Zero, decimal.Zero, decimal.Zero, decimal.Zero)
	assert.ErrorIs(t, err, errCalmarHighest)

	var ratio decimal.Decimal
	ratio, err = DecimalCalmarRatio(
		decimal.NewFromInt(50000),
		decimal.NewFromInt(15000),
		decimal.MustFromFloat(0.2),
		decimal.MustFromFloat(0.1))
	if err != nil {
		t.Error(err)
	}
	assert.Equal(t, expectedDecimalCalmarRatio, ratio.String(),
		"Calmar ratio should use the selected implementation's arithmetic")
}

func TestDecimalCalculateSharpeRatio(t *testing.T) {
	t.Parallel()
	result, err := DecimalSharpeRatio(nil, decimal.Zero, decimal.Zero)
	assert.ErrorIs(t, err, errZeroValue)

	if !result.IsZero() {
		t.Error("expected 0")
	}

	result, err = DecimalSharpeRatio([]decimal.Decimal{decimal.MustFromFloat(0.026)}, decimal.MustFromFloat(0.017), decimal.MustFromFloat(0.026))
	if err != nil {
		t.Error(err)
	}
	if !result.IsZero() {
		t.Error("expected 0")
	}

	// this follows and matches the example calculation (without rounding) from
	// https://www.educba.com/sharpe-ratio-formula/
	returns := []decimal.Decimal{
		decimal.MustFromFloat(-0.0005),
		decimal.MustFromFloat(-0.0065),
		decimal.MustFromFloat(-0.0113),
		decimal.MustFromFloat(0.0031),
		decimal.MustFromFloat(-0.0112),
		decimal.MustFromFloat(0.0056),
		decimal.MustFromFloat(0.0156),
		decimal.MustFromFloat(0.0048),
		decimal.MustFromFloat(0.0012),
		decimal.MustFromFloat(0.0038),
		decimal.MustFromFloat(-0.0008),
		decimal.MustFromFloat(0.0032),
		decimal.Zero,
		decimal.MustFromFloat(-0.0128),
		decimal.MustFromFloat(-0.0058),
		decimal.MustFromFloat(0.003),
		decimal.MustFromFloat(0.0042),
		decimal.MustFromFloat(0.0055),
		decimal.MustFromFloat(0.0009),
	}
	var avg decimal.Decimal
	avg, err = DecimalArithmeticMean(returns)
	if err != nil {
		t.Error(err)
	}
	result, err = DecimalSharpeRatio(returns, decimal.MustFromFloat(-0.0017), avg)
	if err != nil {
		t.Error(err)
	}
	result = result.Round(2)
	if !result.Equal(decimal.MustFromFloat(0.26)) {
		t.Errorf("expected 0.26, received %v", result)
	}
}

func TestDecimalStandardDeviation2(t *testing.T) {
	t.Parallel()
	r := []decimal.Decimal{
		decimal.NewFromInt(9),
		decimal.NewFromInt(2),
		decimal.NewFromInt(5),
		decimal.NewFromInt(4),
		decimal.NewFromInt(12),
		decimal.NewFromInt(7),
	}
	mean, err := DecimalArithmeticMean(r)
	require.NoError(t, err, "DecimalArithmeticMean must not error")
	superMean := make([]decimal.Decimal, len(r))
	for i := range r {
		result := r[i].Sub(mean).Pow(decimal.NewFromInt(2))
		superMean[i] = result
	}
	superMeany := superMean[0].Add(superMean[1].Add(superMean[2].Add(superMean[3].Add(superMean[4].Add(superMean[5]))))).Div(decimal.NewFromInt(5))
	manualCalculation := decimal.MustFromFloat(math.Sqrt(superMeany.InexactFloat64()))
	var codeCalcu decimal.Decimal
	codeCalcu, err = DecimalSampleStandardDeviation(r)
	// The sample variance of 13.1 has no exact float representation
	assert.ErrorIs(t, err, ErrInexactConversion, "DecimalSampleStandardDeviation should report the inexact variance conversion")
	assert.Truef(t, manualCalculation.Equal(codeCalcu), "DecimalSampleStandardDeviation should equal manual calculation %v, got %v", manualCalculation, codeCalcu)

	for _, tc := range []struct {
		name     string
		values   []decimal.Decimal
		expected decimal.Decimal
		err      error
	}{
		{name: "no values", expected: decimal.Zero},
		{name: "one value", values: []decimal.Decimal{decimal.NewFromInt(5)}, expected: decimal.Zero},
		{name: "two values", values: []decimal.Decimal{decimal.MustFromString("4.1"), decimal.MustFromString("2.1")}, expected: decimal.MustFromString("1.4142135623730951")},
		{name: "identical values", values: []decimal.Decimal{decimal.NewFromInt(5), decimal.NewFromInt(5)}, expected: decimal.Zero},
		{name: "four values with repeats", values: []decimal.Decimal{decimal.MustFromString("-0.125"), decimal.MustFromString("-0.125"), decimal.MustFromString("0.125"), decimal.MustFromString("-0.125")}, expected: decimal.MustFromString("0.125")},
		{name: "negative values ending at zero", values: []decimal.Decimal{decimal.NewFromInt(-1), decimal.MustFromString("-0.5"), decimal.MustFromString("-0.5"), decimal.MustFromString("-0.5"), decimal.Zero}, expected: decimal.MustFromString("0.3535533905932738")},
		{name: "variance overflows float64", values: []decimal.Decimal{decimal.MustFromString("1e154"), decimal.MustFromString("-1e154")}, expected: decimal.Zero, err: errNonFiniteFloat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := DecimalSampleStandardDeviation(tc.values)
			require.ErrorIs(t, err, tc.err, "DecimalSampleStandardDeviation must return the expected error")
			assert.Truef(t, tc.expected.Equal(result), "DecimalSampleStandardDeviation should return %v, got %v", tc.expected, result)
		})
	}
}

func TestDecimalGeometricAverage(t *testing.T) {
	t.Parallel()
	values := []decimal.Decimal{
		decimal.NewFromInt(1),
		decimal.NewFromInt(2),
		decimal.NewFromInt(3),
		decimal.NewFromInt(4),
		decimal.NewFromInt(5),
		decimal.NewFromInt(6),
		decimal.NewFromInt(7),
		decimal.NewFromInt(8),
	}
	_, err := DecimalGeometricMean(nil)
	assert.ErrorIs(t, err, errZeroValue)

	var mean decimal.Decimal
	mean, err = DecimalGeometricMean(values)
	if err != nil {
		t.Error(err)
	}
	if !mean.Equal(decimal.MustFromFloat(3.764350599503129)) {
		t.Errorf("expected %v, received %v", 3.95, mean)
	}

	values = []decimal.Decimal{
		decimal.NewFromInt(15),
		decimal.NewFromInt(12),
		decimal.NewFromInt(13),
		decimal.NewFromInt(19),
		decimal.NewFromInt(10),
	}
	mean, err = DecimalGeometricMean(values)
	if err != nil {
		t.Error(err)
	}
	if !mean.Equal(decimal.MustFromFloat(13.477020583645698)) {
		t.Errorf("expected %v, received %v", 13.50, mean)
	}

	values = []decimal.Decimal{
		decimal.NewFromInt(-1),
		decimal.NewFromInt(12),
		decimal.NewFromInt(13),
		decimal.NewFromInt(19),
		decimal.NewFromInt(10),
	}
	mean, err = DecimalGeometricMean(values)
	assert.ErrorIs(t, err, errGeometricNegative)

	if !mean.IsZero() {
		t.Errorf("expected %v, received %v", 0, mean)
	}
}

func TestDecimalFinancialGeometricAverage(t *testing.T) {
	t.Parallel()
	values := []decimal.Decimal{
		decimal.NewFromInt(1),
		decimal.NewFromInt(2),
		decimal.NewFromInt(3),
		decimal.NewFromInt(4),
		decimal.NewFromInt(5),
		decimal.NewFromInt(6),
		decimal.NewFromInt(7),
		decimal.NewFromInt(8),
	}
	_, err := DecimalFinancialGeometricMean(nil)
	assert.ErrorIs(t, err, errZeroValue)

	var mean decimal.Decimal
	mean, err = DecimalFinancialGeometricMean(values)
	if err != nil {
		t.Error(err)
	}
	if !mean.Equal(decimal.MustFromFloat(3.9541639996482028)) {
		t.Errorf("expected %v, received %v", 3.95, mean)
	}

	values = []decimal.Decimal{
		decimal.NewFromInt(15),
		decimal.NewFromInt(12),
		decimal.NewFromInt(13),
		decimal.NewFromInt(19),
		decimal.NewFromInt(10),
	}
	mean, err = DecimalFinancialGeometricMean(values)
	if err != nil {
		t.Error(err)
	}
	if !mean.Equal(decimal.MustFromFloat(13.49849123325646)) {
		t.Errorf("expected %v, received %v", 13.50, mean)
	}

	values = []decimal.Decimal{
		decimal.NewFromInt(-1),
		decimal.NewFromInt(12),
		decimal.NewFromInt(13),
		decimal.NewFromInt(19),
		decimal.NewFromInt(10),
	}
	mean, err = DecimalFinancialGeometricMean(values)
	if err != nil {
		t.Error(err)
	}
	if !mean.IsZero() {
		t.Errorf("expected %v, received %v", 0, mean)
	}

	values = []decimal.Decimal{
		decimal.NewFromInt(-2),
		decimal.NewFromInt(12),
		decimal.NewFromInt(13),
		decimal.NewFromInt(19),
		decimal.NewFromInt(10),
	}
	_, err = DecimalFinancialGeometricMean(values)
	assert.ErrorIs(t, err, errNegativeValueOutOfRange)
}

func TestDecimalArithmeticAverage(t *testing.T) {
	t.Parallel()
	values := []decimal.Decimal{
		decimal.NewFromInt(1),
		decimal.NewFromInt(2),
		decimal.NewFromInt(3),
		decimal.NewFromInt(4),
		decimal.NewFromInt(5),
		decimal.NewFromInt(6),
		decimal.NewFromInt(7),
		decimal.NewFromInt(8),
	}
	_, err := DecimalArithmeticMean(nil)
	assert.ErrorIs(t, err, errZeroValue)

	var avg decimal.Decimal
	avg, err = DecimalArithmeticMean(values)
	if err != nil {
		t.Error(err)
	}
	if !avg.Equal(decimal.MustFromFloat(4.5)) {
		t.Error("expected 4.5")
	}
}

func TestDecimalPow(t *testing.T) {
	t.Parallel()
	pow := DecimalPow(decimal.NewFromInt(2), decimal.NewFromInt(2))
	if !pow.Equal(decimal.NewFromInt(4)) {
		t.Errorf("received '%v' expected '%v'", pow, 4)
	}

	// zero
	pow = DecimalPow(decimal.Zero, decimal.NewFromInt(1))
	if !pow.Equal(decimal.Zero) {
		t.Errorf("received '%v' expected '%v'", pow, 0)
	}

	// inf
	pow = DecimalPow(decimal.Zero, decimal.NewFromInt(-3))
	if !pow.Equal(decimal.Zero) {
		t.Errorf("received '%v' expected '%v'", pow, 0)
	}

	// nan
	pow = DecimalPow(decimal.NewFromInt(-1), decimal.MustFromFloat(0.1111))
	if !pow.Equal(decimal.Zero) {
		t.Errorf("received '%v' expected '%v'", pow, 0)
	}
}
