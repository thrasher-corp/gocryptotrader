package types

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

var errInvalidNumberValue = errors.New("invalid value for Number type")

// ErrNonFiniteNumber is returned when a Number would decode as NaN or an infinity, which no decimal holds
var ErrNonFiniteNumber = errors.New("non-finite value for Number type")

// Number represents a floating point number, and implements json.Unmarshaller and json.Marshaller
type Number float64

// UnmarshalJSON implements json.Unmarshaler, refusing a value that parses as NaN or an infinity
func (f *Number) UnmarshalJSON(data []byte) error {
	// Errors format string(data), as formatting data itself would move a caller's bytes to the heap on every call
	switch c := data[0]; c { // From json.decode literalInterface
	case 'n': // null
		*f = Number(0)
		return nil
	case 't', 'f': // true, false
		return fmt.Errorf("%w: %s", errInvalidNumberValue, string(data))
	case '"': // string
		if len(data) < 2 || data[len(data)-1] != '"' {
			return fmt.Errorf("%w: %s", errInvalidNumberValue, string(data))
		}
		data = data[1 : len(data)-1] // Naive Unquote
	default: // Should be a number
		if c != '-' && (c < '0' || c > '9') { // Invalid json syntax
			return fmt.Errorf("%w: %s", errInvalidNumberValue, string(data))
		}
	}

	if len(data) == 0 {
		*f = Number(0)
		return nil
	}

	if val, ok := parseDecimal(data); ok {
		*f = Number(val)
		return nil
	}

	val, err := strconv.ParseFloat(string(data), 64)
	if err != nil {
		return fmt.Errorf("%w: %s", errInvalidNumberValue, string(data)) // We don't use err; We know it's not valid and errInvalidNumberValue is clearer
	}
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return fmt.Errorf("%w: %s", ErrNonFiniteNumber, string(data))
	}

	*f = Number(val)
	return nil
}

// parseDecimal parses a plain decimal such as -123.45, as most values are, faster than strconv.ParseFloat. It divides whole
// numbers that a float64 holds exactly, which rounds as ParseFloat does, and reports false for anything it can't parse that way
func parseDecimal(data []byte) (val float64, ok bool) {
	digits, negative := bytes.CutPrefix(data, []byte("-"))
	if len(digits) == 0 || len(digits) > 19 { // Twenty digits can overflow the whole numbers
		return 0, false
	}
	var whole, divisor uint64 // The divisor is zero until the decimal point
	for _, c := range digits {
		switch {
		case c >= '0' && c <= '9':
			whole = whole*10 + uint64(c-'0')
			divisor *= 10
		case c == '.' && divisor == 0:
			divisor = 1
		default:
			return 0, false
		}
	}
	if whole > 1<<53 || divisor == 1 {
		return 0, false
	}
	val = float64(whole) / float64(max(divisor, 1))
	if negative {
		val = -val
	}
	return val, true
}

// MarshalJSON implements json.Marshaler by formatting to a json string
// 1337.37 will marshal to "1337.37"
// 0 will marshal to an empty string: ""
func (f Number) MarshalJSON() ([]byte, error) {
	if f == 0 {
		return []byte(`""`), nil
	}
	val := strconv.FormatFloat(float64(f), 'f', -1, 64)
	return []byte(`"` + val + `"`), nil
}

// Float64 returns the underlying float64
func (f Number) Float64() float64 {
	return float64(f)
}

// Int64 returns the truncated integer component of the number
func (f Number) Int64() int64 {
	// It's likely this is sufficient, since Numbers probably have not had floating point math performed on them
	// However if issues arise then we can switch to math.Round
	return int64(f)
}

// Decimal returns a decimal.Decimal
func (f Number) Decimal() decimal.Decimal {
	return decimal.MustFromFloat(float64(f))
}

// String returns a string representation of the number
func (f Number) String() string {
	return strconv.FormatFloat(float64(f), 'f', -1, 64)
}
