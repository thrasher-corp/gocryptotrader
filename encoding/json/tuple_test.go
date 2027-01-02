package json

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	errBooleanValue    = errors.New("invalid boolean value")
	errTimestampFormat = errors.New("invalid timestamp format")
	errStopWalk        = errors.New("stop walking")
)

// boolean mirrors types.Boolean, which cannot be imported here without a cycle, so that 1 decodes by its method where a
// bool field would refuse it
type boolean bool

func (b *boolean) UnmarshalJSON(data []byte) error {
	switch string(data) {
	case "1", `"1"`, "true", `"true"`:
		*b = true
	case "0", `"0"`, "false", `"false"`:
		*b = false
	default:
		return errBooleanValue
	}
	return nil
}

// millisecondTime mirrors types.Time for the millisecond timestamps exchanges send, as types cannot be imported here
// without a cycle; 0 leaves it as it is
type millisecondTime time.Time

func (m *millisecondTime) UnmarshalJSON(data []byte) error {
	digits := bytes.Trim(data, `"`)
	if len(digits) == 0 || string(digits) == "0" {
		return nil
	}
	ms, err := strconv.ParseInt(string(digits), 10, 64)
	if err != nil || len(digits) != 13 {
		return fmt.Errorf("%w: %s", errTimestampFormat, data)
	}
	*m = millisecondTime(time.UnixMilli(ms))
	return nil
}

// upperCode is a code its method upper-cases, where a string field would keep it as sent
type upperCode string

func (c *upperCode) UnmarshalJSON(data []byte) error {
	var s string
	if err := Unmarshal(data, &s); err != nil {
		return err
	}
	*c = upperCode(strings.ToUpper(s))
	return nil
}

// tupleProbe has a field of every kind the tuple decoder handles, with position 15 left untagged
type tupleProbe struct {
	Float    float64           `tuple:"0"`
	Int      int64             `tuple:"1"`
	Uint     uint64            `tuple:"2"`
	Text     string            `tuple:"3"`
	Flag     bool              `tuple:"4"`
	Time     millisecondTime   `tuple:"5"`
	Boolean  boolean           `tuple:"6"`
	Raw      RawMessage        `tuple:"7"`
	Level    tupleProbeLevel   `tuple:"8"`
	Levels   []tupleProbeLevel `tuple:"9"`
	Number   number            `tuple:"10"`
	Code     upperCode         `tuple:"11"`
	Optional *float64          `tuple:"12"`
	Strings  []string          `tuple:"13"`
	Small    int               `tuple:"14"`
	Last     string            `tuple:"16"`
}

func (p *tupleProbe) UnmarshalJSON(data []byte) error { return UnmarshalTuple(data, p) }

type tupleProbeLevel struct {
	Price  float64 `tuple:"0"`
	Amount float64 `tuple:"2"`
}

func (l *tupleProbeLevel) UnmarshalJSON(data []byte) error { return UnmarshalTuple(data, l) }

// tupleProbeKeyed is a level prefixed with its symbol
type tupleProbeKeyed struct {
	Symbol string          `tuple:"0"`
	Level  tupleProbeLevel `tuple:"1,inline"`
}

func (k *tupleProbeKeyed) UnmarshalJSON(data []byte) error { return UnmarshalTuple(data, k) }

// tupleProbeLevels is a named slice type decoding one level as a list of it, by its own method
type tupleProbeLevels []tupleProbeLevel

func (l *tupleProbeLevels) UnmarshalJSON(data []byte) error {
	var level tupleProbeLevel
	if err := level.UnmarshalJSON(data); err != nil {
		return err
	}
	*l = tupleProbeLevels{level}
	return nil
}

type tupleNamedSlice struct {
	Levels tupleProbeLevels `tuple:"0"`
}

func (n *tupleNamedSlice) UnmarshalJSON(data []byte) error { return UnmarshalTuple(data, n) }

// tupleNested is a record holding records of its own type
type tupleNested struct {
	Value    float64       `tuple:"0"`
	Children []tupleNested `tuple:"1"`
}

func (n *tupleNested) UnmarshalJSON(data []byte) error { return UnmarshalTuple(data, n) }

// tupleConcurrent is decoded only by TestUnmarshalTuple's concurrent first use, so its plan is built there
type tupleConcurrent struct {
	ID     uint64            `tuple:"0"`
	Levels []tupleProbeLevel `tuple:"1"`
}

func (c *tupleConcurrent) UnmarshalJSON(data []byte) error { return UnmarshalTuple(data, c) }

// tupleOutOfOrder declares its fields out of position order
type tupleOutOfOrder struct {
	Last  string  `tuple:"2"`
	First float64 `tuple:"0"`
}

func (o *tupleOutOfOrder) UnmarshalJSON(data []byte) error { return UnmarshalTuple(data, o) }

// TupleExportedLevel is exported, so a struct embedding it has an exported field, refused for being embedded rather
// than for being unexported
type TupleExportedLevel struct {
	Price float64 `tuple:"0"`
}

func (l *TupleExportedLevel) UnmarshalJSON(data []byte) error { return UnmarshalTuple(data, l) }

type (
	tupleSharedPosition struct {
		A int64 `tuple:"1"`
		B int64 `tuple:"1"`
	}
	tupleSharedPositionApart struct {
		A int64 `tuple:"1"`
		B int64 `tuple:"0"`
		C int64 `tuple:"1"`
	}
	tupleBadPosition struct {
		A int64 `tuple:"first"`
	}
	tupleNegativePosition struct {
		A int64 `tuple:"-1"`
	}
	tupleUnexported struct {
		a int64 `tuple:"0"`
	}
	tupleUnknownOption struct {
		A int64 `tuple:"0,omitempty"`
	}
	tupleEmbeddedInline struct {
		tupleProbeLevel `tuple:"1,inline"`
	}
	tupleEmbeddedExportedInline struct {
		TupleExportedLevel `tuple:"1,inline"`
	}
	tupleScalarInline struct {
		A int64 `tuple:"1,inline"`
	}
	// tupleInlineBadPosition has a valid field of its own, so it is refused for its inline struct's tag rather than for
	// having no tagged fields
	tupleInlineBadPosition struct {
		A     int64            `tuple:"0"`
		Inner tupleBadPosition `tuple:"1,inline"`
	}
	tupleUntagged struct {
		A int64
	}
	tupleNoMethod struct {
		A int64 `tuple:"0"`
	}
	tupleNestsNoMethod struct {
		Nested tupleNoMethod `tuple:"0"`
	}
	tupleSharedPositionMethod struct {
		A int64 `tuple:"1"`
		B int64 `tuple:"1"`
	}
	tupleNestsSharedPosition struct {
		Nested tupleSharedPositionMethod `tuple:"0"`
	}
	tupleNestsSharedPositions struct {
		Nested []tupleSharedPosition `tuple:"0"`
	}
)

func (s *tupleSharedPositionMethod) UnmarshalJSON(data []byte) error { return UnmarshalTuple(data, s) }

// tuplePlanned and tuplePlannedLevel are planned only by TestTuplePlanOf, so their plans are built there
type (
	tuplePlanned struct {
		Symbol string              `tuple:"0"`
		Levels []tuplePlannedLevel `tuple:"1"`
	}
	tuplePlannedLevel struct {
		Price float64 `tuple:"0"`
	}
)

