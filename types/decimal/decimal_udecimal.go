//go:build udecimal_on

package decimal

import (
	"database/sql/driver"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"math/big"
	"math/bits"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/quagmt/udecimal"               //nolint:depguard // Selected implementation for the udecimal_on build.
	shopspring "github.com/shopspring/decimal" //nolint:depguard // Scan takes the default build's own type, as the default build does.
	"github.com/thrasher-corp/gocryptotrader/internal/bsonwire"
)

// MaxFractionalDigits is the fractional precision retained by udecimal arithmetic.
const MaxFractionalDigits = maxPrecision

// Zero is the zero-value Decimal.
var Zero Decimal

// Decimal is an immutable fixed-point decimal value.
type Decimal struct {
	value udecimal.Decimal
}

// NewFromInt returns a Decimal equal to value. Udecimal's Must constructor is
// safe here because zero precision is valid for every int64.
func NewFromInt(value int64) Decimal {
	if value == 0 {
		return Decimal{}
	}
	if value < 0 {
		if value == math.MinInt64 {
			return Decimal{value: udecimal.MustFromInt64(value, 0)}
		}
		d, _ := udecimal.NewFromHiLo(true, 0, uint64(-value), 0)
		return Decimal{value: d}
	}
	d, _ := udecimal.NewFromHiLo(false, 0, uint64(value), 0)
	return Decimal{value: d}
}

// NewFromInt32 returns a Decimal equal to value.
func NewFromInt32(value int32) Decimal {
	return NewFromInt(int64(value))
}

// MustFromFloat returns value truncated to udecimal's 19 fractional digits.
// Finite magnitudes below 1e-19 become zero. It panics for non-finite values.
func MustFromFloat(value float64) Decimal {
	result, err := newUdecimalFromFloat(value, 64)
	if err != nil {
		panic(err)
	}
	return Decimal{value: result}
}

// NewFromString parses value. Scientific notation is normalised before using
// udecimal because its native parser does not support exponent notation. As in
// the default build, the Unicode minus sign (U+2212) is accepted for '-'.
func NewFromString(value string) (Decimal, error) {
	if result, ok := parsePlainFast(value, true, true); ok {
		return Decimal{value: result}, nil
	}
	// Matches the default build, where shopspring v1.6.0 reads the Unicode minus sign as '-'.
	if strings.IndexByte(value, "\u2212"[0]) >= 0 {
		value = strings.ReplaceAll(value, "\u2212", "-")
	}
	normalised, err := normalise(value, false)
	if err != nil {
		return Decimal{}, err
	}
	result, err := parseUdecimal(normalised)
	if err != nil {
		return Decimal{}, fmt.Errorf("%w: %w", errInvalidDecimal, err)
	}
	return Decimal{value: result}, nil
}

// MustFromString parses value and panics if it is invalid.
func MustFromString(value string) Decimal {
	result, err := NewFromString(value)
	if err != nil {
		panic(err)
	}
	return result
}

// Add returns d+other.
func (d Decimal) Add(other Decimal) Decimal {
	return Decimal{value: d.value.Add(other.value)}
}

// Sub returns d-other.
func (d Decimal) Sub(other Decimal) Decimal {
	return Decimal{value: d.value.Sub(other.value)}
}

// Mul returns d*other, truncating beyond udecimal's 19-place precision.
func (d Decimal) Mul(other Decimal) Decimal {
	return Decimal{value: d.value.Mul(other.value)}
}

// Div returns d/other, truncating beyond udecimal's 19-place precision. It
// panics for a zero divisor because the Decimal API has no error return.
func (d Decimal) Div(other Decimal) Decimal {
	return Decimal{value: d.value.MustDiv(other.value)}
}

// Mod returns the remainder of d/other. It panics for a zero divisor because
// the Decimal API has no error return.
func (d Decimal) Mod(other Decimal) Decimal {
	return Decimal{value: d.value.MustMod(other.value)}
}

// Pow returns d raised to other. It panics if other has a fractional component
// or, for a non-zero d, a magnitude beyond math.MaxInt32.
func (d Decimal) Pow(other Decimal) Decimal {
	result, err := powUdecimal(d.value, other.value)
	if err != nil {
		panic(err)
	}
	return Decimal{value: result}
}

