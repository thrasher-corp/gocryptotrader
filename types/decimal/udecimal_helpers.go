//go:build udecimal_on

package decimal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/big"
	"math/bits"
	"strconv"
	"strings"

	"github.com/quagmt/udecimal" //nolint:depguard // Backend implementation for the GCT decimal façade.
)

// Implementation identifies the selected decimal backend.
const Implementation = "quagmt/udecimal"

const (
	maxPrecision    = 19
	maxStringDigits = 200

	// shopspringMaxDecodeExponent is shopspring's default MaxDecodeExponent.
	// udecimal's precision and expansion bounds already reject large exponents
	// except on zero and trailing-zero input; this limit rejects those too, so
	// the udecimal build accepts no exponent that the default build rejects.
	shopspringMaxDecodeExponent = 10000

	// A BSON Decimal128 is a little-endian IEEE 754-2008 decimal128 in the binary
	// integer decimal encoding. A finite value in its usual form holds, from the
	// top bit down, a sign bit, a 14-bit exponent biased by 6176 and a
	// coefficient of at most 34 decimal digits.
	decimal128Bytes        = 16
	decimal128ExponentBias = 6176
	decimal128MaxExponent  = 6111
	decimal128MaxDigits    = 34
)

type u128Pair struct {
	hi, lo uint64
}

var (
	errInvalidDecimal       = errors.New("invalid decimal")
	errPrecisionOutOfRange  = errors.New("decimal precision out of range")
	errExponentOutOfRange   = errors.New("decimal exponent out of range")
	errUnsupportedScanType  = errors.New("unsupported decimal scan type")
	errUnsupportedBSONValue = errors.New("unsupported BSON value for decimal")
	errDecimal128Overflow   = errors.New("decimal does not fit a BSON Decimal128")

	// decimal128MaxCoefficient is 10^34 - 1, the largest Decimal128 coefficient.
	decimal128MaxCoefficient = new(big.Int).Sub(new(big.Int).Exp(big.NewInt(10), big.NewInt(34), nil), big.NewInt(1))

	pow10U64 = [20]uint64{
		1, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9,
		1e10, 1e11, 1e12, 1e13, 1e14, 1e15, 1e16, 1e17, 1e18, 1e19,
	}

	// pow5U64 holds 5^0 through 5^22 (largest power of 5 below 2^53).
	pow5U64 = [23]uint64{
		1,
		5,
		25,
		125,
		625,
		3125,
		15625,
		78125,
		390625,
		1953125,
		9765625,
		48828125,
		244140625,
		1220703125,
		6103515625,
		30517578125,
		152587890625,
		762939453125,
		3814697265625,
		19073486328125,
		95367431640625,
		476837158203125,
		2384185791015625,
	}

	pow10U128 = [39]u128Pair{
		{hi: 0, lo: 1},
		{hi: 0, lo: 1e1},
		{hi: 0, lo: 1e2},
		{hi: 0, lo: 1e3},
		{hi: 0, lo: 1e4},
		{hi: 0, lo: 1e5},
		{hi: 0, lo: 1e6},
		{hi: 0, lo: 1e7},
		{hi: 0, lo: 1e8},
		{hi: 0, lo: 1e9},
		{hi: 0, lo: 1e10},
		{hi: 0, lo: 1e11},
		{hi: 0, lo: 1e12},
		{hi: 0, lo: 1e13},
		{hi: 0, lo: 1e14},
		{hi: 0, lo: 1e15},
		{hi: 0, lo: 1e16},
		{hi: 0, lo: 1e17},
		{hi: 0, lo: 1e18},
		{hi: 0, lo: 1e19},
		{hi: 5, lo: 7_766_279_631_452_241_920},
		{hi: 54, lo: 3_875_820_019_684_212_736},
		{hi: 542, lo: 1_864_712_049_423_024_128},
		{hi: 5_421, lo: 200_376_420_520_689_664},
		{hi: 54_210, lo: 2_003_764_205_206_896_640},
		{hi: 542_101, lo: 1_590_897_978_359_414_784},
		{hi: 5_421_010, lo: 15_908_979_783_594_147_840},
		{hi: 54_210_108, lo: 11_515_845_246_265_065_472},
		{hi: 542_101_086, lo: 4_477_988_020_393_345_024},
		{hi: 5_421_010_862, lo: 7_886_392_056_514_347_008},
		{hi: 54_210_108_624, lo: 5_076_944_270_305_263_616},
		{hi: 542_101_086_242, lo: 1_387_595_455_563_353_2928},
		{hi: 5_421_010_862_427, lo: 9_632_337_040_368_467_968},
		{hi: 54_210_108_624_275, lo: 4_089_650_035_136_921_600},
		{hi: 542_101_086_242_752, lo: 4_003_012_203_950_112_768},
		{hi: 5_421_010_862_427_522, lo: 3_136_633_892_082_024_448},
		{hi: 54_210_108_624_275_221, lo: 12_919_594_847_110_692_864},
		{hi: 542_101_086_242_752_217, lo: 68_739_955_140_067_328},
		{hi: 5_421_010_862_427_522_170, lo: 687_399_551_400_673_280},
	}

	// pow10Float64 holds exact IEEE-754 float64 values for 10^0 through 10^22
	// (since 5^22 < 2^53, every 10^k for 0 <= k <= 22 is exact in float64).
	pow10Float64 = [23]float64{
		1e0, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9,
		1e10, 1e11, 1e12, 1e13, 1e14, 1e15, 1e16, 1e17, 1e18, 1e19,
		1e20, 1e21, 1e22,
	}

	pow10Udecimal [39]udecimal.Decimal

	digitPairs = [200]byte{
		'0', '0', '0', '1', '0', '2', '0', '3', '0', '4', '0', '5', '0', '6', '0', '7', '0', '8', '0', '9',
		'1', '0', '1', '1', '1', '2', '1', '3', '1', '4', '1', '5', '1', '6', '1', '7', '1', '8', '1', '9',
		'2', '0', '2', '1', '2', '2', '2', '3', '2', '4', '2', '5', '2', '6', '2', '7', '2', '8', '2', '9',
		'3', '0', '3', '1', '3', '2', '3', '3', '3', '4', '3', '5', '3', '6', '3', '7', '3', '8', '3', '9',
		'4', '0', '4', '1', '4', '2', '4', '3', '4', '4', '4', '5', '4', '6', '4', '7', '4', '8', '4', '9',
		'5', '0', '5', '1', '5', '2', '5', '3', '5', '4', '5', '5', '5', '6', '5', '7', '5', '8', '5', '9',
		'6', '0', '6', '1', '6', '2', '6', '3', '6', '4', '6', '5', '6', '6', '6', '7', '6', '8', '6', '9',
		'7', '0', '7', '1', '7', '2', '7', '3', '7', '4', '7', '5', '7', '6', '7', '7', '7', '8', '7', '9',
		'8', '0', '8', '1', '8', '2', '8', '3', '8', '4', '8', '5', '8', '6', '8', '7', '8', '8', '8', '9',
		'9', '0', '9', '1', '9', '2', '9', '3', '9', '4', '9', '5', '9', '6', '9', '7', '9', '8', '9', '9',
	}

	hexDigitsLower = "0123456789abcdef"
	hexDigitsUpper = "0123456789ABCDEF"
)

