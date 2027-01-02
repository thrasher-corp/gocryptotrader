//go:build udecimal_on

package orderbook

import (
	"fmt"
	stdmath "math"
	"strconv"

	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

// udecimal truncates each product to 19 fractional digits. Scaling an amount
// by 10^19 before multiplying it by a price keeps each level's product exact,
// so later truncation only drops digits the unscaled totals would drop anyway.
var (
	executionScale   = decimal.MustFromString("10000000000000000000")
	executionUnscale = decimal.MustFromString("0.0000000000000000001")
)

func scaleExecutionAmount(amount decimal.Decimal) decimal.Decimal {
	return amount.Mul(executionScale)
}

func unscaleExecutionAmount(amount decimal.Decimal) decimal.Decimal {
	return amount.Mul(executionUnscale)
}

const udecimalExactInputPlaces = 9

// calculateExecutionUnscaled avoids scaling by 10^19 when every consumed level
// has a positive exact integer amount and price (0 fractional digits) and
// orderAmount and multiplier are exact within 9 fractional digits: every level
// product and running quote total then has at most 9 fractional digits, and
// BaseAmount and QuoteAmount have at most 18 <= 19 fractional digits, so no
// multiplication truncates. Any fractional, non-positive, invalid, or
// sub-precision level falls back to calculateExecutionGeneric.
func calculateExecutionUnscaled(l Levels, orderAmount, orderExact, multExact decimal.Decimal) (ExecutionCalculation, bool, error) {
	result := ExecutionCalculation{
		RequestedAmount: orderAmount,
		RemainingAmount: orderExact,
	}
	var executed, quote decimal.Decimal
	hasQuote := false
	for i := range l {
		levelAmount, ok := exactPositiveIntegerLevelDecimal(l[i].Amount, l[i].StrAmount)
		if !ok {
			return ExecutionCalculation{}, false, nil
		}
		levelPrice, ok := exactPositiveIntegerLevelDecimal(l[i].Price, l[i].StrPrice)
		if !ok {
			return ExecutionCalculation{}, false, nil
		}

		rem := result.RemainingAmount
		if levelAmount.GreaterThanOrEqual(rem) {
			levelQuote := rem.Mul(levelPrice)
			if hasQuote {
				quote = quote.Add(levelQuote)
			} else {
				quote = levelQuote
			}
			result.ExecutedAmount = orderExact
			result.RemainingAmount = decimal.Zero
			result.MarginalPrice = levelPrice
			result.LevelsUsed = uint64(i + 1)
			result.FullLiquidityUsed = i == len(l)-1 && levelAmount.Equal(rem)
			result.BaseAmount = result.ExecutedAmount.Mul(multExact)
			result.QuoteAmount = quote.Mul(multExact)
			if result.LevelsUsed == 1 {
				result.AveragePrice = result.MarginalPrice
			} else {
				result.AveragePrice = quote.Div(result.ExecutedAmount)
			}
			return result, true, nil
		}

		if i == 0 {
			executed = levelAmount
		} else {
			executed = executed.Add(levelAmount)
		}
		result.RemainingAmount = rem.Sub(levelAmount)
		levelQuote := levelAmount.Mul(levelPrice)
		if hasQuote {
			quote = quote.Add(levelQuote)
		} else {
			quote = levelQuote
			hasQuote = true
		}
		result.MarginalPrice = levelPrice
		result.LevelsUsed++
	}
	result.ExecutedAmount = executed
	result.FullLiquidityUsed = true
	result.BaseAmount = executed.Mul(multExact)
	result.QuoteAmount = quote.Mul(multExact)
	if result.LevelsUsed == 1 {
		result.AveragePrice = result.MarginalPrice
	} else {
		result.AveragePrice = quote.Div(executed)
	}
	return result, true, fmt.Errorf("%w: requested amount %s, remaining amount %s, multiplier %s", ErrNotEnoughLiquidity, orderAmount, result.RemainingAmount, multExact)
}

func exactPositiveIntegerLevelDecimal(value float64, exact string) (decimal.Decimal, bool) {
	if exact != "" {
		v, ok := parsePlainPositiveIntegerInt64(exact)
		if !ok {
			return decimal.Zero, false
		}
		return decimal.NewFromInt(v), true
	}
	if value > 0 && value <= maxExactFloatInt {
		if whole := stdmath.Trunc(value); whole == value {
			return decimal.NewFromInt(int64(whole)), true
		}
	}
	return decimal.Zero, false
}

func parsePlainPositiveIntegerInt64(s string) (int64, bool) {
	if s == "" || len(s) > 19 || s[0] < '1' || s[0] > '9' {
		return 0, false
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

func calculateExecutionWithPrecision(l Levels, orderAmount, multiplier decimal.Decimal) (ExecutionCalculation, error) {
	var orderExact decimal.Decimal
	if orderAmount.IsInteger() {
		orderExact = orderAmount.Truncate(0)
	} else {
		orderExact = orderAmount.Truncate(udecimalExactInputPlaces)
		if !orderExact.Equal(orderAmount) {
			return calculateExecutionGeneric(l, orderAmount, multiplier)
		}
	}
	multExact := multiplier.Truncate(udecimalExactInputPlaces)
	if !multExact.Equal(multiplier) {
		return calculateExecutionGeneric(l, orderAmount, multiplier)
	}
	if res, handled, err := calculateExecutionUnscaled(l, orderAmount, orderExact, multExact); handled {
		return res, err
	}
	return calculateExecutionGeneric(l, orderAmount, multiplier)
}
