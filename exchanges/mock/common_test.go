package mock

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

func TestMatchURLVals(t *testing.T) { //nolint:tparallel // Cases share their url.Values inputs and run in order
	t.Parallel()
	testVal, testVal2, testVal3, emptyVal := url.Values{}, url.Values{}, url.Values{}, url.Values{}
	testVal.Add("test", "test")
	testVal2.Add("test2", "test2")
	testVal3.Add("test", "diferentValString")

	nonceVal1, nonceVal2 := url.Values{}, url.Values{}
	nonceVal1.Add("nonce", "012349723587")
	nonceVal2.Add("nonce", "9327373874")

	signVal1, signVal2 := url.Values{}, url.Values{}
	signVal1.Add("sign", "8c1b0f6e")
	signVal2.Add("sign", "41a9d2c7")

	// Recordings blank api_key, so a recorded request matches whichever key a test sends
	apiKeyVal1, apiKeyVal2 := url.Values{}, url.Values{}
	apiKeyVal1.Add("api_key", "")
	apiKeyVal2.Add("api_key", "mock-api-key")

	tests := []struct {
		name string
		a    url.Values
		b    url.Values
		exp  bool
	}{
		{"values against no values", testVal, emptyVal, false},
		{"no values against values", emptyVal, testVal, false},
		{"different keys", testVal, testVal2, false},
		{"different keys reversed", testVal2, testVal, false},
		{"different values for a key", testVal, testVal3, false},
		{"nonce against another key", nonceVal1, testVal2, false},
		{"no values against no values", emptyVal, emptyVal, true},
		{"same values", testVal, testVal, true},
		{"different nonces", nonceVal1, nonceVal2, true},
		{"different tonces", url.Values{"tonce": {"1700000000"}}, url.Values{"tonce": {"1700000001"}}, true},
		{"different timestamps", url.Values{"timestamp": {"1700000000000"}}, url.Values{"timestamp": {"1700000000001"}}, true},
		{"tonce against no values", url.Values{"tonce": {"1700000000"}}, emptyVal, false},
		{"tonce against timestamp", url.Values{"tonce": {"1700000000"}}, url.Values{"timestamp": {"1700000000"}}, false},
		{"different start_timestamps", url.Values{"start_timestamp": {"1700000000000"}}, url.Values{"start_timestamp": {"1700000000001"}}, false},
		// Recordings keep user in JSON bodies, where its value tells entries apart
		{"different users", url.Values{"user": {"first"}}, url.Values{"user": {"second"}}, false},
		{"blank symbol against a set one", url.Values{"symbol": {""}}, url.Values{"symbol": {"BTCUSDT"}}, false},
		{"sign against another key", signVal1, testVal, false},
		{"different signs", signVal1, signVal2, true},
		{"blank api_key against another key", apiKeyVal1, testVal, false},
		{"blank api_key against a blank sign", apiKeyVal1, url.Values{"sign": {""}}, false},
		{"blank api_key against a blank apiKey", apiKeyVal1, url.Values{"apiKey": {""}}, false},
		// Recordings keep one blank value for a credential name sent more than once
		{"blank sign against repeated signs", url.Values{"sign": {""}}, url.Values{"sign": {"first", "second"}}, true},
		{"blank api_key against a set one", apiKeyVal1, apiKeyVal2, true},
		{"blank key against a set one", url.Values{"key": {""}}, url.Values{"key": {"placeholder-key"}}, true},
		{"blank AccessKeyId against a set one", url.Values{"AccessKeyId": {""}}, url.Values{"AccessKeyId": {"replayed-access-key-id"}}, true},
		{"blank Signature against a set one", url.Values{"Signature": {""}}, url.Values{"Signature": {"replayed-signature"}}, true},
		{"blank client_secret against a set one", url.Values{"client_secret": {""}}, url.Values{"client_secret": {"replayed-client-secret"}}, true},
		{"blank passphrase against another key", url.Values{"passphrase": {""}}, testVal, false},
		{"different clientIds", url.Values{"clientId": {"order-1"}}, url.Values{"clientId": {"order-2"}}, false},
		{"different tokens", url.Values{"token": {"USDT"}}, url.Values{"token": {"USDC"}}, false},
		{"different SignatureMethods", url.Values{"SignatureMethod": {"HmacSHA256"}}, url.Values{"SignatureMethod": {"Ed25519"}}, false},
		{"values differing only in case", url.Values{"symbol": {"btc_usdt"}}, url.Values{"symbol": {"BTC_USDT"}}, false},
		{"array elements differing only in case", url.Values{"": {`"t-Desk9"`}}, url.Values{"": {`"t-desk9"`}}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := MatchURLVals(tc.a, tc.b)
			assert.Equalf(t, tc.exp, got, "MatchURLVals should return correctly for (%q, %q)", tc.a, tc.b)
		})
	}
}