func init() {
	for i, p := range &pow10U128 {
		d, err := udecimal.NewFromHiLo(false, p.hi, p.lo, 0)
		if err != nil {
			panic(err)
		}
		pow10Udecimal[i] = d
	}
}

func (u u128Pair) quoRem64(v uint64) (q u128Pair, rem uint64) {
	if u.hi == 0 {
		return u128Pair{lo: u.lo / v}, u.lo % v
	}
	if u.hi < v {
		qLo, r := bits.Div64(u.hi, u.lo, v)
		return u128Pair{lo: qLo}, r
	}
	qHi, r := bits.Div64(0, u.hi, v)
	qLo, r := bits.Div64(r, u.lo, v)
	return u128Pair{hi: qHi, lo: qLo}, r
}

func (u u128Pair) cmp(v u128Pair) int {
	if u.hi < v.hi {
		return -1
	}
	if u.hi > v.hi {
		return 1
	}
	if u.lo < v.lo {
		return -1
	}
	if u.lo > v.lo {
		return 1
	}
	return 0
}

func (u u128Pair) isZero() bool {
	return u.hi == 0 && u.lo == 0
}

func decimalDigitCountU64(v uint64) int64 {
	if v == 0 {
		return 0
	}
	est := (bits.Len64(v) * 1233) >> 12
	if est == 0 {
		return 1
	}
	if est < len(pow10U64) && v >= pow10U64[est] {
		return int64(est + 1)
	}
	return int64(est)
}