// tupleSlot holds a field between two others, which a decoder writing outside its field changes
type tupleSlot[T any] struct {
	Before uint64
	Field  T
	After  uint64
}

func TestUnmarshalTuple(t *testing.T) {
	t.Parallel()

	t.Run("every kind, skipping untagged and appended elements", func(t *testing.T) {
		t.Parallel()
		var got tupleProbe
		require.NoError(t, Unmarshal([]byte(` [ 1.5, -2, 18446744073709551615, "a \"quoted\" é", true, 1700000000123, 1,
		{"a":[1,"]"]}, [10.5, 3, 0.25], [[1,null,2], null, [3]], "4.5", "ust", 6.5, ["x","y"], 7, {"skipped":true},
		"last", "appended", [1,2] ] `), &got), "Unmarshal must not error")
		optional := 6.5
		assert.Equal(t, tupleProbe{
			Float:    1.5,
			Int:      -2,
			Uint:     math.MaxUint64,
			Text:     `a "quoted" é`,
			Flag:     true,
			Time:     millisecondTime(time.UnixMilli(1700000000123)),
			Boolean:  true,
			Raw:      RawMessage(`{"a":[1,"]"]}`),
			Level:    tupleProbeLevel{Price: 10.5, Amount: 0.25},
			Levels:   []tupleProbeLevel{{Price: 1, Amount: 2}, {}, {Price: 3}},
			Number:   4.5,
			Code:     "UST",
			Optional: &optional,
			Strings:  []string{"x", "y"},
			Small:    7,
			Last:     "last",
		}, got, "Unmarshal should decode every kind, skipping untagged and appended elements")
	})

	t.Run("null elements leave fields unset", func(t *testing.T) {
		t.Parallel()
		got := tupleProbe{Float: 9, Text: "kept"}
		require.NoError(t, Unmarshal([]byte(`[null,null,null,null,null,null,null,null,null,null,null,null,null]`), &got), "Unmarshal must not error for null elements")
		assert.Equal(t, tupleProbe{Float: 9, Text: "kept"}, got, "Null elements should leave their fields unset")
	})

	t.Run("null elements decoded into again set pointers and slices to nil", func(t *testing.T) {
		t.Parallel()
		// As Unmarshal does, null sets a pointer or slice decoded into again to nil, and leaves anything else as it is
		optional := 6.5
		reused := tupleProbe{Float: 9, Raw: RawMessage(`{}`), Level: tupleProbeLevel{Price: 2}, Levels: []tupleProbeLevel{{Price: 1}}, Optional: &optional, Strings: []string{"x"}}
		require.NoError(t, Unmarshal([]byte(`[null,null,null,null,null,null,null,null,null,null,null,null,null,null]`), &reused), "Unmarshal must not error for null elements decoded into again")
		assert.Equal(t, tupleProbe{Float: 9, Level: tupleProbeLevel{Price: 2}}, reused, "Null elements should set pointers and slices to nil, leaving other fields as they were")
	})

	for _, data := range []string{`[1.5]`, `[1.5 ]`} {
		t.Run("short array "+data, func(t *testing.T) {
			t.Parallel()
			var short tupleProbe
			require.NoErrorf(t, Unmarshal([]byte(data), &short), "Unmarshal must not error for short array %s", data)
			assert.Equalf(t, tupleProbe{Float: 1.5}, short, "A short array %s should set only its elements' fields", data)
		})
	}

	t.Run("empty array", func(t *testing.T) {
		t.Parallel()
		var empty tupleProbe
		require.NoError(t, UnmarshalTuple([]byte(`[ ]`), &empty), "UnmarshalTuple must not error for an empty array")
		assert.Zero(t, empty, "An empty array should set no field")
	})

	t.Run("null tuple", func(t *testing.T) {
		t.Parallel()
		unchanged := tupleProbe{Text: "kept"}
		require.NoError(t, UnmarshalTuple([]byte(` null `), &unchanged), "UnmarshalTuple must not error for null")
		assert.Equal(t, tupleProbe{Text: "kept"}, unchanged, "A null tuple should leave the struct unset")
	})

	t.Run("inline levels", func(t *testing.T) {
		t.Parallel()
		var keyed []tupleProbeKeyed
		require.NoError(t, Unmarshal([]byte(`[["tBTCUSD",1,2,3],["fUSD",4]]`), &keyed), "Unmarshal must not error for inline levels")
		assert.Equal(t, []tupleProbeKeyed{{Symbol: "tBTCUSD", Level: tupleProbeLevel{Price: 1, Amount: 3}}, {Symbol: "fUSD", Level: tupleProbeLevel{Price: 4}}}, keyed, "Inline levels should decode from the position after their symbol")
	})

	t.Run("quoted numbers", func(t *testing.T) {
		t.Parallel()
		var quoted tupleProbe
		require.NoError(t, UnmarshalTuple([]byte(`["1.5","-2","3"]`), &quoted), "UnmarshalTuple must not error for quoted numbers")
		assert.Equal(t, tupleProbe{Float: 1.5, Int: -2, Uint: 3}, quoted, "Quoted numbers should decode as numbers")
	})

	t.Run("empty strings leave numbers unset", func(t *testing.T) {
		t.Parallel()
		blank := tupleProbe{Float: 9, Int: 9, Uint: 9}
		require.NoError(t, UnmarshalTuple([]byte(`["","",""]`), &blank), "UnmarshalTuple must not error for empty strings")
		assert.Equal(t, tupleProbe{Float: 9, Int: 9, Uint: 9}, blank, "Empty strings should leave number fields unset")
	})

	t.Run("reused slice", func(t *testing.T) {
		t.Parallel()
		reusedSlice := tupleProbe{Levels: make([]tupleProbeLevel, 2, 4)}
		reusedSlice.Levels[0] = tupleProbeLevel{Price: 8, Amount: 8}
		require.NoError(t, UnmarshalTuple([]byte(`[0,0,0,"",false,0,0,null,null,[[1,null]]]`), &reusedSlice), "UnmarshalTuple must not error into a reused slice")
		assert.Equal(t, []tupleProbeLevel{{Price: 1}}, reusedSlice.Levels, "A reused slice's elements should not keep earlier values")
	})

	t.Run("empty array empties a reused slice", func(t *testing.T) {
		t.Parallel()
		reused := tupleProbe{Levels: []tupleProbeLevel{{Price: 8}, {Price: 9}}}
		require.NoError(t, UnmarshalTuple([]byte(`[0,0,0,"",false,0,0,null,null,[]]`), &reused), "UnmarshalTuple must not error for an empty array into a reused slice")
		assert.Empty(t, reused.Levels, "An empty array should leave a reused slice empty")
	})

	for data, want := range map[string]boolean{`1`: true, `0`: false, `"1"`: true, `true`: true, `false`: false} {
		t.Run("boolean "+data+" decodes by its method", func(t *testing.T) {
			t.Parallel()
			got := tupleProbe{Boolean: !want}
			require.NoErrorf(t, UnmarshalTuple([]byte(`[0,0,0,"",false,0,`+data+`]`), &got), "UnmarshalTuple must decode boolean %s", data)
			assert.Equalf(t, want, got.Boolean, "UnmarshalTuple should decode boolean %s as its method does", data)
		})
	}

	for _, data := range []string{`1700000000123`, `"1700000000123"`} {
		t.Run("timestamp "+data+" decodes by its method", func(t *testing.T) {
			t.Parallel()
			var want millisecondTime
			require.NoErrorf(t, want.UnmarshalJSON([]byte(data)), "millisecondTime must decode %s", data)
			var got tupleProbe
			require.NoErrorf(t, UnmarshalTuple([]byte(`[0,0,0,"",false,`+data+`]`), &got), "UnmarshalTuple must decode timestamp %s", data)
			assert.Truef(t, time.Time(want).Equal(time.Time(got.Time)), "UnmarshalTuple should decode timestamp %s as its method does", data)
		})
	}

	t.Run("false clears a flag decoded into again", func(t *testing.T) {
		t.Parallel()
		reused := tupleProbe{Flag: true}
		require.NoError(t, UnmarshalTuple([]byte(`[0,0,0,"",false]`), &reused), "UnmarshalTuple must not error for false")
		assert.False(t, reused.Flag, "false should clear a flag decoded into again")
	})

	t.Run("fields declared out of position order", func(t *testing.T) {
		t.Parallel()
		var got tupleOutOfOrder
		require.NoError(t, UnmarshalTuple([]byte(`[1.5,null,"last"]`), &got), "UnmarshalTuple must not error for fields declared out of position order")
		assert.Equal(t, tupleOutOfOrder{Last: "last", First: 1.5}, got, "Fields declared out of position order should decode at their positions")
	})

	t.Run("named slice type decodes by its own method", func(t *testing.T) {
		t.Parallel()
		var got tupleNamedSlice
		require.NoError(t, Unmarshal([]byte(`[[1,0,2]]`), &got), "Unmarshal must not error for a named slice type")
		assert.Equal(t, tupleNamedSlice{Levels: tupleProbeLevels{{Price: 1, Amount: 2}}}, got, "A named slice type should decode by its own method rather than as a slice of tuples")
	})

	t.Run("concurrent first use", func(t *testing.T) {
		t.Parallel()
		var wg sync.WaitGroup
		results := make([]tupleConcurrent, 32)
		errs := make([]error, len(results))
		for i := range results {
			wg.Go(func() {
				errs[i] = Unmarshal([]byte(`[`+strconv.Itoa(i)+`,[[1,0,2]]]`), &results[i])
			})
		}
		wg.Wait()
		for i := range results {
			require.NoErrorf(t, errs[i], "Unmarshal must not error in goroutine %d", i)
			assert.Equalf(t, tupleConcurrent{ID: uint64(i), Levels: []tupleProbeLevel{{Price: 1, Amount: 2}}}, results[i], "Goroutine %d should decode its tuple", i)
		}
	})

	for _, tc := range []struct {
		name, data, field string
		err               error
	}{
		{name: "object", data: `{"a":1}`, err: ErrTupleNotArray},
		{name: "string", data: `"text"`, err: ErrTupleNotArray},
		{name: "empty input", data: ``, err: ErrTupleNotArray},
		{name: "unterminated after a comma", data: `[1.5,`, err: ErrMalformedTuple},
		{name: "unterminated", data: `[1.5`, err: ErrMalformedTuple},
		{name: "missing comma", data: `[1.5 2]`, err: ErrMalformedTuple},
		{name: "trailing comma after the last field", data: `[1.5,-2,3,"a",true,0,1,null,null,null,"4.5","ust",null,null,7,null,"last",]`, err: ErrMalformedTuple},
		{name: "trailing comma", data: `[1.5,]`, err: ErrMalformedTuple},
		{name: "closed by a brace", data: `[1.5,}`, err: ErrMalformedTuple},
		{name: "float from text", data: `["x"]`, field: "Float at position 0", err: ErrTupleElementType},
		{name: "float from NaN", data: `["NaN"]`, field: "Float at position 0", err: ErrTupleElementType},
		{name: "float out of range", data: `["1e400"]`, field: "Float at position 0", err: ErrTupleElementType},
		{name: "float from an escaped string", data: `["1\u0035"]`, field: "Float at position 0", err: ErrTupleElementType},
		{name: "float from a boolean", data: `[true]`, field: "Float at position 0", err: ErrTupleElementType},
		{name: "integer from a fraction", data: `[1,1.5]`, field: "Int at position 1", err: ErrTupleElementType},
		{name: "integer from a quoted fraction", data: `[1,"2.5"]`, field: "Int at position 1", err: ErrTupleElementType},
		{name: "integer from a boolean", data: `[1,true]`, field: "Int at position 1", err: ErrTupleElementType},
		{name: "unsigned integer from a negative", data: `[1,2,-3]`, field: "Uint at position 2", err: ErrTupleElementType},
		{name: "unsigned integer from a quoted negative", data: `[1,2,"-3"]`, field: "Uint at position 2", err: ErrTupleElementType},
		{name: "unsigned integer overflow", data: `[1,2,18446744073709551616]`, field: "Uint at position 2", err: ErrTupleElementType},
		{name: "unsigned integer from a boolean", data: `[1,2,true]`, field: "Uint at position 2", err: ErrTupleElementType},
		{name: "string with a bad escape", data: `[1,2,3,"\x"]`, field: "Text at position 3", err: ErrTupleElementType},
		{name: "malformed slice of tuples", data: `[1,2,3,"a",true,0,1,null,null,[x]]`, field: "Levels at position 9", err: ErrMalformedTuple},
		{name: "string from a number", data: `[1,2,3,4]`, field: "Text at position 3", err: ErrTupleElementType},
		{name: "bool from a number", data: `[1,2,3,"a",1]`, field: "Flag at position 4", err: ErrTupleElementType},
		{name: "field decoded by its method", data: `[1,2,3,"a",true,123]`, field: "Time at position 5", err: errTimestampFormat},
		{name: "nested tuple that is not an array", data: `[1,2,3,"a",true,0,1,null,{}]`, field: "Level at position 8", err: ErrTupleNotArray},
		{name: "slice of tuples that is not an array", data: `[1,2,3,"a",true,0,1,null,null,{}]`, field: "Levels at position 9", err: ErrTupleElementType},
		{name: "slice of tuples with a malformed element", data: `[1,2,3,"a",true,0,1,null,null,[[1],["x"]]]`, field: "Levels at position 9: element 1: json.tupleProbeLevel.Price at position 0", err: ErrTupleElementType},
	} {
		t.Run("error for "+tc.name, func(t *testing.T) {
			t.Parallel()
			var got tupleProbe
			err := UnmarshalTuple([]byte(tc.data), &got)
			assert.ErrorIsf(t, err, tc.err, "UnmarshalTuple should return the expected error for %s", tc.data)
			if tc.field != "" {
				assert.ErrorContainsf(t, err, "json.tupleProbe."+tc.field, "UnmarshalTuple should name the field for %s", tc.data)
			}
		})
	}

	data := []byte(`[1,2]`)
	for _, tc := range []struct {
		name   string
		decode func() error
	}{
		{name: "shared position", decode: func() error { return UnmarshalTuple(data, &tupleSharedPosition{}) }},
		{name: "bad position", decode: func() error { return UnmarshalTuple(data, &tupleBadPosition{}) }},
		{name: "negative position", decode: func() error { return UnmarshalTuple(data, &tupleNegativePosition{}) }},
		{name: "unexported field", decode: func() error { return UnmarshalTuple(data, &tupleUnexported{}) }},
		{name: "unknown option", decode: func() error { return UnmarshalTuple(data, &tupleUnknownOption{}) }},
		{name: "embedded inline", decode: func() error { return UnmarshalTuple(data, &tupleEmbeddedInline{}) }},
		{name: "embedded exported inline", decode: func() error { return UnmarshalTuple(data, &tupleEmbeddedExportedInline{}) }},
		{name: "scalar inline", decode: func() error { return UnmarshalTuple(data, &tupleScalarInline{}) }},
		{name: "inline struct with a bad position", decode: func() error { return UnmarshalTuple(data, &tupleInlineBadPosition{}) }},
		{name: "no tags", decode: func() error { return UnmarshalTuple(data, &tupleUntagged{}) }},
		{name: "not a struct", decode: func() error { return UnmarshalTuple(data, new(int64)) }},
		{name: "nested tuple without UnmarshalJSON", decode: func() error { return UnmarshalTuple(data, &tupleNestsNoMethod{}) }},
		{name: "nested tuple with a shared position", decode: func() error { return UnmarshalTuple(data, &tupleNestsSharedPosition{}) }},
		{name: "slice of tuples with a shared position", decode: func() error { return UnmarshalTuple(data, &tupleNestsSharedPositions{}) }},
	} {
		t.Run("invalid type with "+tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, tc.decode(), ErrInvalidTupleType, "A tuple type with %s should be refused", tc.name)
		})
	}
	_ = tupleUnexported{}.a
}

