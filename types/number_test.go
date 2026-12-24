package types

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

// TestNumberUnmarshalJSON asserts the following behaviour:
// * Literal numbers and quoted are valid
// * Values parsing as NaN or an infinity return ErrNonFiniteNumber
// * Anything else returns errInvalidNumberValue
func TestNumberUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var n Number

	err := n.UnmarshalJSON([]byte(`"0.00000001"`))
	assert.NoError(t, err, "Unmarshal should not error")
	assert.Equal(t, 1e-8, n.Float64(), "Float64() should return the correct value")

	err = n.UnmarshalJSON([]byte(`""`))
	assert.NoError(t, err, "Unmarshal should not error")
	assert.Zero(t, n.Float64(), "UnmarshalJSON should parse empty as 0")

	err = n.UnmarshalJSON([]byte(`null`))
	assert.NoError(t, err, "Unmarshal should not error")
	assert.Zero(t, n.Float64(), "UnmarshalJSON should parse empty as 0")

	err = n.UnmarshalJSON([]byte(`1337.37`))
	assert.NoError(t, err, "Unmarshal should not error on number types")
	assert.Equal(t, 1337.37, n.Float64(), "UnmarshalJSON should handle raw numerics")

	// Invalid value checking
	for _, i := range []string{`"MEOW"`, `false`, `true`, `"1337.37`} {
		err = n.UnmarshalJSON([]byte(i))
		assert.ErrorIsf(t, err, errInvalidNumberValue, "UnmarshalJSON should error with invalid Value for %q", i)
	}

	t.Run("non-finite values", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ data, text string }{
			{`"NaN"`, "NaN"},
			{`"nan"`, "nan"},
			{`"Inf"`, "Inf"},
			{`"+Inf"`, "+Inf"},
			{`"-Inf"`, "-Inf"},
			{`"inf"`, "inf"},
			{`"Infinity"`, "Infinity"},
			{`"-infinity"`, "-infinity"},
			{`"NAN"`, "NAN"},
			{`"+INFINITY"`, "+INFINITY"},
			{`"nAn"`, "nAn"},
			{`"+iNF"`, "+iNF"},
			{`"-InFiNiTy"`, "-InFiNiTy"},
			{`-Inf`, "-Inf"},
			{`-infinity`, "-infinity"},
		} {
			t.Run(tc.data, func(t *testing.T) {
				t.Parallel()
				held := Number(7)
				err := held.UnmarshalJSON([]byte(tc.data))
				assert.ErrorIs(t, err, ErrNonFiniteNumber, "UnmarshalJSON should refuse a non-finite value")
				assert.EqualError(t, err, ErrNonFiniteNumber.Error()+": "+tc.text, "UnmarshalJSON should name the value it refuses")
				assert.Equal(t, Number(7), held, "UnmarshalJSON should leave the number as it was when it refuses a value")
			})
		}
	})

	t.Run("non-finite values through the JSON decoder", func(t *testing.T) {
		t.Parallel()
		for _, text := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf", "inf", "Infinity", "-infinity", "NAN", "+INFINITY", "nAn", "+iNF", "-InFiNiTy"} {
			t.Run(text, func(t *testing.T) {
				t.Parallel()
				var decoded struct {
					Value Number `json:"value"`
				}
				err := json.Unmarshal([]byte(`{"value":"`+text+`"}`), &decoded)
				assert.ErrorIs(t, err, ErrNonFiniteNumber, "Unmarshal should refuse a non-finite value")
				assert.ErrorContains(t, err, text, "Unmarshal should name the value it refuses")
			})
		}
	})

	t.Run("finite values", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			data string
			exp  float64
		}{
			{`"1.7976931348623157e308"`, 1.7976931348623157e308},
			{`"-1.7976931348623157e308"`, -1.7976931348623157e308},
			{`"5e-324"`, 5e-324},
			{`"-0"`, 0},
			{`1e308`, 1e308},
			{`-42.5`, -42.5},
		} {
			t.Run(tc.data, func(t *testing.T) {
				t.Parallel()
				var held Number
				assert.NoError(t, held.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON should not error for a finite value")
				assert.Equal(t, tc.exp, held.Float64(), "UnmarshalJSON should decode a finite value")
			})
		}
	})

	t.Run("values parsing to no number", func(t *testing.T) {
		t.Parallel()
		for _, data := range []string{`"1e309"`, `"-1e309"`, `"+NaN"`, `"infin"`, `"nanx"`, `NaN`, `Infinity`, `inf`} {
			t.Run(data, func(t *testing.T) {
				t.Parallel()
				held := Number(7)
				err := held.UnmarshalJSON([]byte(data))
				assert.ErrorIs(t, err, errInvalidNumberValue, "UnmarshalJSON should refuse a value that is not a number")
				assert.NotErrorIs(t, err, ErrNonFiniteNumber, "UnmarshalJSON should not report a value that is not a number as non-finite")
				assert.Equal(t, Number(7), held, "UnmarshalJSON should leave the number as it was when it refuses a value")
			})
		}
	})
}