func decimalDigitCountU128(u u128Pair) int64 {
	if u.hi == 0 {
		return decimalDigitCountU64(u.lo)
	}
	// u.hi != 0 means u >= 2^64 > 10^19 and u <= 2^128 - 1 < 10^39.
	lo, hi := 19, 38
	for lo < hi {
		mid := (lo + hi + 1) >> 1
		if u.cmp(pow10U128[mid]) >= 0 {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return int64(lo + 1)
}

func trimTrailingZerosU64(v uint64, prec uint8) (res uint64, newPrec uint8) {
	if v == 0 || prec == 0 {
		return v, 0
	}
	if v >= 1e16 && prec >= 16 {
		q := v / 1e16
		if q*1e16 == v {
			v = q
			prec -= 16
		}
	}
	if v >= 1e8 && prec >= 8 {
		q := v / 1e8
		if q*1e8 == v {
			v = q
			prec -= 8
		}
	}
	if v >= 1e4 && prec >= 4 {
		q := v / 1e4
		if q*1e4 == v {
			v = q
			prec -= 4
		}
	}
	for prec > 0 && v%10 == 0 {
		v /= 10
		prec--
	}
	return v, prec
}

func trimTrailingZerosU128(u u128Pair, prec uint8) (res u128Pair, newPrec uint8) {
	if u.isZero() || prec == 0 {
		return u, 0
	}
	if u.hi == 0 {
		v, p := trimTrailingZerosU64(u.lo, prec)
		return u128Pair{lo: v}, p
	}
	for prec >= 16 {
		q, r := u.quoRem64(1e16)
		if r != 0 {
			break
		}
		u = q
		prec -= 16
	}
	for prec > 0 {
		q, r := u.quoRem64(10)
		if r != 0 {
			break
		}
		u = q
		prec--
	}
	return u, prec
}

func appendU64Digits(buf *[48]byte, n int, v uint64) int {
	for v >= 100 {
		q := v / 100
		r := (v - q*100) * 2
		v = q
		buf[n] = digitPairs[r+1]
		buf[n-1] = digitPairs[r]
		n -= 2
	}
	if v >= 10 {
		r := v * 2
		buf[n] = digitPairs[r+1]
		buf[n-1] = digitPairs[r]
		n -= 2
	} else {
		buf[n] = byte(v) + '0'
		n--
	}
	return n
}

func appendU128Digits(buf *[48]byte, n int, u u128Pair) int {
	if u.hi == 0 {
		return appendU64Digits(buf, n, u.lo)
	}
	var chunks [2]uint64
	nc := 0
	for u.hi != 0 {
		q, r := u.quoRem64(1e19)
		chunks[nc] = r
		nc++
		u = q
	}
	for c := range nc {
		rem := chunks[c]
		for range 9 {
			q := rem / 100
			r := (rem - q*100) * 2
			rem = q
			buf[n] = digitPairs[r+1]
			buf[n-1] = digitPairs[r]
			n -= 2
		}
		buf[n] = byte(rem) + '0' //nolint:gosec // rem < 10 after dividing out 18 digits
		n--
	}
	return appendU64Digits(buf, n, u.lo)
}

// parse8SWARDigits parses 8 ASCII decimal digits packed in little-endian v.
func parse8SWARDigits(v uint64) uint64 {
	d := v - 0x3030303030303030
	d = (d*10 + (d >> 8)) & 0x00FF00FF00FF00FF
	d = (d*100 + (d >> 16)) & 0x0000FFFF0000FFFF
	return (d&0xFFFF)*10000 + (d >> 32)
}

func is8ASCIIDigits(v uint64) bool {
	return ((v-0x3030303030303030)|(v+0x4646464646464646))&0x8080808080808080 == 0
}

// formatU128Decimal writes a non-zero 128-bit decimal from the right end of
// buf and returns the formatted subslice without copying. Max formatted length
// with quotes is 43 bytes.
func formatU128Decimal(buf *[48]byte, neg bool, hi, lo uint64, prec uint8, trimTrailingZeros, withQuotes bool) []byte {
	n := len(buf) - 1

	if withQuotes {
		buf[n] = '"'
		n--
	}

	u := u128Pair{hi: hi, lo: lo}
	var quo u128Pair
	var rem uint64
	if prec == 0 {
		quo = u
	} else {
		quo, rem = u.quoRem64(pow10U64[prec])
	}

	if rem == 0 {
		if !trimTrailingZeros && prec > 0 {
			for range int(prec) {
				buf[n] = '0'
				n--
			}
			buf[n] = '.'
			n--
		}
	} else {
		fracPrec := prec
		if trimTrailingZeros && rem%10 == 0 {
			rem, fracPrec = trimTrailingZerosU64(rem, fracPrec)
		}
		digitsWritten := 0
		for rem >= 100 {
			q := rem / 100
			r := (rem - q*100) * 2
			rem = q
			buf[n] = digitPairs[r+1]
			buf[n-1] = digitPairs[r]
			n -= 2
			digitsWritten += 2
		}
		if rem >= 10 {
			r := rem * 2
			buf[n] = digitPairs[r+1]
			buf[n-1] = digitPairs[r]
			n -= 2
			digitsWritten += 2
		} else {
			buf[n] = byte(rem) + '0'
			n--
			digitsWritten++
		}
		for range int(fracPrec) - digitsWritten {
			buf[n] = '0'
			n--
		}
		buf[n] = '.'
		n--
	}

	if quo.isZero() {
		buf[n] = '0'
		n--
	} else {
		n = appendU128Digits(buf, n, quo)
	}

	if neg {
		buf[n] = '-'
		n--
	}
	if withQuotes {
		buf[n] = '"'
		n--
	}

	return buf[n+1:]
}

// formatU128DecimalFixed writes a 128-bit decimal rounded half-away-from-zero
// to places fractional digits (padded with trailing zeroes) into buf and returns
// the formatted subslice. buf must have length >= 48 + max(places, 0).
func formatU128DecimalFixed(buf []byte, neg bool, hi, lo uint64, prec uint8, places int32) []byte {
	u := u128Pair{hi: hi, lo: lo}
	trim := false
	targetPrec := prec
	if int(places) < int(prec) {
		targetPrec = uint8(places) //nolint:gosec // places < prec <= maxPrecision (19)
		diff := prec - targetPrec
		q, r := u.quoRem64(pow10U64[diff])
		if r >= pow10U64[diff]>>1 {
			if q.hi == 0 {
				q.lo++
			} else {
				lo, c := bits.Add64(q.lo, 1, 0)
				hi, _ := bits.Add64(q.hi, 0, c)
				q = u128Pair{hi: hi, lo: lo}
			}
		}
		u = q
		if u.isZero() {
			neg = false
		} else if targetPrec == 0 {
			trim = true
		}
	}
	var raw [48]byte
	formatted := formatU128Decimal(&raw, neg, u.hi, u.lo, targetPrec, trim, false)
	out := buf[:0]
	out = append(out, formatted...)
	if places <= 0 {
		return out
	}
	wantFrac := int(places)
	if dot := bytes.IndexByte(out, '.'); dot >= 0 {
		fracDigits := len(out) - dot - 1
		for range wantFrac - fracDigits {
			out = append(out, '0')
		}
		return out
	}
	out = append(out, '.')
	for range wantFrac {
		out = append(out, '0')
	}
	return out
}

// parsePlainFast parses a plain ASCII decimal string (no exponent, no Unicode
// minus) directly into a u128 udecimal without heap allocations. It returns
// ok=false whenever the input needs the extended normalise/parseUdecimal path.
func parsePlainFast(s string, trimTrailingZeros, allowEdgeDot bool) (udecimal.Decimal, bool) {
	n := len(s)
	if n == 0 || n > maxStringDigits {
		return udecimal.Decimal{}, false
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
		return udecimal.Decimal{}, false
	}

	// Fast path for inputs with at most 19 digit characters: fits in uint64.
	if n-i <= maxPrecision {
		return parsePlainSmall64(s[i:], neg, trimTrailingZeros, allowEdgeDot)
	}

	return parsePlainLarge128(s[i:], neg, trimTrailingZeros, allowEdgeDot)
}

func parsePlainSmall64(s string, neg, trimTrailingZeros, allowEdgeDot bool) (udecimal.Decimal, bool) {
	n := len(s)
	var coef uint64
	var prec uint8
	hasDot := false
	dotAtStart := false
	dotAtEnd := false
	i := 0

	// SWAR 8-digits-at-a-time scan with a single '.' jump so fractional digits
	// after a short integer part (e.g. "12345.6789012345") are parsed via SWAR
	// without re-scanning the leading bytes.
	swarFailed := false
	for i+8 <= n {
		chunk := binary.LittleEndian.Uint64([]byte(s[i : i+8]))
		if !is8ASCIIDigits(chunk) {
			swarFailed = true
			break
		}
		coef = coef*100000000 + parse8SWARDigits(chunk)
		if hasDot {
			prec += 8
		}
		i += 8
	}
	if swarFailed && !hasDot && i < n && s[i] >= '0' && s[i] <= '9' {
		for i < n {
			c := s[i]
			if c < '0' || c > '9' {
				break
			}
			coef = coef*10 + uint64(c-'0')
			i++
		}
		if i < n && s[i] == '.' {
			hasDot = true
			dotAtStart = false
			dotAtEnd = i == n-1
			i++
			if i == n {
				if !allowEdgeDot {
					return udecimal.Decimal{}, false
				}
				if coef == 0 {
					return udecimal.Zero, true
				}
				d, err := udecimal.NewFromHiLo(neg, 0, coef, 0)
				if err != nil {
					return udecimal.Decimal{}, false
				}
				return d, true
			}
			for i+8 <= n {
				chunk := binary.LittleEndian.Uint64([]byte(s[i : i+8]))
				if !is8ASCIIDigits(chunk) {
					break
				}
				coef = coef*100000000 + parse8SWARDigits(chunk)
				prec += 8
				i += 8
			}
		}
	}

	for ; i < n; i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			coef = coef*10 + uint64(c-'0')
			if hasDot {
				prec++
			}
			continue
		}
		if c == '.' && !hasDot {
			hasDot = true
			dotAtStart = i == 0
			dotAtEnd = i == n-1
			continue
		}
		return udecimal.Decimal{}, false
	}
	if coef == 0 && !hasDot && n == 0 {
		return udecimal.Decimal{}, false
	}
	if hasDot && !allowEdgeDot && (dotAtStart || dotAtEnd) {
		return udecimal.Decimal{}, false
	}
	if coef == 0 {
		return udecimal.Zero, true
	}
	if trimTrailingZeros && prec > 0 && coef%10 == 0 {
		coef, prec = trimTrailingZerosU64(coef, prec)
	}
	d, err := udecimal.NewFromHiLo(neg, 0, coef, prec)
	if err != nil {
		return udecimal.Decimal{}, false
	}
	return d, true
}

