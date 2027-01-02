package types

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

var pow10Int64 = [...]int64{1, 10, 100}

// Time represents a time.Time object that can be unmarshalled from a float64 or string.
// MarshalJSON serialises the time to JSON using RFC 3339 format.
// Note: Not all exchanges may support RFC 3339 for outbound requests, so ensure compatibility with each exchange's time
// format requirements.
type Time time.Time

// ErrInvalidTimestampFormat indicates that a timestamp cannot be parsed into a supported format.
var ErrInvalidTimestampFormat = errors.New("invalid timestamp format")

// UnmarshalJSON deserialises json and timestamp information.
func (t *Time) UnmarshalJSON(data []byte) error {
	timestamp := data

	if len(timestamp) == 0 {
		return nil
	}
	if timestamp[0] == '"' {
		timestamp = timestamp[1 : len(timestamp)-1]
	}

	if len(timestamp) == 0 || timestamp[0] == 'n' || (len(timestamp) == 1 && timestamp[0] == '0') {
		return nil
	}
	if timestamp[0] == '-' {
		return t.unmarshalNegative(data, timestamp)
	}

	var digits uint64
	digitCount := 0
	hasDot := false
	allZero := true
	for _, c := range timestamp {
		if c >= '0' && c <= '9' {
			digits = digits*10 + uint64(c-'0')
			digitCount++
			if c != '0' {
				allZero = false
			}
			continue
		}
		if c == '.' && !hasDot {
			hasDot = true
			continue
		}
		return t.unmarshalTimestampFallback(data, timestamp)
	}

	if hasDot && allZero {
		return nil
	}

	if !hasDot && digitCount == 8 {
		if parsed, ok := parseYYYYMMDDUTC(timestamp); ok {
			*t = Time(parsed)
			return nil
		}
		value := string(timestamp)
		parsed, err := time.Parse("20060102", value)
		if err != nil {
			return fmt.Errorf("%w error parsing %q into date: %w", ErrInvalidTimestampFormat, value, err)
		}
		*t = Time(parsed)
		return nil
	}

	padding := 0
	switch digitCount {
	case 10, 13, 16, 19:
	case 11, 14, 17:
		padding = 2
	case 12, 15, 18:
		padding = 1
	default:
		if digitCount > 19 {
			return fmt.Errorf("error parsing unix timestamp: %w", strconv.ErrRange)
		}
		if hasDot {
			return t.unmarshalTimestampFallback(data, timestamp)
		}
		return fmt.Errorf("%w: %q", ErrInvalidTimestampFormat, data)
	}

	if digitCount == 19 && digits > math.MaxInt64 {
		return fmt.Errorf("error parsing unix timestamp: %w", strconv.ErrRange)
	}

	v := int64(digits) * pow10Int64[padding]
	switch digitCount + padding {
	case 10:
		*t = Time(time.Unix(v, 0))
	case 13:
		*t = Time(time.UnixMilli(v))
	case 16:
		*t = Time(time.UnixMicro(v))
	case 19:
		*t = Time(time.Unix(0, v))
	default:
		return fmt.Errorf("%w: %q", ErrInvalidTimestampFormat, data)
	}
	return nil
}