type multiTypeHolder struct {
	Counter    int     `json:"counter"`
	Numbers    []int   `json:"numbers"`
	Number     float64 `json:"number"`
	SomeString string  `json:"somestring"`
	IsEnabled  bool    `json:"isEnabled,omitempty"`
}

type uniqueTypesHolder struct {
	Things     []string        `json:"things"`
	Data       multiTypeHolder `json:"data"`
	Counter    int             `json:"counter"`
	IsEvenNum  bool            `json:"numbers"`
	Number     float64         `json:"number"`
	SomeString string          `json:"somestring"`
}

func TestDeriveURLValsFromJSONMap(t *testing.T) {
	t.Parallel()
	test1 := uniqueTypesHolder{
		Things: []string{"hello", "world"},
		Data: multiTypeHolder{
			Counter:    1,
			Numbers:    []int{1, 3, 3, 7, 9},
			Number:     3.14,
			SomeString: "hello, peoples",
		},
		Counter:    1,
		IsEvenNum:  false,
		Number:     3.14,
		SomeString: "hello, peoples",
	}
	payload, err := json.Marshal(test1)
	require.NoError(t, err, "Marshal must not error")

	values, err := DeriveURLValsFromJSONMap(payload)
	assert.NoError(t, err, "DeriveURLValsFromJSONMap should not error")
	assert.Len(t, values, 6)

	test2 := map[string]string{
		"val":  "1",
		"val2": "2",
		"val3": "3",
		"val4": "4",
		"val5": "5",
		"val6": "6",
		"val7": "7",
	}

	payload, err = json.Marshal(test2)
	require.NoError(t, err, "Marshal must not error")

	values, err = DeriveURLValsFromJSONMap(payload)
	require.NoError(t, err, "DeriveURLValsFromJSONMap must not error")
	require.Equal(t, 7, len(values), "DeriveURLValsFromJSONMap must return the correct number of values")
	for key, val := range values {
		require.Len(t, val, 1)
		assert.Equalf(t, test2[key], val[0], "DeriveURLValsFromJSONMap should return the correct value for %s", key)
	}

	_, err = DeriveURLValsFromJSONMap([]byte(`{"a":"b",}`))
	assert.Error(t, err)

	t.Run("structured values", func(t *testing.T) {
		t.Parallel()
		values, err := DeriveURLValsFromJSONMap([]byte(`{"object":{"a":1},"array":[1,"b"],"null":null,"text":"{\"a\":1}"}`))
		require.NoError(t, err, "DeriveURLValsFromJSONMap must not error for structured values")
		exp := url.Values{
			"object": {structuredValuePrefix + `{"a":1}`},
			"array":  {structuredValuePrefix + `[1,"b"]`},
			"null":   {structuredValuePrefix + "null"},
			"text":   {`{"a":1}`},
		}
		assert.Equal(t, exp, values, "DeriveURLValsFromJSONMap should mark objects, arrays and null apart from strings")
	})

	t.Run("strings resembling marked values", func(t *testing.T) {
		t.Parallel()
		marked, err := DeriveURLValsFromJSONMap([]byte(`{"null":null,"text":"json:null","marker":"\u0000json:null","escaped":"\u0000string:\u0000json:null"}`))
		require.NoError(t, err, "DeriveURLValsFromJSONMap must not error for strings resembling marked values")
		assert.Equal(t, "json:null", marked.Get("text"), "DeriveURLValsFromJSONMap should keep an ordinary string as sent")
		assert.Equal(t, escapedStringPrefix+structuredValuePrefix+"null", marked.Get("marker"), "DeriveURLValsFromJSONMap should escape a string starting with the marker byte")
		assert.Equal(t, escapedStringPrefix+escapedStringPrefix+structuredValuePrefix+"null", marked.Get("escaped"), "DeriveURLValsFromJSONMap should escape a string starting with the escape marker")
		assert.NotEqual(t, marked.Get("marker"), marked.Get("escaped"), "DeriveURLValsFromJSONMap should never derive two strings as the same value")
		assert.NotEqual(t, marked.Get("null"), marked.Get("marker"), "DeriveURLValsFromJSONMap should never derive a string as a marked null")
		assert.NotEqual(t, marked.Get("null"), marked.Get("text"), "DeriveURLValsFromJSONMap should never derive a string as a marked null")
	})

	t.Run("credential values are redacted at any depth", func(t *testing.T) {
		t.Parallel()
		values, err := DeriveURLValsFromJSONMap([]byte(`{"amount":1.5,"api_key":"placeholder-api-key","clientId":"order-1","params":{"order_id":"1234","sig":"placeholder-signature"},"settings":"{\"perm\":\"read_only\",\"passphrase\":\"placeholder-passphrase\"}"}`))
		require.NoError(t, err, "DeriveURLValsFromJSONMap must not error")
		assert.Equal(t, url.Values{
			"amount":   {"1.5"},
			"api_key":  {"redacted"},
			"clientId": {"order-1"},
			"params":   {structuredValuePrefix + `{"order_id":"1234","sig":"redacted"}`},
			"settings": {`{"passphrase":"redacted","perm":"read_only"}`},
		}, values, "DeriveURLValsFromJSONMap should redact credential values at any depth")
	})

	for _, tc := range []struct {
		name string
		body string
		want url.Values
	}{
		{
			name: "JSON in a string with credentials already redacted is put in one form",
			body: `{"settings":"{\"perm\":\"read_only\",\"passphrase\":\"redacted\"}"}`,
			want: url.Values{"settings": {`{"passphrase":"redacted","perm":"read_only"}`}},
		},
		{
			name: "JSON in a string held in a list is filtered",
			body: `{"echo":["{\"symbol\":\"BTC_USDT\",\"api_key\":\"placeholder-api-key\"}","plain"]}`,
			want: url.Values{"echo": {structuredValuePrefix + `["{\"api_key\":\"redacted\",\"symbol\":\"BTC_USDT\"}","plain"]`}},
		},
		{
			name: "numbers in a JSON string keep their digits",
			body: `{"order":"{\"sign\":\"placeholder-sign\",\"id\":9007199254740993}"}`,
			want: url.Values{"order": {`{"id":9007199254740993,"sign":"redacted"}`}},
		},
		{
			name: "JSON in a string without credentials is kept as sent",
			body: `{"payload":"{\"b\":1, \"a\":2}"}`,
			want: url.Values{"payload": {`{"b":1, "a":2}`}},
		},
		{
			name: "numbers are written in decimal notation",
			body: `{"apiKey":"placeholder-api-key","id":16777217,"large":1e21,"price":1.50,"small":1e-7,"text":"1e-7"}`,
			want: url.Values{"apiKey": {"redacted"}, "id": {"16777217"}, "large": {"1000000000000000000000"}, "price": {"1.5"}, "small": {"0.0000001"}, "text": {"1e-7"}},
		},
		{
			name: "negative zero keeps its sign",
			body: `{"size":-0.0}`,
			want: url.Values{"size": {"-0"}},
		},
		{
			name: "negative zero beside a credential keeps its sign",
			body: `{"apiKey":"placeholder-api-key","size":-0.0}`,
			want: url.Values{"apiKey": {"redacted"}, "size": {"-0"}},
		},
		{
			name: "objects under credential names read null",
			body: `{"params":{"order_id":"1234","sig":{"value":"placeholder-signature"}},"signature":{"value":"placeholder-signature"}}`,
			want: url.Values{"params": {structuredValuePrefix + `{"order_id":"1234","sig":null}`}, "signature": {structuredValuePrefix + "null"}},
		},
		{
			name: "repeated member compares as its last occurrence",
			body: `{"side":"buy","sign":"placeholder-sign","side":"sell","sign":null}`,
			want: url.Values{"side": {"sell"}, "sign": {structuredValuePrefix + "null"}},
		},
		{
			name: "JSON in a string repeating a member name in a nested object compares as its last occurrence",
			body: `{"payload":"{\"params\":{\"id\":1,\"id\":2}}"}`,
			want: url.Values{"payload": {`{"params":{"id":2}}`}},
		},
		{
			name: "JSON array in a string repeating a member name compares as its last occurrence",
			body: `{"batch":"[{\"side\":\"buy\",\"side\":\"sell\"}]"}`,
			want: url.Values{"batch": {`[{"side":"sell"}]`}},
		},
		{
			name: "JSON in a string repeating a member name compares as its last occurrence",
			body: `{"payload":"{\"b\":1, \"b\":2}","settings":"{\"perm\":\"read_only\",\"passphrase\":\"placeholder-passphrase\",\"perm\":\"trade\"}"}`,
			want: url.Values{"payload": {`{"b":2}`}, "settings": {`{"passphrase":"redacted","perm":"trade"}`}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			values, err := DeriveURLValsFromJSONMap([]byte(tc.body))
			require.NoError(t, err, "DeriveURLValsFromJSONMap must not error")
			assert.Equal(t, tc.want, values, "DeriveURLValsFromJSONMap should return the expected values")
		})
	}

	for _, tc := range []struct {
		name    string
		body    string
		wantErr error
	}{
		{name: "payload that is not an object", body: `"BTC_USDT"`},
		{name: "repeated member hiding a number beyond the float64 range", body: `{"id":1e400,"id":7}`, wantErr: errInvalidJSONDocument},
		{name: "repeated member hiding a number beyond the float64 range beside a credential", body: `{"id":1e400,"id":7,"sign":"placeholder-sign"}`, wantErr: errInvalidJSONDocument},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := DeriveURLValsFromJSONMap([]byte(tc.body))
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr, "DeriveURLValsFromJSONMap should return the expected error")
				return
			}
			assert.Error(t, err, "DeriveURLValsFromJSONMap should error")
		})
	}
}

func TestStringValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, exp string
	}{
		{name: "ordinary", input: "hello", exp: "hello"},
		{name: "empty", input: "", exp: ""},
		{name: "JSON text", input: `{"a":1}`, exp: `{"a":1}`},
		{name: "marker byte inside", input: "a\x00json:null", exp: "a\x00json:null"},
		{name: "marker byte alone", input: "\x00", exp: escapedStringPrefix + "\x00"},
		{name: "structured value marker", input: structuredValuePrefix + "null", exp: escapedStringPrefix + structuredValuePrefix + "null"},
		{name: "escape marker", input: escapedStringPrefix + "x", exp: escapedStringPrefix + escapedStringPrefix + "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, stringValue(tc.input), "stringValue should escape only a string starting with the marker byte")
		})
	}
}

var tcs = []uniqueTypesHolder{
	{
		Things: []string{"hello", "world"},
		Data: multiTypeHolder{
			Counter:    1,
			Numbers:    []int{1, 3, 3, 7, 9},
			Number:     3.14,
			SomeString: "hello, peoples",
		},
		Counter:    1,
		IsEvenNum:  false,
		Number:     3.14,
		SomeString: "case 1",
	},
	{
		Things: []string{"hello", "thrasher"},
		Data: multiTypeHolder{
			Counter:    2,
			Numbers:    []int{1, 9, 9, 9},
			Number:     3.14529,
			SomeString: "hello, team",
		},
		IsEvenNum:  true,
		Number:     3,
		SomeString: "case 2",
	},
	{
		Things: []string{"hello", "Ethiopia"},
		Data: multiTypeHolder{
			Counter:    3,
			Numbers:    []int{2, 0, 1, 8},
			Number:     2018,
			SomeString: "hello, there",
			IsEnabled:  true,
		},
		IsEvenNum:  true,
		Number:     3,
		SomeString: "case 3",
	},
	{
		SomeString: "case 4",
	},
	{},
}

