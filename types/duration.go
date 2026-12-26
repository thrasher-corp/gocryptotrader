package types

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

var errInvalidDurationValue = errors.New("invalid value for duration type")

// DurationSeconds is a time.Duration that JSON carries as a number of seconds, quoted or bare, such as 30 or "1.5".
// It marshals as a bare number of seconds
type DurationSeconds time.Duration

// UnmarshalJSON implements json.Unmarshaler
func (d *DurationSeconds) UnmarshalJSON(data []byte) error {
	v, err := unmarshalDuration(data, time.Second)
	if err != nil {
		return err
	}
	*d = DurationSeconds(v)
	return nil
}

// MarshalJSON implements json.Marshaler
func (d DurationSeconds) MarshalJSON() ([]byte, error) {
	return formatDuration(time.Duration(d), time.Second), nil
}

// Duration returns the underlying time.Duration
func (d DurationSeconds) Duration() time.Duration {
	return time.Duration(d)
}

// String returns the duration in time.Duration's format, such as 1m30s
func (d DurationSeconds) String() string {
	return time.Duration(d).String()
}

// DurationMilliseconds is a time.Duration that JSON carries as a number of milliseconds, quoted or bare, such as
// 500 or "1500". It marshals as a bare number of milliseconds
type DurationMilliseconds time.Duration

// UnmarshalJSON implements json.Unmarshaler
func (d *DurationMilliseconds) UnmarshalJSON(data []byte) error {
	v, err := unmarshalDuration(data, time.Millisecond)
	if err != nil {
		return err
	}
	*d = DurationMilliseconds(v)
	return nil
}

// MarshalJSON implements json.Marshaler
func (d DurationMilliseconds) MarshalJSON() ([]byte, error) {
	return formatDuration(time.Duration(d), time.Millisecond), nil
}

// Duration returns the underlying time.Duration
func (d DurationMilliseconds) Duration() time.Duration {
	return time.Duration(d)
}

// String returns the duration in time.Duration's format, such as 1.5s
func (d DurationMilliseconds) String() string {
	return time.Duration(d).String()
}

// DurationMinutes is a time.Duration that JSON carries as a number of minutes, quoted or bare, such as 5 or "1.5".
// It marshals as a bare number of minutes
type DurationMinutes time.Duration

// UnmarshalJSON implements json.Unmarshaler
func (d *DurationMinutes) UnmarshalJSON(data []byte) error {
	v, err := unmarshalDuration(data, time.Minute)
	if err != nil {
		return err
	}
	*d = DurationMinutes(v)
	return nil
}

// MarshalJSON implements json.Marshaler
func (d DurationMinutes) MarshalJSON() ([]byte, error) {
	return formatDuration(time.Duration(d), time.Minute), nil
}

// Duration returns the underlying time.Duration
func (d DurationMinutes) Duration() time.Duration {
	return time.Duration(d)
}

// String returns the duration in time.Duration's format, such as 5m0s
func (d DurationMinutes) String() string {
	return time.Duration(d).String()
}

// unmarshalDuration reads a JSON number of units, quoted or bare, as a time.Duration, exactly and dropping any fraction
// of a nanosecond as time.ParseDuration does. null and an empty string read as zero, as they do for Number
func unmarshalDuration(data []byte, unit time.Duration) (time.Duration, error) {
	if len(data) == 0 {
		return 0, fmt.Errorf("%w: empty input", errInvalidDurationValue)
	}
	var s string
	switch data[0] {
	case 'n':
		if string(data) != "null" {
			return 0, fmt.Errorf("%w: %s", errInvalidDurationValue, data)
		}
		return 0, nil
	case '"':
		if err := json.Unmarshal(data, &s); err != nil {
			return 0, fmt.Errorf("%w: %s", errInvalidDurationValue, data)
		}
	default:
		s = string(data)
	}
	if s == "" {
		return 0, nil
	}
	return parseDuration(s, unit)
}