// numberHolder marshals a Number from its own MarshalJSON, as request types formatting other fields themselves do
type numberHolder struct {
	Value Number
}

func (h numberHolder) MarshalJSON() ([]byte, error) {
	type alias numberHolder
	return json.Marshal(alias(h))
}

// TestNumberMarshalJSON asserts the following behaviour:
// 0 marshalls to quoted empty string
// NaN and infinities return ErrNonFiniteNumber
// Anything else marshalls as a quoted number
func TestNumberMarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		value Number
		exp   string
		err   string
	}{
		{name: "zero", exp: `""`},
		{name: "negative zero", value: Number(math.Copysign(0, -1)), exp: `""`},
		{name: "a number", value: 1337.1337, exp: `"1337.1337"`},
		{name: "NaN", value: Number(math.NaN()), err: "NaN"},
		{name: "positive infinity", value: Number(math.Inf(1)), err: "+Inf"},
		{name: "negative infinity", value: Number(math.Inf(-1)), err: "-Inf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data, err := tc.value.MarshalJSON()
			if tc.err != "" {
				require.ErrorIs(t, err, ErrNonFiniteNumber, "MarshalJSON must refuse a non-finite value")
				assert.EqualError(t, err, ErrNonFiniteNumber.Error()+": "+tc.err, "MarshalJSON should name the value it refuses")
				assert.Nil(t, data, "MarshalJSON should return no data for a value it refuses")
				for _, holder := range []struct {
					name  string
					value any
				}{
					{name: "a value", value: tc.value},
					{name: "a pointer", value: &tc.value},
					{name: "a struct field", value: &struct{ Value Number }{tc.value}},
					{name: "a list element", value: []Number{1, tc.value}},
					{name: "a map value", value: map[string]Number{"value": tc.value}},
					{name: "another type's MarshalJSON", value: numberHolder{Value: tc.value}},
				} {
					t.Run(holder.name, func(t *testing.T) {
						t.Parallel()
						_, err := json.Marshal(holder.value)
						assert.ErrorIs(t, err, ErrNonFiniteNumber, "Marshal should return the refusal")
					})
				}
				return
			}
			require.NoError(t, err, "MarshalJSON must not error")
			assert.Equal(t, tc.exp, string(data), "MarshalJSON should return the correct value")
			data, err = json.Marshal(&struct{ Value Number }{tc.value})
			require.NoError(t, err, "Marshal must not error")
			assert.Equal(t, `{"Value":`+tc.exp+`}`, string(data), "Marshal should write the value MarshalJSON returns")
		})
	}
}

// TestNumberFloat64 asserts Float64() returns a valid float64
func TestNumberFloat64(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 0.04200064, Number(0.04200064).Float64(), "Float64() should return the correct value")
}

// TestNumberDecimal asserts Decimal() returns a valid decimal.Decimal
func TestNumberDecimal(t *testing.T) {
	t.Parallel()
	assert.Equal(t, decimal.MustFromFloat(0.04200064), Number(0.04200064).Decimal(), "Decimal() should return the correct value")
}

// TestNumberInt64 asserts Int64() returns a valid truncated int64
func TestNumberInt64(t *testing.T) {
	t.Parallel()
	assert.Equal(t, int64(42), Number(42.00000064).Int64(), "Int64() should return the correct truncated value")
	assert.Equal(t, int64(43), Number(43.99999964).Int64(), "Int64() should not round the number")
}

// BenchmarkNumberUnmarshalJSON provides a barebones benchmark of Unmarshaling a string value
func BenchmarkNumberUnmarshalJSON(b *testing.B) {
	var n Number
	for b.Loop() {
		_ = n.UnmarshalJSON([]byte(`"0.04200074"`))
	}
}

// BenchmarkNumberMarshalJSON provides a barebones benchmark of Marshaling a string value
func BenchmarkNumberMarshalJSON(b *testing.B) {
	for b.Loop() {
		_, _ = Number(1337.1337).MarshalJSON()
	}
}