// Abs returns the absolute value of d.
func (d Decimal) Abs() Decimal {
	return Decimal{value: d.value.Abs()}
}

// Neg returns d with its sign inverted.
func (d Decimal) Neg() Decimal {
	return Decimal{value: d.value.Neg()}
}

// Cmp compares d and other and returns -1, 0 or 1.
func (d Decimal) Cmp(other Decimal) int {
	return d.value.Cmp(other.value)
}

// Compare compares d and other and returns -1, 0 or 1.
func (d Decimal) Compare(other Decimal) int {
	return d.Cmp(other)
}

// Equal reports whether d and other have the same numeric value.
func (d Decimal) Equal(other Decimal) bool {
	return d.value.Equal(other.value)
}

// GreaterThan reports whether d is greater than other.
func (d Decimal) GreaterThan(other Decimal) bool {
	return d.value.GreaterThan(other.value)
}

// GreaterThanOrEqual reports whether d is greater than or equal to other.
func (d Decimal) GreaterThanOrEqual(other Decimal) bool {
	return d.value.GreaterThanOrEqual(other.value)
}

// LessThan reports whether d is less than other.
func (d Decimal) LessThan(other Decimal) bool {
	return d.value.LessThan(other.value)
}

// LessThanOrEqual reports whether d is less than or equal to other.
func (d Decimal) LessThanOrEqual(other Decimal) bool {
	return d.value.LessThanOrEqual(other.value)
}

// IsZero reports whether d is zero.
func (d Decimal) IsZero() bool {
	return d.value.IsZero()
}

// IsPositive reports whether d is greater than zero.
func (d Decimal) IsPositive() bool {
	return d.value.IsPos()
}

// IsNegative reports whether d is less than zero.
func (d Decimal) IsNegative() bool {
	return d.value.IsNeg()
}

// IsInteger reports whether d has no fractional component.
func (d Decimal) IsInteger() bool {
	if _, hi, lo, prec, ok := d.value.ToHiLo(); ok {
		if prec == 0 {
			return true
		}
		_, rem := (u128Pair{hi: hi, lo: lo}).quoRem64(pow10U64[prec])
		return rem == 0
	}
	// Zero precision guarantees an integer and avoids truncation; nonzero
	// precision may still represent one when the fractional digits are zero.
	return d.value.Prec() == 0 || d.Equal(d.Truncate(0))
}

// Round rounds d half away from zero to places fractional digits. Negative
// places round digits in the integer component.
func (d Decimal) Round(places int32) Decimal {
	return Decimal{value: roundUdecimal(d.value, places)}
}

// Truncate removes digits beyond precision without rounding. Negative
// precision truncates integer digits toward zero.
func (d Decimal) Truncate(precision int32) Decimal {
	return Decimal{value: truncateUdecimal(d.value, precision)}
}

// Floor returns the greatest integer less than or equal to d.
func (d Decimal) Floor() Decimal {
	return Decimal{value: d.value.Floor()}
}

// Ceil returns the least integer greater than or equal to d.
func (d Decimal) Ceil() Decimal {
	return Decimal{value: d.value.Ceil()}
}

// String returns the canonical decimal representation of d.
func (d Decimal) String() string {
	if d.value.IsZero() {
		return "0"
	}
	if neg, hi, lo, prec, ok := d.value.ToHiLo(); ok {
		var buf [48]byte
		return string(formatU128Decimal(&buf, neg, hi, lo, prec, true, false))
	}
	return d.value.String()
}

// StringFixed returns d rounded to places and padded with trailing zeroes.
func (d Decimal) StringFixed(places int32) string {
	if d.value.IsZero() {
		if places <= 0 {
			return "0"
		}
		if places <= 64 {
			var buf [68]byte
			buf[0] = '0'
			buf[1] = '.'
			for i := 2; i < int(places)+2; i++ {
				buf[i] = '0'
			}
			return string(buf[:int(places)+2])
		}
		return "0." + strings.Repeat("0", int(places))
	}

	neg, hi, lo, prec, ok := d.value.ToHiLo()
	if !ok || places < 0 {
		rounded := d.Round(places).String()
		if places <= 0 {
			return rounded
		}
		return padFractionalString(rounded, places)
	}

	if places <= 64 {
		var buf [128]byte
		return string(formatU128DecimalFixed(buf[:0], neg, hi, lo, prec, places))
	}

	var raw [48]byte
	formatted := formatU128Decimal(&raw, neg, hi, lo, prec, true, false)
	return padFractionalString(string(formatted), places)
}