func TestMarshalTuple(t *testing.T) {
	t.Parallel()

	t.Run("round trip", func(t *testing.T) {
		t.Parallel()
		out, err := MarshalTuple(&tupleProbeKeyed{Symbol: "tBTCUSD", Level: tupleProbeLevel{Price: 1.5, Amount: -2}})
		require.NoError(t, err, "MarshalTuple must not error")
		assert.Equal(t, `["tBTCUSD",1.5,null,-2]`, string(out), "MarshalTuple should place each field at its position with null between")
		var got tupleProbeKeyed
		require.NoError(t, UnmarshalTuple(out, &got), "UnmarshalTuple must decode what MarshalTuple encodes")
		assert.Equal(t, tupleProbeKeyed{Symbol: "tBTCUSD", Level: tupleProbeLevel{Price: 1.5, Amount: -2}}, got, "A tuple should survive a round trip")
	})

	t.Run("a value JSON cannot hold", func(t *testing.T) {
		t.Parallel()
		_, err := MarshalTuple(&tupleProbeKeyed{Level: tupleProbeLevel{Price: math.NaN()}})
		assert.ErrorContains(t, err, "NaN", "MarshalTuple should return the error of a value it cannot encode")
	})

	t.Run("invalid type with no tags", func(t *testing.T) {
		t.Parallel()
		_, err := MarshalTuple(&tupleUntagged{})
		assert.ErrorIs(t, err, ErrInvalidTupleType, "MarshalTuple should refuse a type with no tags")
	})

	t.Run("invalid type that is not a struct", func(t *testing.T) {
		t.Parallel()
		_, err := MarshalTuple(new(string))
		assert.ErrorIs(t, err, ErrInvalidTupleType, "MarshalTuple should refuse a type that is not a struct")
	})
}