func parsePlainLarge128(s string, neg, trimTrailingZeros, allowEdgeDot bool) (udecimal.Decimal, bool) {
	var hi, lo uint64
	var chunk uint64
	chunkDigits := 0
	var prec uint8
	hasDot := false
	dotAtStart := false
	dotAtEnd := false
	digits := 0

	for i := range len(s) {
		c := s[i]
		if c >= '0' && c <= '9' {
			chunk = chunk*10 + uint64(c-'0')
			chunkDigits++
			digits++
			if hasDot {
				prec++
				if prec > maxPrecision {
					return udecimal.Decimal{}, false
				}
			}
			if chunkDigits == maxPrecision {
				if hi > ^uint64(0)/1e19 {
					return udecimal.Decimal{}, false
				}
				mHi, mLo := bits.Mul64(lo, 1e19)
				mHi += hi * 1e19
				newLo, carry := bits.Add64(mLo, chunk, 0)
				newHi, carry2 := bits.Add64(mHi, 0, carry)
				if carry2 != 0 {
					return udecimal.Decimal{}, false
				}
				hi, lo = newHi, newLo
				chunk = 0
				chunkDigits = 0
			}
			continue
		}
		if c == '.' && !hasDot {
			if chunkDigits > 0 {
				if hi > ^uint64(0)/pow10U64[chunkDigits] {
					return udecimal.Decimal{}, false
				}
				mHi, mLo := bits.Mul64(lo, pow10U64[chunkDigits])
				mHi += hi * pow10U64[chunkDigits]
				newLo, carry := bits.Add64(mLo, chunk, 0)
				newHi, carry2 := bits.Add64(mHi, 0, carry)
				if carry2 != 0 {
					return udecimal.Decimal{}, false
				}
				hi, lo = newHi, newLo
				chunk = 0
				chunkDigits = 0
			}
			hasDot = true
			dotAtStart = i == 0
			dotAtEnd = i == len(s)-1
			continue
		}
		return udecimal.Decimal{}, false
	}
	if digits == 0 {
		return udecimal.Decimal{}, false
	}
	if hasDot && !allowEdgeDot && (dotAtStart || dotAtEnd) {
		return udecimal.Decimal{}, false
	}
	if chunkDigits > 0 {
		if hi > ^uint64(0)/pow10U64[chunkDigits] {
			return udecimal.Decimal{}, false
		}
		mHi, mLo := bits.Mul64(lo, pow10U64[chunkDigits])
		mHi += hi * pow10U64[chunkDigits]
		newLo, carry := bits.Add64(mLo, chunk, 0)
		newHi, carry2 := bits.Add64(mHi, 0, carry)
		if carry2 != 0 {
			return udecimal.Decimal{}, false
		}
		hi, lo = newHi, newLo
	}
	if hi == 0 && lo == 0 {
		return udecimal.Zero, true
	}
	if trimTrailingZeros && prec > 0 {
		u := u128Pair{hi: hi, lo: lo}
		u, prec = trimTrailingZerosU128(u, prec)
		hi, lo = u.hi, u.lo
	}
	d, err := udecimal.NewFromHiLo(neg, hi, lo, prec)
	if err != nil {
		return udecimal.Decimal{}, false
	}
	return d, true
}