func (t *Time) unmarshalTimestampFallback(data, timestamp []byte) error {
	target := bytes.IndexByte(timestamp, '.')
	length := len(timestamp)
	if target != -1 {
		length--
	}
	padding := 0
	switch length {
	case 12, 15, 18: // Expects a string of length 10 (seconds), 13 (milliseconds), 16 (microseconds), or 19 (nanoseconds) representing a Unix timestamp
		padding = 1
	case 11, 14, 17:
		padding = 2
	}
	if target != -1 || padding != 0 {
		var normalised [19]byte // A nanosecond Unix timestamp is the largest supported representation.
		length += padding
		var destination []byte
		if length <= len(normalised) {
			destination = normalised[:length]
		} else {
			destination = make([]byte, length)
		}
		if target == -1 {
			copy(destination, timestamp)
		} else {
			copy(destination, timestamp[:target])
			copy(destination[target:], timestamp[target+1:])
		}
		for x := length - padding; x < length; x++ {
			destination[x] = '0'
		}
		timestamp = destination
		if target != -1 && len(bytes.Trim(timestamp, "0")) == 0 {
			return nil
		}
	}

	if len(timestamp) == 8 {
		value := string(timestamp)
		parsed, err := time.Parse("20060102", value)
		if err != nil {
			return fmt.Errorf("%w error parsing %q into date: %w", ErrInvalidTimestampFormat, value, err)
		}
		*t = Time(parsed)
		return nil
	}

	unixTS, err := strconv.ParseInt(string(timestamp), 10, 64)
	if err != nil {
		return fmt.Errorf("error parsing unix timestamp: %w", err)
	}

	switch len(timestamp) {
	case 10:
		*t = Time(time.Unix(unixTS, 0))
	case 13:
		*t = Time(time.UnixMilli(unixTS))
	case 16:
		*t = Time(time.UnixMicro(unixTS))
	case 19:
		*t = Time(time.Unix(0, unixTS))
	default:
		return fmt.Errorf("%w: %q", ErrInvalidTimestampFormat, data)
	}
	return nil
}

// unmarshalNegative decodes a timestamp before the Unix epoch. The digits before any point pick the unit,
// three widths a unit: 8-10 seconds, 11-13 milliseconds, 14-16 microseconds and 17-19 nanoseconds. For a whole
// part without leading zeros, at least 10,000,000 and under 10,000,000,000 seconds before the epoch, these widths
// name the unit, and a fraction carries up to 9, 6 or 3 digits of a second, millisecond or microsecond;
// nanoseconds fit int64 only back to 1677-09-21. Outside that window another unit can have the same width, as it
// can for positive timestamps.
func (t *Time) unmarshalNegative(data, timestamp []byte) error {
	signedWhole, fraction, point := bytes.Cut(timestamp, []byte{'.'})
	// Keep the receiver for -0 and all-zero values with a point, as the positive zero forms do.
	if (point || len(signedWhole) == 2) && len(bytes.TrimLeft(signedWhole[1:], "0")) == 0 && len(bytes.TrimLeft(fraction, "0")) == 0 {
		return nil
	}
	var unitsPerSecond int64
	var fractionDigits int
	switch len(signedWhole) - 1 {
	case 8, 9, 10:
		unitsPerSecond, fractionDigits = 1, 9
	case 11, 12, 13:
		unitsPerSecond, fractionDigits = 1e3, 6
	case 14, 15, 16:
		unitsPerSecond, fractionDigits = 1e6, 3
	case 17, 18, 19:
		unitsPerSecond, fractionDigits = 1e9, 0
	default:
		return fmt.Errorf("%w: %q", ErrInvalidTimestampFormat, data)
	}
	if len(fraction) > fractionDigits || len(fraction) != 0 && (fraction[0] < '0' || fraction[0] > '9') {
		return fmt.Errorf("%w: %q", ErrInvalidTimestampFormat, data)
	}
	units, err := strconv.ParseInt(string(signedWhole), 10, 64)
	if err != nil {
		return fmt.Errorf("error parsing unix timestamp: %w", err)
	}
	nanoseconds := units % unitsPerSecond * (int64(time.Second) / unitsPerSecond)
	if len(fraction) != 0 {
		fractionValue, err := strconv.ParseInt(string(fraction), 10, 64)
		if err != nil {
			return fmt.Errorf("error parsing unix timestamp: %w", err)
		}
		for range fractionDigits - len(fraction) {
			fractionValue *= 10
		}
		nanoseconds -= fractionValue
	}
	*t = Time(time.Unix(units/unitsPerSecond, nanoseconds))
	return nil
}