func TestFirstArrayElement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, data, exp string
		dataType        jsonparser.ValueType
	}{
		{name: "number", data: `[1,"hb",2]`, exp: `1`, dataType: jsonparser.Number},
		{name: "string after spaces", data: ` [ "error", 10020, "symbol: invalid"]`, exp: `error`, dataType: jsonparser.String},
		{name: "array", data: `[[1,2],3]`, exp: `[1,2]`, dataType: jsonparser.Array},
		{name: "null", data: `[null]`, exp: `null`, dataType: jsonparser.Null},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, dataType, err := FirstArrayElement([]byte(tc.data))
			require.NoErrorf(t, err, "FirstArrayElement must not error for %s", tc.data)
			assert.Equalf(t, tc.exp, string(got), "FirstArrayElement should return %s's first element", tc.data)
			assert.Equalf(t, tc.dataType, dataType, "FirstArrayElement should return the type of %s's first element", tc.data)
		})
	}
	for _, data := range []string{`{"a":1}`, `1`, ``, ` `} {
		t.Run("not an array "+strconv.Quote(data), func(t *testing.T) {
			t.Parallel()
			_, _, err := FirstArrayElement([]byte(data))
			assert.ErrorIsf(t, err, ErrTupleNotArray, "FirstArrayElement should refuse %q, which is not an array", data)
		})
	}
	for _, data := range []string{`[]`, `[ ]`, `[`, `[,1]`} {
		t.Run("no first element "+strconv.Quote(data), func(t *testing.T) {
			t.Parallel()
			_, _, err := FirstArrayElement([]byte(data))
			assert.ErrorIsf(t, err, ErrMalformedTuple, "FirstArrayElement should refuse %q, which has no first element", data)
		})
	}
}

func TestEachArrayElement(t *testing.T) {
	t.Parallel()

	type element struct {
		raw      string
		dataType jsonparser.ValueType
	}
	walk := func(data string) ([]element, error) {
		var got []element
		err := EachArrayElement([]byte(data), func(n int, raw []byte, dataType jsonparser.ValueType) error {
			if n != len(got) {
				return fmt.Errorf("element %d numbered %d", len(got), n)
			}
			got = append(got, element{raw: string(raw), dataType: dataType})
			return nil
		})
		return got, err
	}

	t.Run("each element as sent", func(t *testing.T) {
		t.Parallel()
		got, err := walk(` [ 1 , "a\"b" ,[2, 3], {"c":[4]}, null,true ] `)
		require.NoError(t, err, "EachArrayElement must not error")
		assert.Equal(t, []element{
			{raw: `1`, dataType: jsonparser.Number},
			{raw: `"a\"b"`, dataType: jsonparser.String},
			{raw: `[2, 3]`, dataType: jsonparser.Array},
			{raw: `{"c":[4]}`, dataType: jsonparser.Object},
			{raw: `null`, dataType: jsonparser.Null},
			{raw: `true`, dataType: jsonparser.Boolean},
		}, got, "EachArrayElement should call fn with each element as sent, in order")
	})

	for _, data := range []string{`[]`, ` [ ] `} {
		t.Run("empty array "+strconv.Quote(data), func(t *testing.T) {
			t.Parallel()
			got, err := walk(data)
			require.NoErrorf(t, err, "EachArrayElement must not error for %q", data)
			assert.Emptyf(t, got, "EachArrayElement should call fn for no element of %q", data)
		})
	}

	t.Run("stops at fn's error", func(t *testing.T) {
		t.Parallel()
		var calls int
		err := EachArrayElement([]byte(`[1,2,3]`), func(n int, _ []byte, _ jsonparser.ValueType) error {
			calls++
			if n == 1 {
				return errStopWalk
			}
			return nil
		})
		assert.ErrorIs(t, err, errStopWalk, "EachArrayElement should return fn's error")
		assert.Equal(t, 2, calls, "EachArrayElement should stop calling fn once it errors")
	})

	for _, data := range []string{`{"a":1}`, `1`, ``, ` `} {
		t.Run("not an array "+strconv.Quote(data), func(t *testing.T) {
			t.Parallel()
			_, err := walk(data)
			assert.ErrorIsf(t, err, ErrTupleNotArray, "EachArrayElement should refuse %q, which is not an array", data)
		})
	}

	for _, data := range []string{`[`, `[1,`, `[1`, `[1 2]`, `[1,]`, `[1,}`, `[,1]`} {
		t.Run("malformed "+strconv.Quote(data), func(t *testing.T) {
			t.Parallel()
			_, err := walk(data)
			assert.ErrorIsf(t, err, ErrMalformedTuple, "EachArrayElement should refuse %q, which is malformed", data)
		})
	}
}

