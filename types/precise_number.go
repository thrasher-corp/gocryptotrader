package types

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

const preciseNumberMaxExponent = 9000

var errInvalidPreciseNumberValue = errors.New("invalid value for PreciseNumber type")

// PreciseNumber is a numeric type for JSON values that need lossless decimal
// representation alongside a fast floating-point form.
//
// It stores the original numeric string as received from the wire and parses
// a float64 cache for cheap comparisons and sorting (e.g. order book level
// alignment). Decimal() and Int64() then return the value parsed from the
// preserved string rather than from the float, avoiding the precision loss
// that occurs in the existing [Number] type when [Number.Decimal] converts
// from float64.
//
// PreciseNumber is the right choice for fields that flow into accounting,
// reconciliation, settlement, or anything where the exact decimal value
// from the exchange must be reproduced. For market-data fields where the
// value is only used for sorting and rough computation, [Number] remains
// cheaper.
//
// Zero value behaves as the number 0.
type PreciseNumber struct {
	raw string  // original numeric string from the source; "" means zero
	val float64 // parsed cache for fast Float64()
}

// NewPreciseNumberFromString constructs a PreciseNumber from a numeric string.
// It accepts the same inputs as decimal.NewFromString (so scientific notation
// is allowed, but Go-literal underscores and hexadecimal are not), and
// additionally rejects values too large to be represented by a float64.
func NewPreciseNumberFromString(s string) (PreciseNumber, error) {
	return parsePreciseNumber([]byte(s))
}

// parsePreciseNumber validates data and returns a PreciseNumber holding the
// original string and a derived float64 cache. Plain decimal strings within
// range are validated directly and parsed via strconv.ParseFloat without
// constructing an intermediate decimal.Decimal; overflow, underflow, large
// exponents, Unicode minus signs, and any non-plain syntax fall back to
// decimal.NewFromString for identical contract behaviour.
//
// Values whose magnitude overflows float64 (InexactFloat64 returns Inf) are
// rejected so the cached float is always finite.
func parsePreciseNumber(data []byte) (PreciseNumber, error) {
	if raw, val, ok := parsePreciseNumberFast(data); ok {
		return PreciseNumber{raw: raw, val: val}, nil
	}
	return parsePreciseNumberSlow(data)
}

