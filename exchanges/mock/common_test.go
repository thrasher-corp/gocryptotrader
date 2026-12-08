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
		{"sign against another key", signVal1, testVal, false},
		{"different signs", signVal1, signVal2, true},
		{"blank api_key against another key", apiKeyVal1, testVal, false},
		{"blank api_key against a set one", apiKeyVal1, apiKeyVal2, true},
		{"blank AccessKeyId against a set one", url.Values{"AccessKeyId": {""}}, url.Values{"AccessKeyId": {"replayed-access-key-id"}}, true},
		{"blank Signature against a set one", url.Values{"Signature": {""}}, url.Values{"Signature": {"replayed-signature"}}, true},
		{"blank client_secret against a set one", url.Values{"client_secret": {""}}, url.Values{"client_secret": {"replayed-client-secret"}}, true},
		{"blank passphrase against another key", url.Values{"passphrase": {""}}, testVal, false},
		{"different clientIds", url.Values{"clientId": {"order-1"}}, url.Values{"clientId": {"order-2"}}, false},
		{"different tokens", url.Values{"token": {"USDT"}}, url.Values{"token": {"USDC"}}, false},
		{"different SignatureMethods", url.Values{"SignatureMethod": {"HmacSHA256"}}, url.Values{"SignatureMethod": {"Ed25519"}}, false},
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

func TestDeriveURLValsFromJSON(t *testing.T) {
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
		assert.Equalf(t, test2[key], val[0], "DeriveURLValsFromJSON should return the correct value for %s", key)
	}

	_, err = DeriveURLValsFromJSONMap([]byte(`{"a":"b",}`))
	assert.Error(t, err)

	t.Run("credential values are redacted at any depth", func(t *testing.T) {
		t.Parallel()
		values, err := DeriveURLValsFromJSONMap([]byte(`{"amount":1.5,"api_key":"placeholder-api-key","clientId":"order-1","params":{"order_id":"1234","sig":"placeholder-signature"},"settings":"{\"perm\":\"read_only\",\"passphrase\":\"placeholder-passphrase\"}"}`))
		require.NoError(t, err, "DeriveURLValsFromJSONMap must not error")
		assert.Equal(t, url.Values{
			"amount":   {"1.5"},
			"api_key":  {"redacted"},
			"clientId": {"order-1"},
			"params":   {`{"order_id":"1234","sig":"redacted"}`},
			"settings": {`{"passphrase":"redacted","perm":"read_only"}`},
		}, values, "DeriveURLValsFromJSONMap should redact credential values at any depth")
	})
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
			{"0": {"ETH_USDT"}, "1": {`{"sig":"redacted"}`}},
		}, values, "DeriveURLValsFromJSONArray should redact credential values")
	})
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

	t.Run("credential values are redacted", func(t *testing.T) {
		t.Parallel()
		value, err := DeriveURLValsFromJSONArrayAsMap([]byte(`[{"sign":"placeholder-sign","symbol":"BTC_USDT"},"ETH_USDT"]`))
		require.NoError(t, err, "DeriveURLValsFromJSONArrayAsMap must not error")
		assert.Equal(t, url.Values{"0": {`{"sign":"redacted","symbol":"BTC_USDT"}`}, "1": {"ETH_USDT"}}, value, "DeriveURLValsFromJSONArrayAsMap should redact credential values")
	})
}