func TestTuplePlanOf(t *testing.T) {
	t.Parallel()

	t.Run("a type's plan with the plan it nests", func(t *testing.T) {
		t.Parallel()
		planned, nested := reflect.TypeFor[tuplePlanned](), reflect.TypeFor[tuplePlannedLevel]()
		// Plans outlast a test, so one repeated by -count forgets them first
		tuplePlans.Delete(planned)
		tuplePlans.Delete(nested)
		p, err := tuplePlanOf(planned)
		require.NoError(t, err, "tuplePlanOf must not error")
		assert.Len(t, p.fields, 2, "tuplePlanOf should plan every tagged field")
		published, ok := tuplePlans.Load(planned)
		require.True(t, ok, "tuplePlanOf must publish the plan it builds")
		assert.Same(t, p, published, "tuplePlanOf should publish the plan it returns")
		_, ok = tuplePlans.Load(nested)
		assert.True(t, ok, "tuplePlanOf should publish the plan of a type nested in the one asked for")
		again, err := tuplePlanOf(planned)
		require.NoError(t, err, "tuplePlanOf must not error for a published plan")
		assert.Same(t, p, again, "tuplePlanOf should return a published plan rather than build another")
	})

	t.Run("a type it refuses", func(t *testing.T) {
		t.Parallel()
		refused := reflect.TypeFor[tupleNestsSharedPosition]()
		p, err := tuplePlanOf(refused)
		assert.ErrorIs(t, err, ErrInvalidTupleType, "tuplePlanOf should return the error building a plan")
		assert.Nil(t, p, "tuplePlanOf should return no plan it could not complete")
		_, ok := tuplePlans.Load(refused)
		assert.False(t, ok, "tuplePlanOf should publish no plan it could not complete")
	})
}

func TestLoadTuplePlan(t *testing.T) {
	t.Parallel()
	type loaded struct {
		Price float64 `tuple:"0"`
	}
	typ := reflect.TypeFor[loaded]()
	// Plans outlast a test, so one repeated by -count forgets this first
	tuplePlans.Delete(typ)
	p, ok := loadTuplePlan(typ)
	assert.False(t, ok, "loadTuplePlan should find no plan before one is published")
	assert.Nil(t, p, "loadTuplePlan should return no plan before one is published")
	published := &tuplePlan{name: "loaded"}
	tuplePlans.Store(typ, published)
	p, ok = loadTuplePlan(typ)
	assert.True(t, ok, "loadTuplePlan should find a published plan")
	assert.Same(t, published, p, "loadTuplePlan should return the published plan")
}

func TestBuildTuplePlan(t *testing.T) {
	t.Parallel()

	t.Run("a type nesting itself", func(t *testing.T) {
		t.Parallel()
		nested, err := buildTuplePlan(reflect.TypeFor[tupleNested](), make(map[reflect.Type]*tuplePlan))
		require.NoError(t, err, "buildTuplePlan must not error for a type nesting itself")
		require.Len(t, nested.fields, 2, "buildTuplePlan must plan both of a type nesting itself's fields")
		var tree tupleNested
		require.NoError(t, Unmarshal([]byte(`[1,[[2,[]],[3,null]]]`), &tree), "Unmarshal must not error for a type nesting itself")
		assert.Equal(t, tupleNested{Value: 1, Children: []tupleNested{{Value: 2}, {Value: 3}}}, tree, "A type nesting itself should decode through its own plan")
	})

	t.Run("fields in position order", func(t *testing.T) {
		t.Parallel()
		p, err := buildTuplePlan(reflect.TypeFor[tupleProbe](), make(map[reflect.Type]*tuplePlan))
		require.NoError(t, err, "buildTuplePlan must not error")
		positions := make([]int, len(p.fields))
		nilable := make(map[string]bool, len(p.fields))
		for i := range p.fields {
			positions[i] = p.fields[i].position
			nilable[strings.TrimPrefix(p.fields[i].name, "json.tupleProbe.")] = p.fields[i].nilable
		}
		assert.Equal(t, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 16}, positions, "buildTuplePlan should order the fields by position")
		assert.Equal(t, map[string]bool{
			"Float": false, "Int": false, "Uint": false, "Text": false, "Flag": false, "Time": false, "Boolean": false, "Raw": true, "Level": false,
			"Levels": true, "Number": false, "Code": false, "Optional": true, "Strings": true, "Small": false, "Last": false,
		}, nilable, "buildTuplePlan should mark the pointer and slice fields, which null sets to nil")
		assert.Equal(t, "json.tupleProbe", p.name, "buildTuplePlan should name the plan by its type, for its errors")
	})

	t.Run("every kind of field null sets to nil", func(t *testing.T) {
		t.Parallel()
		type kinds struct {
			Pointer   *float64          `tuple:"0"`
			Slice     []string          `tuple:"1"`
			Map       map[string]string `tuple:"2"`
			Interface any               `tuple:"3"`
			Text      string            `tuple:"4"`
		}
		p, err := buildTuplePlan(reflect.TypeFor[kinds](), make(map[reflect.Type]*tuplePlan))
		require.NoError(t, err, "buildTuplePlan must not error")
		nilable := make([]bool, len(p.fields))
		for i := range p.fields {
			nilable[i] = p.fields[i].nilable
		}
		assert.Equal(t, []bool{true, true, true, true, false}, nilable, "buildTuplePlan should mark a pointer, slice, map and interface, but not a string")
	})

	t.Run("a type already planned", func(t *testing.T) {
		t.Parallel()
		published, err := tuplePlanOf(reflect.TypeFor[tupleProbeLevel]())
		require.NoError(t, err, "tuplePlanOf must not error")
		building := make(map[reflect.Type]*tuplePlan)
		p, err := buildTuplePlan(reflect.TypeFor[tupleProbeLevel](), building)
		require.NoError(t, err, "buildTuplePlan must not error for a type already planned")
		assert.Same(t, published, p, "buildTuplePlan should return a published plan as it is")
		assert.Empty(t, building, "buildTuplePlan should not build a published plan again")
	})

	for name, typ := range map[string]reflect.Type{
		"a shared position":                    reflect.TypeFor[tupleSharedPosition](),
		"a position shared around another":     reflect.TypeFor[tupleSharedPositionApart](),
		"no tags":                              reflect.TypeFor[tupleUntagged](),
		"no struct":                            reflect.TypeFor[int64](),
		"a nested tuple without UnmarshalJSON": reflect.TypeFor[tupleNestsNoMethod](),
	} {
		t.Run("refuses a type with "+name, func(t *testing.T) {
			t.Parallel()
			_, err := buildTuplePlan(typ, make(map[reflect.Type]*tuplePlan))
			assert.ErrorIsf(t, err, ErrInvalidTupleType, "buildTuplePlan should refuse a type with %s", name)
		})
	}
}