func padFractionalString(rounded string, places int32) string {
	decimalPoint := strings.IndexByte(rounded, '.')
	if decimalPoint < 0 {
		return rounded + "." + strings.Repeat("0", int(places))
	}
	fractionalDigits := len(rounded) - decimalPoint - 1
	if fractionalDigits >= int(places) {
		return rounded
	}
	return rounded + strings.Repeat("0", int(places)-fractionalDigits)
}

// Float64 returns the nearest float64 and whether the conversion was exact.
func (d Decimal) Float64() (float64, bool) {
	if d.value.IsZero() {
		return 0, true
	}
	neg, hi, lo, prec, ok := d.value.ToHiLo()
	if !ok {
		// String always returns canonical plain decimal text, so SetString cannot fail.
		rational, _ := new(big.Rat).SetString(d.String())
		return rational.Float64()
	}
	// Both float64(lo) (for lo <= 2^53) and 10^prec (for prec <= 22, since
	// 5^22 < 2^53) are exact in float64, so a single IEEE-754 division produces
	// the exact nearest float64 with no double rounding. In that range,
	// lo / (2^prec * 5^prec) is an exact dyadic float64 iff 5^prec divides lo.
	if hi == 0 && lo <= 1<<53 && prec <= 22 {
		f := float64(lo) / pow10Float64[prec]
		if neg {
			f = -f
		}
		return f, lo%pow5U64[prec] == 0
	}
	var buf [48]byte
	out := formatU128Decimal(&buf, neg, hi, lo, prec, true, false)
	f, _ := strconv.ParseFloat(string(out), 64)
	if math.IsInf(f, 0) || f == 0 {
		return f, false
	}
	// Exactness proof: for finite non-zero f = (-1)^sign * m * 2^e with odd m < 2^53,
	// m * 2^e == coef / (2^prec * 5^prec) iff coef == m * 5^prec * 2^(e + prec).
	// Since m is odd and < 2^53, prec <= 22 and e + prec >= 0 are necessary.
	if prec > 22 {
		return f, false
	}
	fbits := math.Float64bits(f)
	exp := int((fbits >> 52) & 0x7FF)
	m := fbits & ((1 << 52) - 1)
	var e int
	if exp == 0 {
		e = -1074
	} else {
		m |= 1 << 52
		e = exp - 1075
	}
	tz := bits.TrailingZeros64(m)
	m >>= uint(tz)
	e += tz

	k := e + int(prec)
	if k < 0 {
		return f, false
	}
	p5Hi, p5Lo := bits.Mul64(m, pow5U64[prec])
	if k == 0 {
		return f, p5Hi == hi && p5Lo == lo
	}
	if k >= 64 {
		if k >= 128 || lo != 0 || p5Hi != 0 {
			return f, false
		}
		if k == 64 {
			return f, hi == p5Lo
		}
		shift := uint(k) - 64
		return f, hi == (p5Lo<<shift) && (p5Lo>>(64-shift)) == 0
	}
	shift := uint(k)
	if lo&((uint64(1)<<shift)-1) != 0 {
		return f, false
	}
	cHi := (hi >> shift) | (lo << (64 - shift))
	cLo := lo >> shift
	return f, cHi == p5Hi && cLo == p5Lo
}

// InexactFloat64 returns the nearest float64 representation of d.
func (d Decimal) InexactFloat64() float64 {
	if d.value.IsZero() {
		return 0
	}
	neg, hi, lo, prec, ok := d.value.ToHiLo()
	if !ok {
		return d.value.InexactFloat64()
	}
	if hi == 0 && lo <= 1<<53 && prec <= 22 {
		f := float64(lo) / pow10Float64[prec]
		if neg {
			return -f
		}
		return f
	}
	var buf [48]byte
	out := formatU128Decimal(&buf, neg, hi, lo, prec, true, false)
	f, _ := strconv.ParseFloat(string(out), 64)
	return f
}

