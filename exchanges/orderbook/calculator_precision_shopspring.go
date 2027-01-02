//go:build !udecimal_on

package orderbook

import (
	"fmt"
	stdmath "math"
	"math/bits"

	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

const maxFastDecimalExp = 18

var (
	pow10Int64 = [19]int64{
		1, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9,
		1e10, 1e11, 1e12, 1e13, 1e14, 1e15, 1e16, 1e17, 1e18,
	}
	minInt64Decimal = decimal.MustFromString("-9223372036854775808")
	maxInt64Decimal = decimal.MustFromString("9223372036854775807")
)

func newShopspringDecimal(coef int64, exp int32) decimal.Decimal {
	if coef == 0 {
		return decimal.Zero
	}
	return decimal.NewFromInt(coef).Shift(exp)
}

// extractDecimalInt64 extracts an exact (coefficient, exponent) pair from d
// without allocating when d fits in int64 and exp is within [-maxFastDecimalExp, maxFastDecimalExp].
func extractDecimalInt64(d decimal.Decimal) (coef int64, exp int32, ok bool) {
	exp = d.Exponent()
	if exp < -maxFastDecimalExp || exp > maxFastDecimalExp {
		return 0, 0, false
	}
	d0 := d.Shift(-exp)
	if d0.Cmp(minInt64Decimal) < 0 || d0.Cmp(maxInt64Decimal) > 0 {
		return 0, 0, false
	}
	return d0.CoefficientInt64(), exp, true
}

func scaleExecutionAmount(amount decimal.Decimal) decimal.Decimal {
	return amount
}

func unscaleExecutionAmount(amount decimal.Decimal) decimal.Decimal {
	return amount
}

// executionState accumulates exact orderbook totals in int64 fixed-point
// registers (coefficient * 10^exponent) while every intermediate value stays
// within int64 bounds, matching shopspring's unbounded decimal arithmetic.
// If any level or product overflows int64 or exceeds maxFastDecimalExp, it
// upgrades once to full decimal.Decimal arithmetic without losing exactness.
type executionState struct {
	orderAmount decimal.Decimal
	multiplier  decimal.Decimal

	fast      bool
	orderCoef int64
	orderExp  int32
	multCoef  int64
	multExp   int32

	execCoef     int64
	execExp      int32
	remCoef      int64
	quoteCoef    int64
	quoteExp     int32
	hasQuote     bool
	marginalCoef int64
	marginalExp  int32
	levelsUsed   uint64

	// Fallback decimal state used after upgrading from fast mode.
	executed  decimal.Decimal
	remaining decimal.Decimal
	quote     decimal.Decimal
	marginal  decimal.Decimal
}

func newExecutionState(orderAmount, multiplier decimal.Decimal) executionState {
	s := executionState{
		orderAmount: orderAmount,
		multiplier:  multiplier,
		remaining:   orderAmount,
	}
	orderCoef, orderExp, okOrder := extractDecimalInt64(orderAmount)
	if !okOrder {
		return s
	}
	multCoef, multExp, okMult := extractDecimalInt64(multiplier)
	if !okMult {
		return s
	}
	s.fast = true
	s.orderCoef = orderCoef
	s.orderExp = orderExp
	s.multCoef = multCoef
	s.multExp = multExp
	s.execExp = orderExp
	s.remCoef = orderCoef
	return s
}

func (s *executionState) upgrade() {
	if !s.fast {
		return
	}
	s.executed = newShopspringDecimal(s.execCoef, s.execExp)
	s.remaining = newShopspringDecimal(s.remCoef, s.execExp)
	if s.hasQuote {
		s.quote = newShopspringDecimal(s.quoteCoef, s.quoteExp)
	}
	if s.levelsUsed > 0 {
		s.marginal = newShopspringDecimal(s.marginalCoef, s.marginalExp)
	}
	s.fast = false
}

func (s *executionState) addQuoteInt64(prodCoef int64, prodExp int32) bool {
	if !s.hasQuote {
		s.quoteCoef = prodCoef
		s.quoteExp = prodExp
		s.hasQuote = true
		return true
	}
	if prodExp == s.quoteExp {
		sum, ok := addInt64Exact(s.quoteCoef, prodCoef)
		if !ok {
			return false
		}
		s.quoteCoef = sum
		return true
	}
	if prodExp > s.quoteExp {
		scaled, ok := rescaleInt64Up(prodCoef, prodExp-s.quoteExp)
		if !ok {
			return false
		}
		sum, ok := addInt64Exact(s.quoteCoef, scaled)
		if !ok {
			return false
		}
		s.quoteCoef = sum
		return true
	}
	scaled, ok := rescaleInt64Up(s.quoteCoef, s.quoteExp-prodExp)
	if !ok {
		return false
	}
	sum, ok := addInt64Exact(scaled, prodCoef)
	if !ok {
		return false
	}
	s.quoteCoef = sum
	s.quoteExp = prodExp
	return true
}

func (s *executionState) addLevelGeneric(l Levels, i int) (done, fullExact bool, err error) {
	levelAmount, err := levelDecimal(l[i].Amount, l[i].StrAmount)
	if err != nil {
		return false, false, fmt.Errorf("%w: level %d has invalid amount %q: %w", ErrOrderbookInvalid, i, levelInput(l[i].Amount, l[i].StrAmount), err)
	}
	if !levelAmount.IsPositive() {
		return false, false, fmt.Errorf("%w: level %d has invalid amount %q", ErrOrderbookInvalid, i, levelInput(l[i].Amount, l[i].StrAmount))
	}
	levelPrice, err := levelDecimal(l[i].Price, l[i].StrPrice)
	if err != nil {
		return false, false, fmt.Errorf("%w: level %d has invalid price %q: %w", ErrOrderbookInvalid, i, levelInput(l[i].Price, l[i].StrPrice), err)
	}
	if !levelPrice.IsPositive() {
		return false, false, fmt.Errorf("%w: level %d has invalid price %q", ErrOrderbookInvalid, i, levelInput(l[i].Price, l[i].StrPrice))
	}

	used := s.remaining
	if !s.remaining.GreaterThan(levelAmount) {
		fullExact = s.remaining.Equal(levelAmount)
		levelQuote := used.Mul(levelPrice)
		if s.hasQuote {
			s.quote = s.quote.Add(levelQuote)
		} else {
			s.quote = levelQuote
		}
		s.executed = s.orderAmount
		s.remaining = decimal.Zero
		s.marginal = levelPrice
		s.levelsUsed++
		return true, fullExact, nil
	}

	if i == 0 {
		s.executed = levelAmount
	} else {
		s.executed = s.executed.Add(levelAmount)
	}
	s.remaining = s.remaining.Sub(levelAmount)
	levelQuote := levelAmount.Mul(levelPrice)
	if s.hasQuote {
		s.quote = s.quote.Add(levelQuote)
	} else {
		s.quote = levelQuote
		s.hasQuote = true
	}
	s.marginal = levelPrice
	s.levelsUsed++
	return false, false, nil
}

func (s *executionState) execute(l Levels) (ExecutionCalculation, error) {
	n := len(l)
	fullLiquidityExact := false
	filled := false

	for i := range n {
		if !s.fast {
			done, fullExact, err := s.addLevelGeneric(l, i)
			if err != nil {
				return ExecutionCalculation{}, err
			}
			if done {
				filled = true
				fullLiquidityExact = i == n-1 && fullExact
				break
			}
			continue
		}

		aCoef, aExp, fastOK, err := parseLevelInt64(l[i].Amount, l[i].StrAmount)
		if err != nil {
			return ExecutionCalculation{}, fmt.Errorf("%w: level %d has invalid amount %q: %w", ErrOrderbookInvalid, i, levelInput(l[i].Amount, l[i].StrAmount), err)
		}
		if fastOK && aCoef <= 0 {
			return ExecutionCalculation{}, fmt.Errorf("%w: level %d has invalid amount %q", ErrOrderbookInvalid, i, levelInput(l[i].Amount, l[i].StrAmount))
		}
		if !fastOK {
			s.upgrade()
			done, fullExact, err := s.addLevelGeneric(l, i)
			if err != nil {
				return ExecutionCalculation{}, err
			}
			if done {
				filled = true
				fullLiquidityExact = i == n-1 && fullExact
				break
			}
			continue
		}

		pCoef, pExp, fastOK, err := parseLevelInt64(l[i].Price, l[i].StrPrice)
		if err != nil {
			return ExecutionCalculation{}, fmt.Errorf("%w: level %d has invalid price %q: %w", ErrOrderbookInvalid, i, levelInput(l[i].Price, l[i].StrPrice), err)
		}
		if fastOK && pCoef <= 0 {
			return ExecutionCalculation{}, fmt.Errorf("%w: level %d has invalid price %q", ErrOrderbookInvalid, i, levelInput(l[i].Price, l[i].StrPrice))
		}
		if !fastOK {
			s.upgrade()
			done, fullExact, err := s.addLevelGeneric(l, i)
			if err != nil {
				return ExecutionCalculation{}, err
			}
			if done {
				filled = true
				fullLiquidityExact = i == n-1 && fullExact
				break
			}
			continue
		}

		// Align level amount to execExp (== orderExp).
		var usedCoef int64
		var ok bool
		switch {
		case aExp == s.execExp:
			usedCoef = aCoef
			ok = true
		case aExp > s.execExp:
			usedCoef, ok = rescaleInt64Up(aCoef, aExp-s.execExp)
		default:
			usedCoef, ok = rescaleInt64Down(aCoef, s.execExp-aExp)
		}
		if !ok {
			s.upgrade()
			done, fullExact, err := s.addLevelGeneric(l, i)
			if err != nil {
				return ExecutionCalculation{}, err
			}
			if done {
				filled = true
				fullLiquidityExact = i == n-1 && fullExact
				break
			}
			continue
		}

		prodExp := s.execExp + pExp
		if usedCoef >= s.remCoef {
			fullLiquidityExact = i == n-1 && usedCoef == s.remCoef
			usedCoef = s.remCoef
			if prodCoef, mulOK := mulInt64Exact(usedCoef, pCoef); !mulOK || !s.addQuoteInt64(prodCoef, prodExp) {
				s.upgrade()
				done, fullExact, err := s.addLevelGeneric(l, i)
				if err != nil {
					return ExecutionCalculation{}, err
				}
				if done {
					filled = true
					fullLiquidityExact = i == n-1 && fullExact
					break
				}
				continue
			}
			s.execCoef = s.orderCoef
			s.remCoef = 0
			s.marginalCoef = pCoef
			s.marginalExp = pExp
			s.levelsUsed++
			filled = true
			break
		}

		if prodCoef, mulOK := mulInt64Exact(usedCoef, pCoef); !mulOK || !s.addQuoteInt64(prodCoef, prodExp) {
			s.upgrade()
			done, fullExact, err := s.addLevelGeneric(l, i)
			if err != nil {
				return ExecutionCalculation{}, err
			}
			if done {
				filled = true
				fullLiquidityExact = i == n-1 && fullExact
				break
			}
			continue
		}

		s.execCoef += usedCoef
		s.remCoef -= usedCoef
		s.marginalCoef = pCoef
		s.marginalExp = pExp
		s.levelsUsed++
	}

	if !s.fast {
		result := ExecutionCalculation{
			RequestedAmount:   s.orderAmount,
			ExecutedAmount:    s.executed,
			RemainingAmount:   s.remaining,
			MarginalPrice:     s.marginal,
			LevelsUsed:        s.levelsUsed,
			FullLiquidityUsed: fullLiquidityExact || !filled,
		}
		result.setTotals(s.quote, s.multiplier)
		if !filled {
			return result, fmt.Errorf("%w: requested amount %s, remaining amount %s, multiplier %s", ErrNotEnoughLiquidity, s.orderAmount, result.RemainingAmount, s.multiplier)
		}
		return result, nil
	}

	result := ExecutionCalculation{
		RequestedAmount:   s.orderAmount,
		MarginalPrice:     newShopspringDecimal(s.marginalCoef, s.marginalExp),
		LevelsUsed:        s.levelsUsed,
		FullLiquidityUsed: fullLiquidityExact || !filled,
	}
	if s.remCoef == 0 {
		result.ExecutedAmount = s.orderAmount
		result.RemainingAmount = decimal.Zero
	} else {
		result.ExecutedAmount = newShopspringDecimal(s.execCoef, s.execExp)
		result.RemainingAmount = newShopspringDecimal(s.remCoef, s.execExp)
	}
	if baseCoef, ok := mulInt64Exact(s.execCoef, s.multCoef); ok {
		result.BaseAmount = newShopspringDecimal(baseCoef, s.execExp+s.multExp)
	} else {
		result.BaseAmount = newShopspringDecimal(s.execCoef, s.execExp).Mul(s.multiplier)
	}
	if quoteBaseCoef, ok := mulInt64Exact(s.quoteCoef, s.multCoef); ok {
		result.QuoteAmount = newShopspringDecimal(quoteBaseCoef, s.quoteExp+s.multExp)
	} else {
		result.QuoteAmount = newShopspringDecimal(s.quoteCoef, s.quoteExp).Mul(s.multiplier)
	}
	if s.levelsUsed == 1 {
		result.AveragePrice = result.MarginalPrice
	} else if avgCoef, avgExp, ok := exactDivInt64(s.quoteCoef, s.quoteExp, s.execCoef, s.execExp); ok {
		result.AveragePrice = newShopspringDecimal(avgCoef, avgExp)
	} else {
		result.AveragePrice = newShopspringDecimal(s.quoteCoef, s.quoteExp).Div(newShopspringDecimal(s.execCoef, s.execExp))
	}
	if !filled {
		return result, fmt.Errorf("%w: requested amount %s, remaining amount %s, multiplier %s", ErrNotEnoughLiquidity, s.orderAmount, result.RemainingAmount, s.multiplier)
	}
	return result, nil
}

func calculateExecutionWithPrecision(l Levels, orderAmount, multiplier decimal.Decimal) (ExecutionCalculation, error) {
	s := newExecutionState(orderAmount, multiplier)
	return s.execute(l)
}

func parseLevelInt64(value float64, exact string) (coef int64, exp int32, ok bool, err error) {
	if exact != "" {
		coef, exp, ok = parsePlainDecimalInt64(exact)
		return coef, exp, ok, nil
	}
	if stdmath.IsNaN(value) || stdmath.IsInf(value, 0) {
		return 0, 0, false, errNonFiniteValue
	}
	if value >= -maxExactFloatInt && value <= maxExactFloatInt {
		if whole := stdmath.Trunc(value); whole == value {
			return int64(whole), 0, true, nil
		}
	}
	d := decimal.MustFromFloat(value)
	if coef, exp, ok = extractDecimalInt64(d); ok {
		return coef, exp, true, nil
	}
	return 0, 0, false, nil
}

// parsePlainDecimalInt64 parses an ASCII decimal string (optional sign, digits,
// optional single decimal point, optional base-10 exponent) into an exact
// int64 coefficient and exponent within [-maxFastDecimalExp, maxFastDecimalExp].
func parsePlainDecimalInt64(s string) (coef int64, exp int32, ok bool) {
	n := len(s)
	if n == 0 || n > 64 {
		return 0, 0, false
	}
	neg := false
	i := 0
	switch s[0] {
	case '-':
		neg = true
		i = 1
	case '+':
		i = 1
	}
	if i == n {
		return 0, 0, false
	}

	var mag uint64
	digits := 0
	fracDigits := int32(0)
	hasDot := false
	hasExp := false
	expVal := int32(0)
	expNeg := false

	for ; i < n; i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			d := uint64(c - '0')
			if mag > (stdmath.MaxInt64-d)/10 {
				return 0, 0, false
			}
			mag = mag*10 + d
			digits++
			if hasDot {
				fracDigits++
			}
			continue
		}
		if c == '.' && !hasDot {
			hasDot = true
			continue
		}
		if c == 'e' || c == 'E' {
			hasExp = true
			i++
			break
		}
		return 0, 0, false
	}
	if digits == 0 {
		return 0, 0, false
	}

	if hasExp {
		if i >= n {
			return 0, 0, false
		}
		switch s[i] {
		case '-':
			expNeg = true
			i++
		case '+':
			i++
		}
		if i >= n {
			return 0, 0, false
		}
		for ; i < n; i++ {
			c := s[i]
			if c < '0' || c > '9' {
				return 0, 0, false
			}
			if expVal > 1000 {
				return 0, 0, false
			}
			expVal = expVal*10 + int32(c-'0')
		}
		if expNeg {
			expVal = -expVal
		}
	}

	if mag == 0 {
		return 0, 0, true
	}
	exp = expVal - fracDigits
	if exp < -maxFastDecimalExp || exp > maxFastDecimalExp {
		return 0, 0, false
	}
	if neg {
		return -int64(mag), exp, true
	}
	return int64(mag), exp, true
}