func TestTuplePlanAddFields(t *testing.T) {
	t.Parallel()

	t.Run("tagged and inline fields", func(t *testing.T) {
		t.Parallel()
		type keyed struct {
			Untagged int64
			Symbol   string          `tuple:"0"`
			Level    tupleProbeLevel `tuple:"1,inline"`
			Last     string          `tuple:"4"`
		}
		p := new(tuplePlan)
		// The index has room for more, which each field's path must not share
		index := append(make([]int, 0, 4), 7)
		require.NoError(t, p.addFields(reflect.TypeFor[keyed](), index, 10, 100), "addFields must not error")
		levelOffset := 100 + unsafe.Offsetof(keyed{}.Level)
		assert.Equal(t, []tupleField{
			{name: "json.keyed.Symbol", position: 10, index: []int{7, 1}, typ: reflect.TypeFor[string](), offset: 100 + unsafe.Offsetof(keyed{}.Symbol)},
			{name: "json.tupleProbeLevel.Price", position: 11, index: []int{7, 2, 0}, typ: reflect.TypeFor[float64](), offset: levelOffset},
			{name: "json.tupleProbeLevel.Amount", position: 13, index: []int{7, 2, 1}, typ: reflect.TypeFor[float64](), offset: levelOffset + unsafe.Offsetof(tupleProbeLevel{}.Amount)},
			{name: "json.keyed.Last", position: 14, index: []int{7, 3}, typ: reflect.TypeFor[string](), offset: 100 + unsafe.Offsetof(keyed{}.Last)},
		}, p.fields, "addFields should add each tagged field, an inline struct's included, from the position, index and offset it starts at")
	})

	t.Run("no tagged fields", func(t *testing.T) {
		t.Parallel()
		p := new(tuplePlan)
		require.NoError(t, p.addFields(reflect.TypeFor[tupleUntagged](), nil, 0, 0), "addFields must not error for a type without tags")
		assert.Empty(t, p.fields, "addFields should skip untagged fields")
	})

	for name, typ := range map[string]reflect.Type{
		"a position that is not a number":      reflect.TypeFor[tupleBadPosition](),
		"a negative position":                  reflect.TypeFor[tupleNegativePosition](),
		"an unexported field":                  reflect.TypeFor[tupleUnexported](),
		"an unknown option":                    reflect.TypeFor[tupleUnknownOption](),
		"an unexported embedded inline struct": reflect.TypeFor[tupleEmbeddedInline](),
		"an exported embedded inline struct":   reflect.TypeFor[tupleEmbeddedExportedInline](),
		"an inline number":                     reflect.TypeFor[tupleScalarInline](),
		"an inline struct it refuses":          reflect.TypeFor[tupleInlineBadPosition](),
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, new(tuplePlan).addFields(typ, nil, 0, 0), ErrInvalidTupleType, "addFields should refuse %s", name)
		})
	}
}

func TestHasTupleTags(t *testing.T) {
	t.Parallel()
	type lastTagged struct {
		Untagged int64
		Tagged   int64 `tuple:"0"`
	}
	type emptyTag struct {
		A int64 `tuple:""`
	}
	type otherTag struct {
		A int64 `json:"tuple"`
	}
	for name, tc := range map[string]struct {
		typ reflect.Type
		exp bool
	}{
		"every field tagged":       {typ: reflect.TypeFor[tupleProbeLevel](), exp: true},
		"only the last tagged":     {typ: reflect.TypeFor[lastTagged](), exp: true},
		"an empty tag":             {typ: reflect.TypeFor[emptyTag](), exp: true},
		"no field tagged":          {typ: reflect.TypeFor[tupleUntagged]()},
		"a field tagged otherwise": {typ: reflect.TypeFor[otherTag]()},
		"no fields":                {typ: reflect.TypeFor[struct{}]()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, hasTupleTags(tc.typ), "hasTupleTags should report %t for a struct with %s", tc.exp, name)
		})
	}
}

// testElementDecoder decodes an element into a field holding initial, requiring the field to hold exp and the fields
// around it to be left as they were
func testElementDecoder[T any](t *testing.T, name, data string, initial, exp T) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		slot := tupleSlot[T]{Before: math.MaxUint64, Field: initial, After: math.MaxUint64}
		decode, err := newElementDecoder(reflect.TypeFor[T](), unsafe.Offsetof(slot.Field), make(map[reflect.Type]*tuplePlan))
		require.NoError(t, err, "newElementDecoder must not error")
		value, dataType, _, err := jsonparser.Get([]byte(data))
		require.NoErrorf(t, err, "Get must read %s", data)
		require.NoErrorf(t, decode(unsafe.Pointer(&slot), value, []byte(data), dataType), "the decoder must not error for %s", data)
		assert.Equalf(t, tupleSlot[T]{Before: math.MaxUint64, Field: exp, After: math.MaxUint64}, slot, "the decoder should write %s to its field alone", data)
	})
}