// IntPart returns the integer component of d, truncated toward zero.
func (d Decimal) IntPart() int64 {
	if neg, hi, lo, prec, ok := d.value.ToHiLo(); ok {
		if prec > 0 {
			q, _ := (u128Pair{hi: hi, lo: lo}).quoRem64(pow10U64[prec])
			lo = q.lo
		}
		// Follow big.Int's wrapping conversion for values outside int64 range.
		intPart := int64(lo) //nolint:gosec // IntPart follows big.Int's wrapping int64 conversion
		if neg {
			return -intPart
		}
		return intPart
	}
	// udecimal.Int64 returns an error for large values, while this established
	// method cannot return one and follows big.Int's wrapping conversion.
	value := d.String()
	if decimalPoint := strings.IndexByte(value, '.'); decimalPoint >= 0 {
		value = value[:decimalPoint]
	}
	// The integer component of canonical decimal text is always valid base 10.
	integer, _ := new(big.Int).SetString(value, 10)
	return integer.Int64()
}

// MarshalJSON implements json.Marshaler using a quoted decimal string.
func (d Decimal) MarshalJSON() ([]byte, error) {
	if d.value.IsZero() {
		return []byte(`"0"`), nil
	}
	if neg, hi, lo, prec, ok := d.value.ToHiLo(); ok {
		var buf [48]byte
		out := formatU128Decimal(&buf, neg, hi, lo, prec, true, true)
		res := make([]byte, len(out))
		copy(res, out)
		return res, nil
	}
	return d.value.MarshalJSON()
}

// UnmarshalJSON implements json.Unmarshaler for quoted or bare decimals. As in
// the default build, a bare null leaves d unchanged, the quoted string "null"
// is invalid, and d is zero after any other decoding failure.
func (d *Decimal) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	text := data
	if len(text) > 1 && text[0] == '"' && text[len(text)-1] == '"' {
		text = text[1 : len(text)-1]
	}
	// udecimal's UnmarshalJSON would read the quoted string "null" as null too,
	// so parse the unquoted text with its text decoder instead. The parser limit
	// counts the JSON as received, quotes included.
	if len(data) <= maxStringDigits {
		if result, ok := parsePlainFast(string(text), false, false); ok {
			d.value = result
			return nil
		}
		if err := d.value.UnmarshalText(text); err == nil {
			return nil
		}
	}
	result, err := NewFromString(string(text))
	*d = result
	if err != nil {
		return fmt.Errorf("error unmarshalling decimal JSON: %w", err)
	}
	return nil
}

// MarshalText implements encoding.TextMarshaler.
func (d Decimal) MarshalText() ([]byte, error) {
	if d.value.IsZero() {
		return []byte{'0'}, nil
	}
	if neg, hi, lo, prec, ok := d.value.ToHiLo(); ok {
		var buf [48]byte
		out := formatU128Decimal(&buf, neg, hi, lo, prec, true, false)
		res := make([]byte, len(out))
		copy(res, out)
		return res, nil
	}
	return d.value.MarshalText()
}

// UnmarshalText implements encoding.TextUnmarshaler. As in the default build, d
// is zero after a decoding failure.
func (d *Decimal) UnmarshalText(data []byte) error {
	if len(data) <= maxStringDigits {
		if result, ok := parsePlainFast(string(data), false, false); ok {
			d.value = result
			return nil
		}
		if err := d.value.UnmarshalText(data); err == nil {
			return nil
		}
	}
	result, err := NewFromString(string(data))
	*d = result
	if err != nil {
		return fmt.Errorf("error unmarshalling decimal text: %w", err)
	}
	return nil
}

// MarshalBinary implements encoding.BinaryMarshaler using udecimal's native format.
func (d Decimal) MarshalBinary() ([]byte, error) {
	// The native decoder refuses more than maxPrecision places and text over its
	// 200-character parser limit, so refuse both here rather than write bytes it
	// cannot read back. A 128-bit coefficient within maxPrecision places has at
	// most 41 characters, so only a larger one needs formatting to measure.
	if precision := d.value.Prec(); precision > maxPrecision {
		return nil, fmt.Errorf("%w: precision %d exceeds %d", udecimal.ErrInvalidBinaryData, precision, maxPrecision)
	}
	_, _, _, _, fitsU128 := d.value.ToHiLo() //nolint:dogsled // Only the 128-bit fit decides whether to measure the text.
	if !fitsU128 && len(d.value.String()) > maxStringDigits {
		return nil, fmt.Errorf("%w: decimal text exceeds %d characters", udecimal.ErrInvalidBinaryData, maxStringDigits)
	}
	return d.value.MarshalBinary()
}