// parseDuration reads s, a decimal number with an optional sign, decimal point and exponent, as a number of units.
// It shifts the digits rather than computing a power of ten, so the result is exact and an exponent of any size is
// cheap. The unit must be a power of ten nanoseconds, or one times a small multiplier, as a minute is six times ten to
// the tenth
func parseDuration(s string, unit time.Duration) (time.Duration, error) {
	rest := s
	negative := rest[0] == '-'
	if negative || rest[0] == '+' {
		rest = rest[1:]
	}
	var digits []byte // Significant digits, without leading zeros
	multiplier, places := splitUnit(unit)
	exponent := int64(places)
	seenDigit, seenPoint := false, false
	i := 0
	for ; i < len(rest); i++ {
		switch c := rest[i]; {
		case c >= '0' && c <= '9':
			seenDigit = true
			if seenPoint {
				exponent--
			}
			if c != '0' || len(digits) != 0 {
				digits = append(digits, c)
			}
			continue
		case c == '.' && !seenPoint:
			seenPoint = true
			continue
		}
		break
	}
	if !seenDigit {
		return 0, fmt.Errorf("%w: %q", errInvalidDurationValue, s)
	}
	if i < len(rest) {
		if rest[i] != 'e' && rest[i] != 'E' {
			return 0, fmt.Errorf("%w: %q", errInvalidDurationValue, s)
		}
		i++
		negativeExponent := i < len(rest) && rest[i] == '-'
		if i < len(rest) && (rest[i] == '-' || rest[i] == '+') {
			i++
		}
		start := i
		var e int64
		for ; i < len(rest) && rest[i] >= '0' && rest[i] <= '9'; i++ {
			// Past this size the number is zero or out of range whatever its digits, so the exponent stops growing
			if e < 1<<32 {
				e = e*10 + int64(rest[i]-'0')
			}
		}
		if i == start || i != len(rest) {
			return 0, fmt.Errorf("%w: %q", errInvalidDurationValue, s)
		}
		if negativeExponent {
			e = -e
		}
		exponent += e
	}
	if multiplier != 1 {
		digits = multiplyDigits(digits, multiplier)
	}
	// The digits that end up before the decimal point once in nanoseconds; the rest are the fraction dropped
	whole := int64(len(digits)) + exponent
	if len(digits) == 0 || whole <= 0 {
		return 0, nil
	}
	if whole > 19 {
		return 0, fmt.Errorf("%w: %q out of range", errInvalidDurationValue, s)
	}
	b := make([]byte, 0, 20)
	if negative {
		b = append(b, '-')
	}
	b = append(b, digits[:min(whole, int64(len(digits)))]...)
	for range whole - int64(len(digits)) {
		b = append(b, '0')
	}
	ns, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %q out of range", errInvalidDurationValue, s)
	}
	return time.Duration(ns), nil
}

// formatDuration writes d as a bare JSON number of units in decimal notation, with the fewest decimal places that read
// back as d. That is exact for a unit that is a power of ten nanoseconds; a fraction of another unit can need more
// digits than any decimal has, as a third of a minute does, so it is rounded away from zero by less than the
// nanosecond that reading it back drops
func formatDuration(d, unit time.Duration) []byte {
	whole, fraction := d/unit, d%unit
	if fraction == 0 {
		return strconv.AppendInt(nil, int64(whole), 10)
	}
	var b []byte
	if d < 0 {
		// Both parts fit once negated, as neither can be math.MinInt64 when unit exceeds one nanosecond
		b = append(b, '-')
		whole, fraction = -whole, -fraction
	}
	b = append(strconv.AppendInt(b, int64(whole), 10), '.')
	multiplier, places := splitUnit(unit)
	exact, remainder := int64(fraction)/multiplier, int64(fraction)%multiplier
	padded := strconv.FormatInt(exact, 10)
	padded = strings.Repeat("0", places-len(padded)) + padded
	if remainder == 0 {
		return append(b, strings.TrimRight(padded, "0")...)
	}
	b = append(b, padded...)
	// The remainder, in units of the multiplier, takes the fewest further digits that round it up by less than a
	// nanosecond
	for extra, scale := 1, int64(10); ; extra, scale = extra+1, scale*10 {
		if n := (remainder*scale + multiplier - 1) / multiplier; n*multiplier < (remainder+1)*scale {
			rounded := strconv.FormatInt(n, 10)
			return append(append(b, strings.Repeat("0", extra-len(rounded))...), rounded...)
		}
	}
}

// splitUnit returns a unit as a multiplier of a power of ten nanoseconds, and that power: a second is 1 and 9, a minute
// 6 and 10
func splitUnit(unit time.Duration) (multiplier int64, places int) {
	multiplier = int64(unit)
	for multiplier%10 == 0 {
		multiplier /= 10
		places++
	}
	return multiplier, places
}

// multiplyDigits returns the decimal digits of a number, given as digits without leading zeros, times multiplier
func multiplyDigits(digits []byte, multiplier int64) []byte {
	product := make([]byte, len(digits))
	var carry int64
	for i := len(digits) - 1; i >= 0; i-- {
		v := int64(digits[i]-'0')*multiplier + carry
		product[i] = byte('0' + v%10)
		carry = v / 10
	}
	if carry == 0 {
		return product
	}
	return append(strconv.AppendInt(nil, carry, 10), product...)
}