func TestNewElementDecoder(t *testing.T) {
	t.Parallel()
	testElementDecoder(t, "raw message", `{"a":1}`, RawMessage(nil), RawMessage(`{"a":1}`))
	testElementDecoder(t, "raw message of a string", `"BTC"`, RawMessage(nil), RawMessage(`"BTC"`))
	testElementDecoder(t, "tuple", `[1,2,3]`, tupleProbeLevel{}, tupleProbeLevel{Price: 1, Amount: 3})
	testElementDecoder(t, "slice of tuples", `[[1,2,3],[4]]`, []tupleProbeLevel(nil), []tupleProbeLevel{{Price: 1, Amount: 3}, {Price: 4}})
	testElementDecoder(t, "type with its own method", `"usd"`, upperCode(""), upperCode("USD"))
	testElementDecoder(t, "slice of tuples with its own method", `[1,2,3]`, tupleProbeLevels(nil), tupleProbeLevels{{Price: 1, Amount: 3}})
	testElementDecoder(t, "float64", `-1.5e3`, 0, -1500.0)
	testElementDecoder(t, "float64 a float32 cannot hold", `1234567.1234567892`, 0, 1234567.1234567892)
	testElementDecoder(t, "quoted float64", `"0.25"`, 0, 0.25)
	testElementDecoder(t, "empty float64", `""`, 7.5, 7.5)
	testElementDecoder(t, "int64", `-9223372036854775808`, int64(0), math.MinInt64)
	testElementDecoder(t, "int64 a float64 cannot hold", `9223372036854775807`, int64(0), math.MaxInt64)
	testElementDecoder(t, "quoted int64", `"-5"`, int64(0), -5)
	testElementDecoder(t, "empty int64", `""`, int64(7), 7)
	testElementDecoder(t, "uint64", `18446744073709551615`, uint64(0), math.MaxUint64)
	testElementDecoder(t, "quoted uint64", `"5"`, uint64(0), 5)
	testElementDecoder(t, "empty uint64", `""`, uint64(7), 7)
	testElementDecoder(t, "string", `"tBTCUSD"`, "", "tBTCUSD")
	testElementDecoder(t, "escaped string", `"a\"\u0062"`, "", `a"b`)
	testElementDecoder(t, "true", `true`, false, true)
	testElementDecoder(t, "false", `false`, true, false)
	testElementDecoder(t, "int", `-3`, 0, -3)
	testElementDecoder(t, "slice of strings", `["a","b"]`, []string(nil), []string{"a", "b"})
	testElementDecoder(t, "struct without tuple tags", `{"A":1}`, tupleUntagged{}, tupleUntagged{A: 1})
	testElementDecoder(t, "slice of structs without tuple tags", `[{"A":1},{"A":2}]`, []tupleUntagged(nil), []tupleUntagged{{A: 1}, {A: 2}})

	t.Run("raw message keeps its own copy", func(t *testing.T) {
		t.Parallel()
		decode, err := newElementDecoder(rawMessageType, 0, make(map[reflect.Type]*tuplePlan))
		require.NoError(t, err, "newElementDecoder must not error")
		data := []byte(`{"a":1}`)
		var got RawMessage
		require.NoError(t, decode(unsafe.Pointer(&got), data, data, jsonparser.Object), "the decoder must not error")
		clear(data)
		assert.Equal(t, `{"a":1}`, string(got), "the decoder should not keep the element's own bytes, which a caller may reuse")
	})
	t.Run("string keeps its own copy", func(t *testing.T) {
		t.Parallel()
		decode, err := newElementDecoder(reflect.TypeFor[string](), 0, make(map[reflect.Type]*tuplePlan))
		require.NoError(t, err, "newElementDecoder must not error")
		data := []byte("BTC")
		var got string
		require.NoError(t, decode(unsafe.Pointer(&got), data, data, jsonparser.String), "the decoder must not error")
		clear(data)
		assert.Equal(t, "BTC", got, "the decoder should not keep the element's own bytes, which a caller may reuse")
	})

	t.Run("refuses text for an int", func(t *testing.T) {
		t.Parallel()
		decode, err := newElementDecoder(reflect.TypeFor[int](), 0, make(map[reflect.Type]*tuplePlan))
		require.NoError(t, err, "newElementDecoder must not error")
		held := 7
		// Unmarshal decodes an int, so the error is the JSON implementation's
		require.Error(t, decode(unsafe.Pointer(&held), []byte(`x`), []byte(`"x"`), jsonparser.String), "the decoder must refuse text for an int")
		assert.Equal(t, 7, held, "the decoder should leave its field as it was on refusing text for an int")
	})

	for name, tc := range map[string]struct {
		// held is what the field, which has its type, holds before
		held any
		data string
	}{
		"a boolean for a float64":             {held: 7.5, data: `true`},
		"text for a float64":                  {held: 7.5, data: `"x"`},
		"an escaped float64":                  {held: 7.5, data: `"1\u0030"`},
		"not a number for a float64":          {held: 7.5, data: `"NaN"`},
		"an infinite float64":                 {held: 7.5, data: `"Inf"`},
		"a negative infinite float64":         {held: 7.5, data: `"-Inf"`},
		"a boolean for an int64":              {held: int64(7), data: `true`},
		"a fraction for an int64":             {held: int64(7), data: `1.5`},
		"an int64 overflow":                   {held: int64(7), data: `9223372036854775808`},
		"a boolean for a uint64":              {held: uint64(7), data: `true`},
		"a negative uint64":                   {held: uint64(7), data: `-1`},
		"a number for a string":               {held: "held", data: `1`},
		"a string with an incomplete escape":  {held: "held", data: `"\u00"`},
		"a number for a boolean":              {held: true, data: `1`},
		"an object for a slice of tuples":     {held: []tupleProbeLevel{{Price: 7}}, data: `{}`},
		"an object for a nil slice of tuples": {held: []tupleProbeLevel(nil), data: `{}`},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()
			held := reflect.ValueOf(tc.held)
			decode, err := newElementDecoder(held.Type(), 0, make(map[reflect.Type]*tuplePlan))
			require.NoError(t, err, "newElementDecoder must not error")
			value, dataType, _, err := jsonparser.Get([]byte(tc.data))
			require.NoErrorf(t, err, "Get must read %s", tc.data)
			field := reflect.New(held.Type())
			field.Elem().Set(held)
			if held.Kind() == reflect.Slice {
				// A copy, so that the decoder cannot change the levels expected
				field.Elem().Set(reflect.AppendSlice(reflect.Zero(held.Type()), held))
			}
			require.ErrorIsf(t, decode(field.UnsafePointer(), value, []byte(tc.data), dataType), ErrTupleElementType, "the decoder must refuse %s", name)
			assert.Equalf(t, tc.held, field.Elem().Interface(), "the decoder should leave its field as it was on refusing %s", name)
		})
	}

	for name, typ := range map[string]reflect.Type{
		"a tuple without an UnmarshalJSON method": reflect.TypeFor[tupleNoMethod](),
		"a tuple with invalid tags":               reflect.TypeFor[tupleSharedPositionMethod](),
		"a slice of tuples with invalid tags":     reflect.TypeFor[[]tupleSharedPosition](),
	} {
		t.Run("refuses a field of "+name, func(t *testing.T) {
			t.Parallel()
			_, err := newElementDecoder(typ, 0, make(map[reflect.Type]*tuplePlan))
			assert.ErrorIsf(t, err, ErrInvalidTupleType, "newElementDecoder should refuse a field of %s", name)
		})
	}
}

func TestIsNumeric(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value    string
		dataType jsonparser.ValueType
		exp      bool
	}{
		"a number":          {value: `1.5`, dataType: jsonparser.Number, exp: true},
		"a quoted number":   {value: `1.5`, dataType: jsonparser.String, exp: true},
		"an empty string":   {value: ``, dataType: jsonparser.String, exp: true},
		"an escaped string": {value: `1\u0030`, dataType: jsonparser.String},
		"only an escape":    {value: `\u0030`, dataType: jsonparser.String},
		"a boolean":         {value: `true`, dataType: jsonparser.Boolean},
		"null":              {value: `null`, dataType: jsonparser.Null},
		"an array":          {value: `[1]`, dataType: jsonparser.Array},
		"an object":         {value: `{}`, dataType: jsonparser.Object},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isNumeric([]byte(tc.value), tc.dataType), "isNumeric should report %t for %s", tc.exp, name)
		})
	}
}

