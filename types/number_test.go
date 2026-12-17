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