func TestDeriveURLValsFromJSONArray(t *testing.T) {
	t.Parallel()
	_, err := DeriveURLValsFromJSONArray([]byte(``))
	require.NoError(t, err, "DeriveURLValsFromJSONSlice must not error")

	_, err = DeriveURLValsFromJSONArray([]byte(`[invalid`))
	assert.Error(t, err, "invalid JSON should error")

	payload, err := json.Marshal(tcs)
	require.NoError(t, err, "Marshal must not error")

	values, err := DeriveURLValsFromJSONArray(payload)
	require.NoError(t, err, "DeriveURLValsFromJSONSlice must not error")
	assert.Len(t, values, len(tcs))

	for i := range tcs {
		t.Run("Test :"+tcs[i].SomeString, func(t *testing.T) {
			t.Parallel()
			elemPayload, err := json.Marshal(tcs[i])
			require.NoError(t, err, "Marshal must not error")

			val, err := DeriveURLValsFromJSONMap(elemPayload)
			require.NoError(t, err, "DeriveURLValsFromJSONMap must not error")
			assert.True(t, MatchURLVals(values[i], val), "MatchURLVals should be true")
		})
	}

	t.Run("credential values are redacted in objects and arrays", func(t *testing.T) {
		t.Parallel()
		values, err := DeriveURLValsFromJSONArray([]byte(`[{"apiKey":"placeholder-api-key","symbol":"BTC_USDT"},["ETH_USDT",{"sig":"placeholder-signature"}]]`))
		require.NoError(t, err, "DeriveURLValsFromJSONArray must not error")
		assert.Equal(t, []url.Values{
			{"apiKey": {"redacted"}, "symbol": {"BTC_USDT"}},
			{"0": {"ETH_USDT"}, "1": {structuredValuePrefix + `{"sig":"redacted"}`}},
		}, values, "DeriveURLValsFromJSONArray should redact credential values")
	})

	for _, tc := range []struct {
		name       string
		body       string
		want       []url.Values
		wantErr    error
		wantAnyErr bool
	}{
		{
			name: "JSON in a string element is filtered",
			body: `["{\"symbol\":\"BTC_USDT\",\"api_key\":\"placeholder-api-key\"}","ETH_USDT"]`,
			want: []url.Values{{"": {`"{\"api_key\":\"redacted\",\"symbol\":\"BTC_USDT\"}"`}}, {"": {`"ETH_USDT"`}}},
		},
		{
			name: "JSON in a string element with credentials already redacted is put in one form",
			body: `["{\"symbol\":\"BTC_USDT\",\"api_key\":\"redacted\"}","ETH_USDT"]`,
			want: []url.Values{{"": {`"{\"api_key\":\"redacted\",\"symbol\":\"BTC_USDT\"}"`}}, {"": {`"ETH_USDT"`}}},
		},
		{
			name: "large integers beside credentials keep their digits",
			body: `[9007199254740993, {"apiKey":"placeholder-api-key","price":1.50}]`,
			want: []url.Values{{"": {"9007199254740993"}}, {"apiKey": {"redacted"}, "price": {"1.5"}}},
		},
		{
			name: "large integers without credentials keep their digits",
			body: `[9007199254740993,"ETH_USDT"]`,
			want: []url.Values{{"": {"9007199254740993"}}, {"": {`"ETH_USDT"`}}},
		},
		{
			name: "number beyond the float64 range is compared as sent",
			body: `[1e400,{"apiKey":"placeholder-api-key"}]`,
			want: []url.Values{{"": {"1e400"}}, {"apiKey": {"redacted"}}},
		},
		{
			name: "number beyond the float64 range after an object is compared as sent",
			body: `[{"apiKey":"placeholder-api-key"},1e400]`,
			want: []url.Values{{"apiKey": {"redacted"}}, {"": {"1e400"}}},
		},
		{
			name: "number beyond the float64 range after an array is compared as sent",
			body: `[["ETH_USDT",{"sig":"placeholder-signature"}],1e400]`,
			want: []url.Values{{"0": {"ETH_USDT"}, "1": {structuredValuePrefix + `{"sig":"redacted"}`}}, {"": {"1e400"}}},
		},
		{name: "repeated member hiding a number beyond the float64 range", body: `[{"id":1e400,"id":7,"sign":"placeholder-sign"}]`, wantErr: errInvalidJSONDocument},
		{name: "object", body: `{"apiKey":"placeholder-api-key"}`, wantAnyErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			values, err := DeriveURLValsFromJSONArray([]byte(tc.body))
			switch {
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr, "DeriveURLValsFromJSONArray must return the expected error")
				return
			case tc.wantAnyErr:
				require.Error(t, err, "DeriveURLValsFromJSONArray must error")
				return
			}
			require.NoError(t, err, "DeriveURLValsFromJSONArray must not error")
			assert.Equal(t, tc.want, values, "DeriveURLValsFromJSONArray should return the expected values")
		})
	}
}