func TestDecodeTupleSlice(t *testing.T) {
	t.Parallel()
	level, err := tuplePlanOf(reflect.TypeFor[tupleProbeLevel]())
	require.NoError(t, err, "tuplePlanOf must not error")
	offset := unsafe.Offsetof(tupleSlot[[]tupleProbeLevel]{}.Field)
	decode := decodeTupleSlice(reflect.TypeFor[[]tupleProbeLevel](), offset, level)

	for name, tc := range map[string]struct {
		data string
		exp  []tupleProbeLevel
	}{
		"null fields and elements": {data: `[[1,0,null],null,[3,0,4]]`, exp: []tupleProbeLevel{{Price: 1}, {}, {Price: 3, Amount: 4}}},
		"fewer elements":           {data: `[[1,0,2]]`, exp: []tupleProbeLevel{{Price: 1, Amount: 2}}},
		"no elements":              {data: `[]`, exp: []tupleProbeLevel{}},
	} {
		t.Run(name+" over an earlier decode's", func(t *testing.T) {
			t.Parallel()
			slot := tupleSlot[[]tupleProbeLevel]{Before: math.MaxUint64, Field: []tupleProbeLevel{{Price: 8, Amount: 8}, {Price: 9, Amount: 9}}, After: math.MaxUint64}
			require.NoErrorf(t, decode(unsafe.Pointer(&slot), []byte(tc.data), []byte(tc.data), jsonparser.Array), "the decoder must not error for %s", tc.data)
			assert.Equalf(t, tupleSlot[[]tupleProbeLevel]{Before: math.MaxUint64, Field: tc.exp, After: math.MaxUint64}, slot, "the decoder should replace the slice with the elements of %s, keeping nothing of the last", tc.data)
		})
	}

	for name, tc := range map[string]struct {
		data     string
		dataType jsonparser.ValueType
		err      error
		message  string
	}{
		"an object":                        {data: `{}`, dataType: jsonparser.Object, err: ErrTupleElementType, message: "want an array, got {}"},
		"a tuple with a malformed element": {data: `[[1,0,2],["x"]]`, dataType: jsonparser.Array, err: ErrTupleElementType, message: "element 1: "},
		"a tuple that is an object":        {data: `[[1,0,2],{}]`, dataType: jsonparser.Array, err: ErrTupleNotArray, message: "element 1: "},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()
			var slot tupleSlot[[]tupleProbeLevel]
			err := decode(unsafe.Pointer(&slot), []byte(tc.data), []byte(tc.data), tc.dataType)
			require.ErrorIsf(t, err, tc.err, "the decoder must refuse %s", name)
			assert.ErrorContainsf(t, err, tc.message, "the decoder should say what it could not decode for %s", name)
		})
	}
}

func TestTuplePlanDecode(t *testing.T) {
	t.Parallel()

	level, err := tuplePlanOf(reflect.TypeFor[tupleProbeLevel]())
	require.NoError(t, err, "tuplePlanOf must not error")
	for name, tc := range map[string]struct {
		data string
		// exp is what a level priced 8 and holding 9 then holds
		exp tupleProbeLevel
		err error
	}{
		"every field":                  {data: `[1,0,2]`, exp: tupleProbeLevel{Price: 1, Amount: 2}},
		"space around the array":       {data: " \n[1,0,2] ", exp: tupleProbeLevel{Price: 1, Amount: 2}},
		"a null number":                {data: `[1,null,null]`, exp: tupleProbeLevel{Price: 1, Amount: 9}},
		"an array ending before":       {data: `[1]`, exp: tupleProbeLevel{Price: 1, Amount: 9}},
		"an empty array":               {data: `[]`, exp: tupleProbeLevel{Price: 8, Amount: 9}},
		"null":                         {data: ` null `, exp: tupleProbeLevel{Price: 8, Amount: 9}},
		"an object":                    {data: `{}`, exp: tupleProbeLevel{Price: 8, Amount: 9}, err: ErrTupleNotArray},
		"nothing":                      {data: ``, exp: tupleProbeLevel{Price: 8, Amount: 9}, err: ErrTupleNotArray},
		"only an opening bracket":      {data: `[`, exp: tupleProbeLevel{Price: 8, Amount: 9}, err: ErrMalformedTuple},
		"an array without its end":     {data: `[1,`, exp: tupleProbeLevel{Price: 1, Amount: 9}, err: ErrMalformedTuple},
		"an element of the wrong type": {data: `["x"]`, exp: tupleProbeLevel{Price: 8, Amount: 9}, err: ErrTupleElementType},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := tupleProbeLevel{Price: 8, Amount: 9}
			err := level.decode([]byte(tc.data), unsafe.Pointer(&got))
			require.ErrorIsf(t, err, tc.err, "decode must report the outcome of %q", tc.data)
			if tc.err != nil {
				assert.ErrorContainsf(t, err, "json.tupleProbeLevel", "decode should name the type it could not decode %q into", tc.data)
			}
			assert.Equalf(t, tc.exp, got, "decode should set the fields %q holds and leave the others as they were", tc.data)
		})
	}

	t.Run("null elements decoded into again", func(t *testing.T) {
		t.Parallel()
		probe, err := tuplePlanOf(reflect.TypeFor[tupleProbe]())
		require.NoError(t, err, "tuplePlanOf must not error")
		optional := 1.0
		reused := tupleProbe{Raw: RawMessage(`{}`), Levels: []tupleProbeLevel{{Price: 1}}, Optional: &optional, Strings: []string{"x"}}
		require.NoError(t, probe.decode([]byte(`[null,null,null,null,null,null,null,null,null,null,null,null,null,null]`), unsafe.Pointer(&reused)), "decode must not error for null elements")
		assert.Zero(t, reused, "decode should set the pointers and slices of null elements to nil")
	})
}

func TestParseUint64(t *testing.T) {
	t.Parallel()
	for data, want := range map[string]uint64{"0": 0, "42": 42, "18446744073709551615": math.MaxUint64} {
		t.Run(data, func(t *testing.T) {
			t.Parallel()
			got, ok := parseUint64([]byte(data))
			assert.Truef(t, ok, "parseUint64 should parse %s", data)
			assert.Equalf(t, want, got, "parseUint64 should parse %s", data)
		})
	}
	for _, data := range []string{"", "-1", "1a", "1.5", "1:", "/1", "18446744073709551616", "999999999999999999999"} {
		t.Run("refuses "+strconv.Quote(data), func(t *testing.T) {
			t.Parallel()
			_, ok := parseUint64([]byte(data))
			assert.Falsef(t, ok, "parseUint64 should refuse %q", data)
		})
	}
}

func TestSkipSpace(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		data  string
		start int
		exp   int
	}{
		"every JSON space":           {data: " \t\n\r[", exp: 4},
		"no space":                   {data: "[ ", exp: 0},
		"space after the start":      {data: "1  ,2", start: 1, exp: 3},
		"nothing but space":          {data: "  ", exp: 2},
		"nothing":                    {data: "", exp: 0},
		"a start at the end":         {data: "[]", start: 2, exp: 2},
		"a space JSON does not have": {data: " \v[", exp: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, skipSpace([]byte(tc.data), tc.start), "skipSpace should skip the space in %q from %d", tc.data, tc.start)
		})
	}
}

func TestNextElement(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		data string
		exp  int
	}{
		"another element": {data: `1 , 2]`, exp: 4},
		"the array's end": {data: `1 ]  `, exp: 5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i, err := nextElement([]byte(tc.data), 1)
			require.NoErrorf(t, err, "nextElement must not error for %s", name)
			assert.Equalf(t, tc.exp, i, "nextElement should return the index after %s", name)
		})
	}
	for name, data := range map[string]string{
		"no end":                       `1 `,
		"nothing after a comma":        `1, `,
		"a trailing comma":             `1,]`,
		"a trailing comma and a space": `1, ]`,
		"no comma":                     `1 2]`,
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()
			_, err := nextElement([]byte(data), 1)
			assert.ErrorIsf(t, err, ErrMalformedTuple, "nextElement should refuse an array with %s", name)
		})
	}
}