// UnmarshalBinary implements encoding.BinaryUnmarshaler using udecimal's native format.
func (d *Decimal) UnmarshalBinary(data []byte) error {
	// Decoding into a local value leaves d untouched, and a nil d unused, on error.
	var value udecimal.Decimal
	if err := value.UnmarshalBinary(data); err != nil {
		return err
	}
	d.value = value
	return nil
}

// Scan implements sql.Scanner. It accepts the default backend's input types and
// applies the Decimal façade's parsing and float-conversion semantics. As in
// the default build, d is zero after text that fails to decode.
func (d *Decimal) Scan(value any) error {
	var text string
	switch value := value.(type) {
	case string:
		if len(value) <= maxStringDigits {
			if result, ok := parsePlainFast(value, false, false); ok {
				d.value = result
				return nil
			}
		}
		text = value
	case []byte:
		if len(value) <= maxStringDigits {
			if result, ok := parsePlainFast(string(value), false, false); ok {
				d.value = result
				return nil
			}
		}
		text = string(value)
	case float32:
		// The shortest form that round-trips to float32 keeps 54.33 as 54.33
		// rather than its float64 expansion 54.33000183105469.
		return d.scanFloat(float64(value), 32)
	case float64:
		return d.scanFloat(value, 64)
	case int, int8, int16, int32, int64:
		*d = NewFromInt(reflect.ValueOf(value).Int())
		return nil
	case uint, uint8, uint16, uint32, uint64:
		d.value = udecimal.MustFromUint64(reflect.ValueOf(value).Uint(), 0)
		return nil
	case big.Int:
		return d.scanBigInt(&value)
	case *big.Int:
		if value == nil {
			return fmt.Errorf("error scanning decimal: %w: nil *big.Int", errInvalidDecimal)
		}
		return d.scanBigInt(value)
	case Decimal:
		*d = value
		return nil
	case shopspring.Decimal:
		// String would expand the exponent before NewFromString bounds it, and
		// its form follows shopspring's display settings.
		result, err := NewFromString(value.Coefficient().String() + "e" + strconv.FormatInt(int64(value.Exponent()), 10))
		if err != nil {
			return fmt.Errorf("error scanning decimal: %w", err)
		}
		*d = result
		return nil
	default:
		return fmt.Errorf("error scanning decimal: %w: %T", errUnsupportedScanType, value)
	}
	// shopspring accepts SQL drivers which return quoted numeric text. Preserve
	// that established behaviour before trying either udecimal parser.
	if len(text) > 2 && text[0] == '"' && text[len(text)-1] == '"' {
		text = text[1 : len(text)-1]
	}
	if len(text) <= maxStringDigits {
		if err := d.value.Scan(text); err == nil {
			return nil
		}
	}
	result, err := NewFromString(text)
	*d = result
	if err != nil {
		return fmt.Errorf("error scanning decimal: %w", err)
	}
	return nil
}

// scanFloat stores value converted through the shortest decimal form that
// round-trips to a float of bitSize bits.
func (d *Decimal) scanFloat(value float64, bitSize int) error {
	result, err := newUdecimalFromFloat(value, bitSize)
	if err != nil {
		return fmt.Errorf("error scanning decimal: %w", err)
	}
	d.value = result
	return nil
}

// scanBigInt stores value through NewFromString, whose extended parser accepts
// integers beyond udecimal's native 200-character limit.
func (d *Decimal) scanBigInt(value *big.Int) error {
	result, err := NewFromString(value.String())
	if err != nil {
		return fmt.Errorf("error scanning decimal: %w", err)
	}
	*d = result
	return nil
}

// Value implements driver.Valuer using the canonical decimal string.
func (d Decimal) Value() (driver.Value, error) {
	return d.String(), nil
}

// MarshalBSONValue implements the MongoDB Go driver v2's bson.ValueMarshaler
// interface as the default build does, storing d as a BSON Decimal128. A value
// needing more than 34 significant digits is an error rather than being
// rounded.
func (d Decimal) MarshalBSONValue() (typ byte, data []byte, err error) {
	data, err = encodeDecimal128(d.value)
	if err != nil {
		return 0, nil, fmt.Errorf("error marshalling decimal BSON value: %w", err)
	}
	return bsonwire.TypeDecimal128, data, nil
}