func TestDeriveURLValsFromJSONArrayOfScalars(t *testing.T) {
	t.Parallel()
	// Lists of order IDs are sent as arrays of strings, whose elements are matched by their JSON text
	values, err := DeriveURLValsFromJSONArray([]byte(`["1", 2, true, null]`))
	require.NoError(t, err, "DeriveURLValsFromJSONArray must not error for an array of scalars")
	exp := []url.Values{{"": {`"1"`}}, {"": {"2"}}, {"": {"true"}}, {"": {"null"}}}
	assert.Equal(t, exp, values, "DeriveURLValsFromJSONArray should key each scalar's JSON text by an empty string")

	request, err := DeriveURLValsFromJSONArray([]byte(`[1,"2",true,null]`))
	require.NoError(t, err, "DeriveURLValsFromJSONArray must not error for an array of scalars")
	assert.False(t, MatchURLVals(values[0], request[0]), "a string should not match the same number")
	assert.False(t, MatchURLVals(values[1], request[1]), "a number should not match the same string")
	assert.True(t, MatchURLVals(values[2], request[2]), "the same scalar should match")
}

func TestDeriveURLValsFromJSONArrayAsMap(t *testing.T) {
	t.Parallel()

	payload, err := json.Marshal([][]uniqueTypesHolder{tcs})
	require.NoError(t, err, "Marshal must not error")

	values, err := DeriveURLValsFromJSONArray(payload)
	require.NoError(t, err, "DeriveURLValsFromJSONArray must not error")
	assert.Len(t, values, 1)

	// Testing JSON array as map
	payload, err = json.Marshal(tcs)
	require.NoError(t, err, "Marshal must not error")

	value, err := DeriveURLValsFromJSONArrayAsMap(payload)
	require.NoError(t, err, "DeriveURLValsFromJSONArrayAsMap must not error")
	assert.Len(t, value, len(tcs))

	value, err = DeriveURLValsFromJSONArrayAsMap([]byte{})
	assert.NoError(t, err, "empty payload should not error")
	assert.Empty(t, value, "empty payload should return empty url.Values")

	_, err = DeriveURLValsFromJSONArrayAsMap([]byte(`{"not":"array"}`))
	assert.ErrorIs(t, err, errJSONMapPayloadMustBeArray, "non-array input should return errJSONMapPayloadMustBeObject")

	_, err = DeriveURLValsFromJSONArrayAsMap([]byte(`[invalid`))
	assert.Error(t, err, "invalid JSON should error")

	value, err = DeriveURLValsFromJSONArrayAsMap([]byte(`["btc"]`))
	require.NoError(t, err, "single element array must not error")
	assert.Len(t, value, 1, "single element should produce one entry")
	assert.Equal(t, "btc", value.Get("0"), "element value should be stored under index key")

	value, err = DeriveURLValsFromJSONArrayAsMap([]byte(`[true, 1.5, "hello"]`))
	require.NoError(t, err, "primitive types array must not error")
	assert.Equal(t, "true", value.Get("0"), "bool should be formatted as string")
	assert.Equal(t, "1.5", value.Get("1"), "float64 should be formatted as string")
	assert.Equal(t, "hello", value.Get("2"), "string value should be stored correctly")

	t.Run("structured values", func(t *testing.T) {
		t.Parallel()
		value, err := DeriveURLValsFromJSONArrayAsMap([]byte(`[{"a":1}, [2], null, "{\"a\":1}"]`))
		require.NoError(t, err, "structured types array must not error")
		exp := url.Values{
			"0": {structuredValuePrefix + `{"a":1}`},
			"1": {structuredValuePrefix + "[2]"},
			"2": {structuredValuePrefix + "null"},
			"3": {`{"a":1}`},
		}
		assert.Equal(t, exp, value, "DeriveURLValsFromJSONArrayAsMap should mark objects, arrays and null apart from strings")
	})

	t.Run("strings resembling marked values", func(t *testing.T) {
		t.Parallel()
		value, err := DeriveURLValsFromJSONArrayAsMap([]byte(`[null, "\u0000json:null", "\u0000string:\u0000json:null"]`))
		require.NoError(t, err, "DeriveURLValsFromJSONArrayAsMap must not error for a string resembling a marked value")
		exp := url.Values{
			"0": {structuredValuePrefix + "null"},
			"1": {escapedStringPrefix + structuredValuePrefix + "null"},
			"2": {escapedStringPrefix + escapedStringPrefix + structuredValuePrefix + "null"},
		}
		assert.Equal(t, exp, value, "DeriveURLValsFromJSONArrayAsMap should escape a string starting with the marker byte, the escape marker included")
	})

	t.Run("credential values are redacted", func(t *testing.T) {
		t.Parallel()
		value, err := DeriveURLValsFromJSONArrayAsMap([]byte(`[{"sign":"placeholder-sign","symbol":"BTC_USDT"},"ETH_USDT"]`))
		require.NoError(t, err, "DeriveURLValsFromJSONArrayAsMap must not error")
		assert.Equal(t, url.Values{"0": {structuredValuePrefix + `{"sign":"redacted","symbol":"BTC_USDT"}`}, "1": {"ETH_USDT"}}, value, "DeriveURLValsFromJSONArrayAsMap should redact credential values")
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "JSON in a string element with credentials", body: `["{\"sign\":\"placeholder-sign\",\"symbol\":\"BTC_USDT\"}","ETH_USDT"]`},
		{name: "JSON in a string element with credentials already redacted", body: `["{\"symbol\":\"BTC_USDT\",\"sign\":\"redacted\"}","ETH_USDT"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			value, err := DeriveURLValsFromJSONArrayAsMap([]byte(tc.body))
			require.NoError(t, err, "DeriveURLValsFromJSONArrayAsMap must not error")
			assert.Equal(t, url.Values{"0": {`{"sign":"redacted","symbol":"BTC_USDT"}`}, "1": {"ETH_USDT"}}, value, "DeriveURLValsFromJSONArrayAsMap should put JSON held in a string element in one form")
		})
	}
}