// parseUdecimal reconstructs values beyond udecimal's 200-character parser
// limit because internal arithmetic can produce larger values.
func parseUdecimal(value string) (udecimal.Decimal, error) {
	if len(value) <= maxStringDigits {
		if d, ok := parsePlainFast(value, false, false); ok {
			return d, nil
		}
		return udecimal.Parse(value)
	}
	negative := strings.HasPrefix(value, "-")
	value = strings.TrimPrefix(value, "-")
	decimalPoint := strings.IndexByte(value, '.')
	fractionalDigits := 0
	if decimalPoint >= 0 {
		fractionalDigits = len(value) - decimalPoint - 1
		value = value[:decimalPoint] + value[decimalPoint+1:]
	}
	result := udecimal.Zero
	for value != "" {
		chunkLength := min(len(value), maxStringDigits)
		chunk, err := udecimal.Parse(value[:chunkLength])
		if err != nil {
			return udecimal.Decimal{}, err
		}
		result = result.Mul(powerOfTenUdecimal(chunkLength)).Add(chunk)
		value = value[chunkLength:]
	}
	if fractionalDigits > 0 {
		result = result.MustDiv(powerOfTenUdecimal(fractionalDigits))
	}
	if negative {
		return result.Neg(), nil
	}
	return result, nil
}

// newUdecimalFromFloat accepts every finite float because udecimal's native
// constructor uses fixed notation and rejects large finite values over its
// parser length limit. It converts the shortest decimal form that round-trips
// to a float of bitSize bits.
func newUdecimalFromFloat(value float64, bitSize int) (udecimal.Decimal, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return udecimal.Decimal{}, fmt.Errorf("%w: non-finite float %v", errInvalidDecimal, value)
	}
	if value == 0 {
		return udecimal.Zero, nil
	}
	// Exact binary-to-decimal fast path for float64: when |value| is an exact
	// integer <= 2^53 or m*5^(-e) < 2^53 (which guarantees m*5^(-e)/10^(-e) is
	// the unique shortest round-trip decimal), convert directly without
	// invoking strconv.AppendFloat.
	if bitSize == 64 {
		if d, ok := exactFloat64ToUdecimal(value); ok {
			return d, nil
		}
	}
	var buf [32]byte
	formatted := strconv.AppendFloat(buf[:0], value, 'g', -1, bitSize)
	if d, ok := parseFloatBytesFast(formatted); ok {
		return d, nil
	}
	return newUdecimalFromFloatSlow(string(formatted))
}

func exactFloat64ToUdecimal(value float64) (udecimal.Decimal, bool) {
	fbits := math.Float64bits(value)
	neg := fbits>>63 != 0
	expBits := int((fbits >> 52) & 0x7FF)
	if expBits == 0 || expBits == 0x7FF {
		return udecimal.Decimal{}, false
	}
	mant := (fbits & ((1 << 52) - 1)) | (1 << 52)
	exp := expBits - 1023 - 52
	tz := bits.TrailingZeros64(mant)
	mant >>= uint(tz)
	exp += tz

	if exp >= 0 {
		// Exact integer representable in <= 53 bits: its exact decimal value has
		// <= 16 digits and is strictly shorter than any non-integer form.
		if exp > 52 || mant >= (1<<(53-uint(exp))) {
			return udecimal.Decimal{}, false
		}
		d, err := udecimal.NewFromHiLo(neg, 0, mant<<uint(exp), 0)
		if err != nil {
			return udecimal.Decimal{}, false
		}
		return d, true
	}

	// exp < 0: |value| = mant * 5^k / 10^k where k = -exp.
	// When mant * 5^k < 2^53, 0.5*ULP(value) < 0.5 * 10^(-k), so mant*5^k / 10^k
	// is strictly the unique shortest round-trip decimal representation.
	k := -exp
	if k >= len(pow5U64) || mant >= (1<<53)/pow5U64[k] {
		return udecimal.Decimal{}, false
	}
	coef := mant * pow5U64[k]
	// k <= 22 and coef < 2^53 < 10^16, so fractional precision after trimming
	// trailing zeroes is at most k <= 22; wait: if k > maxPrecision it still has
	// trailing binary fives/factors only if coef % 10^(k-19) == 0, which cannot
	// happen for odd mant because 5 does not divide 2^k. Therefore k <= maxPrecision
	// is guaranteed whenever coef < 2^53 and k > 19? Actually 5^20 = 9.53e13 < 2^53,
	// so e.g. 2^(-20) has coef = 5^20 < 2^53 with prec = 20 > maxPrecision (19)!
	// Guard k <= maxPrecision so truncation to 19 places never alters the value.
	if k > maxPrecision {
		return udecimal.Decimal{}, false
	}
	coef, prec := trimTrailingZerosU64(coef, uint8(k))
	d, err := udecimal.NewFromHiLo(neg, 0, coef, prec)
	if err != nil {
		return udecimal.Decimal{}, false
	}
	return d, true
}