// UnmarshalBSONValue implements the MongoDB Go driver v2's bson.ValueUnmarshaler
// interface. As in the default build, it reads BSON Decimal128, string, double,
// int32 and int64 values and reads null and undefined as zero. d is zero after
// a 16-byte Decimal128 or a string's text fails to decode, and unchanged after
// any other failure, such as a value of the wrong length.
func (d *Decimal) UnmarshalBSONValue(typ byte, data []byte) error {
	var err error
	switch {
	case typ == bsonwire.TypeNull || typ == bsonwire.TypeUndefined:
		*d = Decimal{}
	case typ == bsonwire.TypeDecimal128 && len(data) == decimal128Bytes:
		*d, err = decodeDecimal128(data)
	case typ == bsonwire.TypeString && len(data) >= 5:
		// As in the default build, the text runs from after the int32 length to
		// before the final byte, and neither is checked.
		*d, err = NewFromString(string(data[4 : len(data)-1]))
	case typ == bsonwire.TypeDouble && len(data) == 8:
		var value udecimal.Decimal
		if value, err = newUdecimalFromFloat(math.Float64frombits(binary.LittleEndian.Uint64(data)), 64); err == nil {
			d.value = value
		}
	case typ == bsonwire.TypeInt32 && len(data) == 4:
		*d = NewFromInt32(int32(binary.LittleEndian.Uint32(data))) //nolint:gosec // BSON stores a signed int32 in these bits
	case typ == bsonwire.TypeInt64 && len(data) == 8:
		*d = NewFromInt(int64(binary.LittleEndian.Uint64(data))) //nolint:gosec // BSON stores a signed int64 in these bits
	default:
		err = fmt.Errorf("%w: type %#02x with %d bytes", errUnsupportedBSONValue, typ, len(data))
	}
	if err != nil {
		return fmt.Errorf("error unmarshalling decimal BSON value: %w", err)
	}
	return nil
}

// Format implements fmt.Formatter for the verbs the default backend supports.
// %v, %s, %q, %x and %X format String(). %f and %F print fixed-point notation,
// rounded like StringFixed when a precision is given, with fmt's width and sign
// flags. %#v prints the MustFromString call that recreates d's value, without
// any trailing fractional zeros d holds. Other verbs print fmt's usual error,
// such as %!d(decimal.Decimal=3.14).
func (d Decimal) Format(state fmt.State, verb rune) {
	switch verb {
	case 'v', 's', 'q', 'x', 'X':
		_, hasWidth := state.Width()
		_, hasPrecision := state.Precision()
		var text string
		if !d.value.IsZero() {
			if neg, hi, lo, prec, ok := d.value.ToHiLo(); ok {
				var buf [48]byte
				formatted := formatU128Decimal(&buf, neg, hi, lo, prec, true, false)
				if (verb == 'v' || verb == 's') && !hasWidth && !hasPrecision && (verb != 'v' || !state.Flag('#')) {
					// Println and plain %v/%s are the common case; allocate only the exact output string.
					text = string(formatted)
					_, _ = io.WriteString(state, text)
					return
				}
				if verb == 'v' && state.Flag('#') {
					var goBuf [128]byte
					out := append(goBuf[:0], "decimal.MustFromString("...)
					out = strconv.AppendQuote(out, string(formatted))
					out = append(out, ')')
					if !hasWidth && !hasPrecision {
						goText := string(out)
						_, _ = io.WriteString(state, goText)
						return
					}
					_, _ = fmt.Fprintf(state, fmt.FormatString(state, 's'), string(out))
					return
				}
				if !hasWidth && !hasPrecision && !state.Flag('#') && (verb == 'q' || !state.Flag(' ')) {
					switch verb {
					case 'q':
						var qBuf [52]byte
						qBuf[0] = '"'
						copy(qBuf[1:], formatted)
						qBuf[len(formatted)+1] = '"'
						qText := string(qBuf[:len(formatted)+2])
						_, _ = io.WriteString(state, qText)
						return
					case 'x':
						var hBuf [96]byte
						for i, c := range formatted {
							hBuf[i*2] = hexDigitsLower[c>>4]
							hBuf[i*2+1] = hexDigitsLower[c&0xF]
						}
						hText := string(hBuf[:len(formatted)*2])
						_, _ = io.WriteString(state, hText)
						return
					case 'X':
						var hBuf [96]byte
						for i, c := range formatted {
							hBuf[i*2] = hexDigitsUpper[c>>4]
							hBuf[i*2+1] = hexDigitsUpper[c&0xF]
						}
						hText := string(hBuf[:len(formatted)*2])
						_, _ = io.WriteString(state, hText)
						return
					}
				}
				text = string(formatted)
			} else {
				text = d.value.String()
			}
		} else {
			text = "0"
		}
		if verb == 'v' && state.Flag('#') {
			verb, text = 's', "decimal.MustFromString("+strconv.Quote(text)+")"
		}
		if (verb == 'v' || verb == 's') && !hasWidth && !hasPrecision {
			_, _ = io.WriteString(state, text)
			return
		}
		_, _ = fmt.Fprintf(state, fmt.FormatString(state, verb), text)
	case 'f', 'F':
		d.writeFixed(state)
	default:
		var buf [96]byte
		out := append(buf[:0], "%!"...)
		out = utf8.AppendRune(out, verb)
		out = append(out, "(decimal.Decimal="...)
		out = append(out, d.formatPlain()...)
		out = append(out, ')')
		errText := string(out)
		_, _ = io.WriteString(state, errText)
	}
}