// Time represents a time instance.
func (t Time) Time() time.Time { return time.Time(t) }

// String returns a string representation of the time.
func (t Time) String() string {
	return t.Time().String()
}

// MarshalJSON serialises the time to json using RFC 3339 format.
func (t Time) MarshalJSON() ([]byte, error) {
	return t.Time().MarshalJSON()
}

// DateTime represents a time.Time object that can be unmarshalled from a string in the format "2006-01-02 15:04:05".
type DateTime time.Time

// UnmarshalJSON unmarshals json data into a DateTime type.
func (d *DateTime) UnmarshalJSON(data []byte) error {
	if len(data) == 21 && data[0] == '"' && data[20] == '"' {
		if tm, ok := parseDateTimeUTC(data[1:20]); ok {
			*d = DateTime(tm)
			return nil
		}
	}

	var ts string
	if err := json.Unmarshal(data, &ts); err != nil {
		return fmt.Errorf("error unmarshalling %q into string: %w", data, err)
	}

	tm, err := time.Parse(time.DateTime, ts)
	if err != nil {
		return fmt.Errorf("error parsing %q into DateTime: %w", ts, err)
	}

	*d = DateTime(tm)
	return nil
}

func parseYYYYMMDDUTC(b []byte) (time.Time, bool) {
	if len(b) != 8 {
		return time.Time{}, false
	}
	y0, y1, y2, y3 := b[0]-'0', b[1]-'0', b[2]-'0', b[3]-'0'
	m0, m1 := b[4]-'0', b[5]-'0'
	d0, d1 := b[6]-'0', b[7]-'0'
	if y0 > 9 || y1 > 9 || y2 > 9 || y3 > 9 || m0 > 9 || m1 > 9 || d0 > 9 || d1 > 9 {
		return time.Time{}, false
	}
	year := int(y0)*1000 + int(y1)*100 + int(y2)*10 + int(y3)
	month := int(m0)*10 + int(m1)
	day := int(d0)*10 + int(d1)
	if month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) {
		return time.Time{}, false
	}
	return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC), true
}

func parseDateTimeUTC(b []byte) (time.Time, bool) {
	if len(b) != 19 || b[4] != '-' || b[7] != '-' || b[10] != ' ' || b[13] != ':' || b[16] != ':' {
		return time.Time{}, false
	}
	y0, y1, y2, y3 := b[0]-'0', b[1]-'0', b[2]-'0', b[3]-'0'
	m0, m1 := b[5]-'0', b[6]-'0'
	d0, d1 := b[8]-'0', b[9]-'0'
	h0, h1 := b[11]-'0', b[12]-'0'
	mi0, mi1 := b[14]-'0', b[15]-'0'
	s0, s1 := b[17]-'0', b[18]-'0'
	if y0 > 9 || y1 > 9 || y2 > 9 || y3 > 9 ||
		m0 > 9 || m1 > 9 || d0 > 9 || d1 > 9 ||
		h0 > 9 || h1 > 9 || mi0 > 9 || mi1 > 9 || s0 > 9 || s1 > 9 {
		return time.Time{}, false
	}
	year := int(y0)*1000 + int(y1)*100 + int(y2)*10 + int(y3)
	month := int(m0)*10 + int(m1)
	day := int(d0)*10 + int(d1)
	hour := int(h0)*10 + int(h1)
	minute := int(mi0)*10 + int(mi1)
	second := int(s0)*10 + int(s1)
	if month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) || hour > 23 || minute > 59 || second > 59 {
		return time.Time{}, false
	}
	return time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC), true
}

func daysInMonth(year, month int) int {
	switch month {
	case 4, 6, 9, 11:
		return 30
	case 2:
		if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
			return 29
		}
		return 28
	default:
		return 31
	}
}

// Time converts DateTime to time.Time
func (d DateTime) Time() time.Time {
	return time.Time(d)
}