func mulInt64Exact(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	neg := (a < 0) != (b < 0)
	ua := absUint64(a)
	ub := absUint64(b)
	hi, lo := bits.Mul64(ua, ub)
	if hi != 0 {
		return 0, false
	}
	if neg {
		if lo > 1<<63 {
			return 0, false
		}
		if lo == 1<<63 {
			return stdmath.MinInt64, true
		}
		return -int64(lo), true //nolint:gosec // lo <= 2^63
	}
	if lo > stdmath.MaxInt64 {
		return 0, false
	}
	return int64(lo), true
}

func addInt64Exact(a, b int64) (int64, bool) {
	if b > 0 && a > stdmath.MaxInt64-b {
		return 0, false
	}
	if b < 0 && a < stdmath.MinInt64-b {
		return 0, false
	}
	return a + b, true
}

func rescaleInt64Up(c int64, diff int32) (int64, bool) {
	if diff == 0 {
		return c, true
	}
	if diff < 0 || diff >= int32(len(pow10Int64)) {
		return 0, false
	}
	return mulInt64Exact(c, pow10Int64[diff])
}

func rescaleInt64Down(c int64, diff int32) (int64, bool) {
	if diff == 0 {
		return c, true
	}
	if diff < 0 || diff >= int32(len(pow10Int64)) {
		return 0, false
	}
	p := pow10Int64[diff]
	if c == stdmath.MinInt64 {
		return 0, false
	}
	q := c / p
	if q*p != c {
		return 0, false
	}
	return q, true
}

func exactDivInt64(quoteCoef int64, quoteExp int32, execCoef int64, execExp int32) (coef int64, exp int32, ok bool) {
	if quoteCoef == 0 || execCoef <= 0 || quoteCoef <= 0 {
		return 0, 0, false
	}
	q := quoteCoef / execCoef
	if q*execCoef == quoteCoef {
		return q, quoteExp - execExp, true
	}
	diffExp := quoteExp - execExp
	if diffExp > 0 && diffExp < int32(len(pow10Int64)) {
		scaledQuote, scaledOK := mulInt64Exact(quoteCoef, pow10Int64[diffExp])
		if !scaledOK {
			return 0, 0, false
		}
		q = scaledQuote / execCoef
		if q*execCoef == scaledQuote {
			return q, 0, true
		}
	}
	return 0, 0, false
}

func absUint64(v int64) uint64 {
	if v >= 0 {
		return uint64(v)
	}
	return uint64(-v)
}