// parseFloatBytesFast parses the ASCII 'g'-formatted float bytes produced by
// strconv.AppendFloat directly into a udecimal without intermediate string
// allocations.
func parseFloatBytesFast(b []byte) (udecimal.Decimal, bool) {
	n := len(b)
	i := 0
	neg := false
	switch b[0] {
	case '-':
		neg = true
		i = 1
	case '+':
		i = 1
	}

	var mant uint64
	mantDigits := 0
	fracDigits := 0
	hasDot := false
	exp := 0
	hasExp := false

	for ; i < n; i++ {
		c := b[i]
		if c >= '0' && c <= '9' {
			mant = mant*10 + uint64(c-'0')
			mantDigits++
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
		return udecimal.Decimal{}, false
	}
	if mantDigits == 0 {
		return udecimal.Decimal{}, false
	}

	if hasExp {
		if i >= n {
			return udecimal.Decimal{}, false
		}
		expNeg := false
		switch b[i] {
		case '-':
			expNeg = true
			i++
		case '+':
			i++
		}
		if i >= n {
			return udecimal.Decimal{}, false
		}
		for ; i < n; i++ {
			c := b[i]
			if c < '0' || c > '9' {
				return udecimal.Decimal{}, false
			}
			exp = exp*10 + int(c-'0')
			if exp > shopspringMaxDecodeExponent+1000 {
				return udecimal.Decimal{}, false
			}
		}
		if expNeg {
			exp = -exp
		}
	}

	scale := int64(fracDigits) - int64(exp)
	if scale > shopspringMaxDecodeExponent || scale < -shopspringMaxDecodeExponent {
		return udecimal.Decimal{}, false
	}
	if mant == 0 {
		return udecimal.Zero, true
	}

	switch {
	case scale >= 0 && scale <= maxPrecision:
		var prec uint8
		if trim := uint8(scale); trim > 0 && mant%10 == 0 {
			mant, prec = trimTrailingZerosU64(mant, trim)
		} else {
			prec = trim
		}
		d, err := udecimal.NewFromHiLo(neg, 0, mant, prec)
		if err != nil {
			return udecimal.Decimal{}, false
		}
		return d, true
	case scale > maxPrecision:
		excess := scale - maxPrecision
		if excess >= int64(mantDigits) {
			return udecimal.Zero, true
		}
		div := pow10U64[excess]
		mant /= div
		if mant == 0 {
			return udecimal.Zero, true
		}
		var prec uint8 = maxPrecision
		if mant%10 == 0 {
			mant, prec = trimTrailingZerosU64(mant, prec)
		}
		d, err := udecimal.NewFromHiLo(neg, 0, mant, prec)
		if err != nil {
			return udecimal.Decimal{}, false
		}
		return d, true
	default:
		// scale < 0: multiply mant by 10^(-scale).
		zeros := int(-scale)
		if zeros < len(pow10U128) {
			p := pow10U128[zeros]
			if p.hi == 0 {
				hi, lo := bits.Mul64(mant, p.lo)
				d, err := udecimal.NewFromHiLo(neg, hi, lo, 0)
				if err != nil {
					return udecimal.Decimal{}, false
				}
				return d, true
			}
		}
		// Large finite float (e.g. MaxFloat64): multiply udecimal by power of ten directly.
		base, err := udecimal.NewFromHiLo(neg, 0, mant, 0)
		if err != nil {
			return udecimal.Decimal{}, false
		}
		return base.Mul(powerOfTenUdecimal(zeros)), true
	}
}

func newUdecimalFromFloatSlow(formatted string) (udecimal.Decimal, error) {
	exponentIndex := strings.IndexAny(formatted, "eE")
	if exponentIndex < 0 {
		normalised, err := normalise(formatted, true)
		if err != nil {
			return udecimal.Decimal{}, err
		}
		return parseUdecimal(normalised)
	}
	// FormatFloat guarantees a valid base-10 exponent after e or E.
	exponent, _ := strconv.Atoi(formatted[exponentIndex+1:])
	if exponent < 0 {
		normalised, err := normalise(formatted, true)
		if err != nil {
			return udecimal.Decimal{}, err
		}
		return parseUdecimal(normalised)
	}
	mantissa, err := normalise(formatted[:exponentIndex], true)
	if err != nil {
		return udecimal.Decimal{}, err
	}
	result, err := parseUdecimal(mantissa)
	if err != nil {
		return udecimal.Decimal{}, err
	}
	return result.Mul(powerOfTenUdecimal(exponent)), nil
}

// powerOfTenUdecimal builds large powers in parser-sized chunks because
// udecimal.MustParse rejects strings longer than 200 characters.
func powerOfTenUdecimal(exponent int) udecimal.Decimal {
	if exponent < len(pow10Udecimal) {
		return pow10Udecimal[exponent]
	}
	result := udecimal.One
	for exponent > 0 {
		chunkLength := min(exponent, len(pow10Udecimal)-1)
		result = result.Mul(pow10Udecimal[chunkLength])
		exponent -= chunkLength
	}
	return result
}

// applyUdecimalPrecision applies udecimal's native 19-place precision limit
// after scientific notation has been converted into digits and a scale.
func applyUdecimalPrecision(digits string, scale int64, truncate bool, original string) (normalised string, normalisedScale int64, err error) {
	if digits == "" {
		return "0", 0, nil
	}
	if scale <= maxPrecision {
		return digits, scale, nil
	}
	if !truncate {
		return "", 0, fmt.Errorf("%w: %q requires %d fractional digits", errPrecisionOutOfRange, original, scale)
	}
	excess := int(scale - maxPrecision)
	if excess >= len(digits) {
		return "0", 0, nil
	}
	digits = digits[:len(digits)-excess]
	scale = maxPrecision
	for scale > 0 && strings.HasSuffix(digits, "0") {
		digits = strings.TrimSuffix(digits, "0")
		scale--
	}
	return digits, scale, nil
}

// powUdecimal rejects fractional exponents because udecimal.PowToIntPart
// silently truncates them, which would make the existing Pow API misleading.
func powUdecimal(value, exponent udecimal.Decimal) (udecimal.Decimal, error) {
	if eNeg, eHi, eLo, ePrec, ok := exponent.ToHiLo(); ok {
		if ePrec > 0 {
			_, rem := (u128Pair{hi: eHi, lo: eLo}).quoRem64(pow10U64[ePrec])
			if rem != 0 {
				return udecimal.Decimal{}, fmt.Errorf("%w: fractional exponent %s", errInvalidDecimal, exponent)
			}
			if eHi == 0 {
				eLo /= pow10U64[ePrec]
			} else {
				q, _ := (u128Pair{hi: eHi, lo: eLo}).quoRem64(pow10U64[ePrec])
				eHi, eLo = q.hi, q.lo
			}
		}
		if value.IsZero() {
			// The default build returns zero for every power of zero, including 0^0
			// and negative powers, where PowToIntPart returns one or an error.
			return udecimal.Zero, nil
		}
		if eHi != 0 || eLo > math.MaxInt32 {
			return udecimal.Decimal{}, udecimal.ErrExponentTooLarge
		}
		exp := int32(eLo)
		if eNeg {
			exp = -exp
		}
		switch exp {
		case 0:
			return udecimal.One, nil
		case 1:
			return value, nil
		case 2:
			// Squaring via Mul applies the identical 19-place truncation as PowInt32(2)
			// without trimTrailingZeros and u256 squaring overhead.
			return value.Mul(value), nil
		case -1:
			// Reciprocal of a value with <= 19 places has identical truncation to One/value.
			return udecimal.One.MustDiv(value), nil
		case 3:
			if _, _, _, vPrec, ok := value.ToHiLo(); ok && int(vPrec)*2 <= maxPrecision {
				return value.Mul(value).Mul(value), nil
			}
		}
		return value.PowInt32(exp)
	}

	if exponent.Prec() > 0 && !exponent.Trunc(0).Equal(exponent) {
		return udecimal.Decimal{}, fmt.Errorf("%w: fractional exponent %s", errInvalidDecimal, exponent)
	}
	if value.IsZero() {
		return udecimal.Zero, nil
	}
	return value.PowToIntPart(exponent)
}

// roundUdecimal handles negative places because udecimal.RoundHAZ accepts only
// an unsigned fractional precision while the existing Round API accepts int32.
func roundUdecimal(value udecimal.Decimal, places int32) udecimal.Decimal {
	if places >= 0 {
		if places >= maxPrecision {
			return value
		}
		return value.RoundHAZ(uint8(places))
	}

	zeroes := -int64(places)
	if zeroes > integerDigitCount(value) {
		// The rounding position is left of every significant digit, so the result
		// is zero. Besides avoiding unnecessary work, this makes extreme int32
		// places safe without attempting to construct a ginormous power of ten.
		return udecimal.Zero
	}
	scale := powerOfTenUdecimal(int(zeroes))
	return value.MustDiv(scale).RoundHAZ(0).Mul(scale)
}

// truncateUdecimal handles negative precision because udecimal.Trunc accepts
// only an unsigned fractional precision.
func truncateUdecimal(value udecimal.Decimal, precision int32) udecimal.Decimal {
	if precision >= 0 {
		if precision >= maxPrecision {
			return value
		}
		return value.Trunc(uint8(precision))
	}

	zeroes := -int64(precision)
	if zeroes > integerDigitCount(value) {
		// Truncating left of every significant digit leaves zero. As in
		// roundUdecimal, this also keeps extreme int32 precision from
		// constructing a ginormous power of ten.
		return udecimal.Zero
	}
	scale := powerOfTenUdecimal(int(zeroes))
	return value.MustDiv(scale).Trunc(0).Mul(scale)
}

// integerDigitCount returns the number of significant digits before the
// decimal point.
func integerDigitCount(value udecimal.Decimal) int64 {
	if _, hi, lo, prec, ok := value.ToHiLo(); ok {
		q := u128Pair{hi: hi, lo: lo}
		if prec > 0 {
			q, _ = q.quoRem64(pow10U64[prec])
		}
		return decimalDigitCountU128(q)
	}
	integerText := strings.TrimPrefix(value.String(), "-")
	if decimalPoint := strings.IndexByte(integerText, '.'); decimalPoint >= 0 {
		integerText = integerText[:decimalPoint]
	}
	return int64(len(strings.TrimLeft(integerText, "0")))
}

// parseDecimalParts validates a decimal string and converts its mantissa and
// exponent into unsigned significant digits, a fractional scale and a sign.
func parseDecimalParts(value string) (digits string, scale int64, negative bool, err error) {
	if value == "" {
		return "", 0, false, fmt.Errorf("%w: empty input", errInvalidDecimal)
	}

	mantissa := value
	var exponent int64
	if exponentIndex := strings.IndexAny(value, "eE"); exponentIndex >= 0 {
		var parseErr error
		exponent, parseErr = strconv.ParseInt(value[exponentIndex+1:], 10, 32)
		if parseErr != nil {
			return "", 0, false, fmt.Errorf("%w: invalid exponent in %q", errInvalidDecimal, value)
		}
		mantissa = value[:exponentIndex]
	}

	if mantissa != "" && (mantissa[0] == '-' || mantissa[0] == '+') {
		negative = mantissa[0] == '-'
		mantissa = mantissa[1:]
	}
	if mantissa == "" {
		return "", 0, false, fmt.Errorf("%w: invalid input %q", errInvalidDecimal, value)
	}

	decimalPoint := strings.IndexByte(mantissa, '.')
	if decimalPoint != strings.LastIndexByte(mantissa, '.') {
		return "", 0, false, fmt.Errorf("%w: invalid input %q", errInvalidDecimal, value)
	}
	integerPart, fractionalPart := mantissa, ""
	if decimalPoint >= 0 {
		integerPart = mantissa[:decimalPoint]
		fractionalPart = mantissa[decimalPoint+1:]
	}
	if integerPart == "" && fractionalPart == "" {
		return "", 0, false, fmt.Errorf("%w: invalid input %q", errInvalidDecimal, value)
	}
	digits = integerPart + fractionalPart
	for _, digit := range digits {
		if digit < '0' || digit > '9' {
			return "", 0, false, fmt.Errorf("%w: invalid input %q", errInvalidDecimal, value)
		}
	}

	digits = strings.TrimLeft(digits, "0")
	scale = int64(len(fractionalPart)) - exponent
	if scale > shopspringMaxDecodeExponent || scale < -shopspringMaxDecodeExponent {
		// Like the default build, reject these even for zero and trailing-zero
		// input that udecimal could represent.
		return "", 0, false, fmt.Errorf("%w: %q", errExponentOutOfRange, value)
	}
	for scale > 0 && strings.HasSuffix(digits, "0") {
		digits = strings.TrimSuffix(digits, "0")
		scale--
	}
	if digits == "" {
		return "0", 0, negative, nil
	}
	return digits, scale, negative, nil
}

// formatDecimalParts rebuilds canonical plain-decimal text after parsing and
// precision enforcement, rejecting exponent expansion beyond the parser cap.
func formatDecimalParts(digits string, scale int64, negative bool) (string, error) {
	if digits == "0" {
		return digits, nil
	}
	if scale < 0 {
		if int64(len(digits))-scale > maxStringDigits {
			return "", fmt.Errorf("%w: input exceeds %d digits", errInvalidDecimal, maxStringDigits)
		}
		digits += strings.Repeat("0", int(-scale))
		scale = 0
	}
	if int64(len(digits)) <= scale {
		digits = strings.Repeat("0", int(scale)-len(digits)+1) + digits
	}
	if scale > 0 {
		decimalIndex := len(digits) - int(scale)
		digits = digits[:decimalIndex] + "." + digits[decimalIndex:]
	}
	if negative {
		digits = "-" + digits
	}
	return digits, nil
}

// normalise expands scientific notation because udecimal.Parse does not
// support it, then enforces udecimal's precision and parser limits.
func normalise(value string, truncate bool) (string, error) {
	digits, scale, negative, err := parseDecimalParts(value)
	if err != nil {
		return "", err
	}
	digits, scale, err = applyUdecimalPrecision(digits, scale, truncate, value)
	if err != nil {
		return "", err
	}
	return formatDecimalParts(digits, scale, negative)
}

// encodeDecimal128 stores value as a BSON Decimal128 the way the default build
// does. Trailing zeros move from the coefficient to the exponent only while the
// coefficient exceeds 34 digits, and a value that still does not fit is an
// error rather than being rounded.
func encodeDecimal128(value udecimal.Decimal) ([]byte, error) {
	// StringFixed at the stored precision keeps the trailing zeros that String
	// drops, so its digits are the stored coefficient.
	digits := strings.Replace(strings.TrimPrefix(value.StringFixed(value.PrecUint()), "-"), ".", "", 1)
	exponent := -int(value.PrecUint())
	// Only a value whose magnitude is at least one has more than 34 digits, so
	// these have no leading zeros. Stopping at the largest exponent keeps a huge power of ten
	// from overflowing the exponent field.
	if len(digits) > decimal128MaxDigits {
		trailingZeros := len(digits) - len(strings.TrimRight(digits, "0"))
		moved := min(len(digits)-decimal128MaxDigits, trailingZeros, decimal128MaxExponent-exponent)
		digits = digits[:len(digits)-moved]
		exponent += moved
		if len(digits) > decimal128MaxDigits {
			return nil, fmt.Errorf("%w: its coefficient needs %d digits at exponent %d", errDecimal128Overflow, len(digits), exponent)
		}
	}
	// The digits are plain decimal text, so SetString cannot fail.
	coefficient, _ := new(big.Int).SetString(digits, 10)
	var coefficientBytes [decimal128Bytes]byte
	coefficient.FillBytes(coefficientBytes[:])
	high := binary.BigEndian.Uint64(coefficientBytes[:8]) | uint64(exponent+decimal128ExponentBias)<<49 //nolint:gosec // the biased exponent is between 6157 and 12287
	if value.IsNeg() {
		high |= 1 << 63
	}
	data := make([]byte, decimal128Bytes)
	binary.LittleEndian.PutUint64(data, binary.BigEndian.Uint64(coefficientBytes[8:]))
	binary.LittleEndian.PutUint64(data[8:], high)
	return data, nil
}

// decodeDecimal128 reads a BSON Decimal128 the way the default build does: NaN
// and infinities are errors, and IEEE 754 reads a coefficient above 10^34 - 1
// as zero. A value needing more than 19 fractional digits or expanding beyond
// 200 digits is rejected, as its scientific notation would be.
func decodeDecimal128(data []byte) (Decimal, error) {
	low := binary.LittleEndian.Uint64(data)
	high := binary.LittleEndian.Uint64(data[8:])
	switch {
	case high>>59&0xF == 0xF:
		return Decimal{}, fmt.Errorf("%w: BSON Decimal128 NaN or infinity", errInvalidDecimal)
	case high>>61&3 == 3:
		// This form's coefficient always exceeds 10^34 - 1.
		return Decimal{}, nil
	}
	negative := high>>63 == 1
	exponent := int64(high>>49&0x3FFF) - decimal128ExponentBias
	high &= 1<<49 - 1
	var coefficientBytes [decimal128Bytes]byte
	binary.BigEndian.PutUint64(coefficientBytes[:8], high)
	binary.BigEndian.PutUint64(coefficientBytes[8:], low)
	coefficient := new(big.Int).SetBytes(coefficientBytes[:])
	if coefficient.Cmp(decimal128MaxCoefficient) > 0 {
		return Decimal{}, nil
	}
	if exponent <= 0 && exponent >= -maxPrecision {
		// The default build keeps the stored exponent. Keeping the coefficient's
		// trailing zeros likewise lets a non-zero value read and written back keep
		// its encoding.
		value, err := udecimal.NewFromHiLo(negative, high, low, uint8(-exponent))
		if err != nil {
			return Decimal{}, fmt.Errorf("%w: %w", errInvalidDecimal, err)
		}
		return Decimal{value: value}, nil
	}
	text := coefficient.String() + "e" + strconv.FormatInt(exponent, 10)
	if negative {
		text = "-" + text
	}
	return NewFromString(text)
}