func (d Decimal) formatPlain() string {
	if d.value.IsZero() {
		return "0"
	}
	if neg, hi, lo, prec, ok := d.value.ToHiLo(); ok {
		var buf [48]byte
		return string(formatU128Decimal(&buf, neg, hi, lo, prec, true, false))
	}
	return d.value.String()
}

// writeFixed writes d in fixed-point notation with fmt's float sign, padding
// and alignment flags applied, keeping the intermediate text on the stack.
func (d Decimal) writeFixed(state fmt.State) {
	var text string
	if precision, ok := state.Precision(); ok {
		if !d.value.IsZero() {
			if neg, hi, lo, prec, fits := d.value.ToHiLo(); fits && precision >= 0 && precision <= 64 {
				var textBuf [128]byte
				out := formatU128DecimalFixed(textBuf[:0], neg, hi, lo, prec, int32(precision))
				text = string(out)
			} else {
				text = d.StringFixed(int32(precision)) //nolint:gosec // fmt caps precision far below math.MaxInt32
			}
		} else {
			text = d.StringFixed(int32(precision)) //nolint:gosec // fmt caps precision far below math.MaxInt32
		}
	} else if !d.value.IsZero() {
		if neg, hi, lo, prec, fits := d.value.ToHiLo(); fits {
			var textBuf [48]byte
			text = string(formatU128Decimal(&textBuf, neg, hi, lo, prec, true, false))
		} else {
			text = d.value.String()
		}
	} else {
		text = "0"
	}

	var sign string
	switch {
	case text[0] == '-':
		sign, text = "-", text[1:]
	case state.Flag('+'):
		sign = "+"
	case state.Flag(' '):
		sign = " "
	}
	width, _ := state.Width()
	padding := width - len(sign) - len(text)
	switch {
	case padding <= 0:
		_, _ = io.WriteString(state, sign)
		_, _ = io.WriteString(state, text)
	case state.Flag('-'):
		_, _ = io.WriteString(state, sign)
		_, _ = io.WriteString(state, text)
		writeRepeatedByte(state, ' ', padding)
	case state.Flag('0'):
		_, _ = io.WriteString(state, sign)
		writeRepeatedByte(state, '0', padding)
		_, _ = io.WriteString(state, text)
	default:
		writeRepeatedByte(state, ' ', padding)
		_, _ = io.WriteString(state, sign)
		_, _ = io.WriteString(state, text)
	}
}

const (
	spaces64 = "                                                                "
	zeroes64 = "0000000000000000000000000000000000000000000000000000000000000000"
)

func writeRepeatedByte(w io.Writer, b byte, count int) {
	s := spaces64
	if b == '0' {
		s = zeroes64
	}
	for count > 0 {
		n := min(count, len(s))
		_, _ = io.WriteString(w, s[:n])
		count -= n
	}
}