func parsePreciseNumberFast(data []byte) (raw string, val float64, ok bool) {
	n := len(data)
	if n == 0 {
		return "", 0, false
	}
	i := 0
	if data[0] == '-' || data[0] == '+' {
		i = 1
		if i == n {
			return "", 0, false
		}
	}
	digits := 0
	fracDigits := 0
	hasDot := false
	hasExp := false
	expAbs := 0
	expNeg := false
	for ; i < n; i++ {
		c := data[i]
		if c >= '0' && c <= '9' {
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
		return "", 0, false
	}
	if digits == 0 {
		return "", 0, false
	}
	maxFrac := int(decimal.MaxFractionalDigits)
	if hasExp {
		if i >= n {
			return "", 0, false
		}
		switch data[i] {
		case '-':
			expNeg = true
			fallthrough
		case '+':
			i++
			if i >= n {
				return "", 0, false
			}
		}
		for ; i < n; i++ {
			c := data[i]
			if c < '0' || c > '9' {
				return "", 0, false
			}
			if expAbs <= preciseNumberMaxExponent {
				expAbs = expAbs*10 + int(c-'0')
			}
		}
		if expAbs > preciseNumberMaxExponent {
			return "", 0, false
		}
		if maxFrac > 0 {
			if expNeg {
				if int64(fracDigits)+int64(expAbs) > int64(maxFrac) {
					return "", 0, false
				}
			} else if int64(fracDigits)-int64(expAbs) > int64(maxFrac) {
				return "", 0, false
			}
		}
	} else if maxFrac > 0 && fracDigits > maxFrac {
		return "", 0, false
	}

	raw = string(data)
	var err error
	val, err = strconv.ParseFloat(raw, 64)
	if err != nil {
		return "", 0, false
	}
	if val == 0 {
		// big.Rat.Float64 returns +0.0 for "-0" / "-0.0".
		val = 0
	}
	return raw, val, true
}

func parsePreciseNumberSlow(data []byte) (PreciseNumber, error) {
	s := string(data)
	d, err := decimal.NewFromString(s)
	if err != nil {
		return PreciseNumber{}, fmt.Errorf("%w: %s", errInvalidPreciseNumberValue, data)
	}
	val := d.InexactFloat64()
	if math.IsInf(val, 0) {
		return PreciseNumber{}, fmt.Errorf("%w: magnitude overflows float64: %s", errInvalidPreciseNumberValue, data)
	}
	return PreciseNumber{raw: s, val: val}, nil
}

// UnmarshalJSON implements json.Unmarshaler. It accepts both JSON strings
// ("1337.37") and JSON numbers (1337.37) and preserves the original text
// verbatim for downstream Decimal()/Int64() calls. null, an empty string and
// a missing/zero-length payload all parse to the zero value.
func (p *PreciseNumber) UnmarshalJSON(data []byte) error {
	if len(data) == 0 {
		*p = PreciseNumber{}
		return nil
	}

	switch c := data[0]; c {
	case 'n': // null
		*p = PreciseNumber{}
		return nil
	case '"':
		if len(data) < 2 || data[len(data)-1] != '"' {
			return fmt.Errorf("%w: %s", errInvalidPreciseNumberValue, data)
		}
		data = data[1 : len(data)-1]
	default:
		// Bare tokens (true, false, garbage) fail here: the first byte is
		// neither '-' nor a digit. decimal.NewFromString validates the rest.
		if c != '-' && (c < '0' || c > '9') {
			return fmt.Errorf("%w: %s", errInvalidPreciseNumberValue, data)
		}
	}

	if len(data) == 0 {
		*p = PreciseNumber{}
		return nil
	}

	parsed, err := parsePreciseNumber(data)
	if err != nil {
		return err
	}
	*p = parsed
	return nil
}

// MarshalJSON implements json.Marshaler by emitting the original numeric
// string as a JSON string. The zero value marshals to `""` to match the
// existing [Number.MarshalJSON] behaviour.
func (p PreciseNumber) MarshalJSON() ([]byte, error) {
	buf := make([]byte, len(p.raw)+2)
	buf[0] = '"'
	copy(buf[1:], p.raw)
	buf[len(buf)-1] = '"'
	return buf, nil
}

// Float64 returns the cached float64 form. Suitable for sorting, comparisons
// and approximate computation. For exact arithmetic use Decimal.
func (p PreciseNumber) Float64() float64 {
	return p.val
}

// Int64 returns the integer value parsed from the original string, truncated
// toward zero. For values that originated as integers (trade IDs, integer
// timestamps) this returns the exact value with no float round-trip.
//
// If the underlying value is outside the int64 range, the result is the
// truncated low-order bits and is not meaningful — callers handling
// potentially large values should use Decimal instead.
//
// raw is always a valid base-10 decimal here because every entry path runs
// it through [parsePreciseNumber]; the zero value short-circuits to 0.
func (p PreciseNumber) Int64() int64 {
	if p.raw == "" {
		return 0
	}
	s := p.raw
	neg := false
	i := 0
	switch s[0] {
	case '-':
		neg = true
		i = 1
	case '+':
		i = 1
	default:
		if len(s) >= 3 && s[0] == 0xe2 && s[1] == 0x88 && s[2] == 0x92 {
			neg = true
			i = 3
		}
	}
	var v uint64
	for ; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			v = v*10 + uint64(c-'0')
			continue
		}
		if c == 'e' || c == 'E' || strings.ContainsAny(s[i+1:], "eE") {
			d, _ := decimal.NewFromString(s)
			return d.IntPart()
		}
		break
	}
	if neg {
		return -int64(v)
	}
	return int64(v)
}

// Decimal returns the exact decimal value parsed from the original string,
// avoiding the float64 round-trip that loses precision in [Number.Decimal].
func (p PreciseNumber) Decimal() decimal.Decimal {
	if p.raw == "" {
		return decimal.Zero
	}
	d, _ := decimal.NewFromString(p.raw)
	return d
}

// String returns the original numeric string, or "0" when the value is the
// zero value.
func (p PreciseNumber) String() string {
	if p.raw == "" {
		return "0"
	}
	return p.raw
}

// IsZero reports whether the value is unset. An explicit "0" from the wire is
// not. Consulted by `omitzero`; `omitempty` does not omit structs.
func (p PreciseNumber) IsZero() bool {
	return p.raw == ""
}
