package mock

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

func TestGetFilteredHeader(t *testing.T) {
	t.Parallel()
	items, err := getExcludedItems()
	require.NoError(t, err, "getExcludedItems must not error")

	resp := &http.Response{Request: &http.Request{Header: http.Header{}}}
	resp.Request.Header.Set("Key", "RiskyVals")
	resp.Request.Header.Set("X-Mbx-Apikey", "secret-key")
	resp.Request.Header.Set("X-Auth", "BITSTAMP secret-key")
	resp.Request.Header.Set("Accept", "application/json")

	fMap := GetFilteredHeader(resp, items)
	assert.Empty(t, fMap.Get("Key"), "excluded header Key should be cleared")
	assert.Empty(t, fMap.Get("X-Mbx-Apikey"), "excluded header X-Mbx-Apikey should be cleared")
	assert.Empty(t, fMap.Get("X-Auth"), "excluded header X-Auth should be cleared")
	assert.Equal(t, "application/json", fMap.Get("Accept"), "non-excluded header should survive")

	t.Run("credential header families", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			blanked []string
			kept    []string
		}{
			{name: "Binance", blanked: []string{"X-Mbx-Apikey"}},
			{name: "Bitstamp", blanked: []string{"X-Auth", "X-Auth-Signature"}, kept: []string{"X-Auth-Nonce", "X-Auth-Timestamp", "X-Auth-Version"}},
			{name: "BTSE", blanked: []string{"Btse-Api", "Btse-Sign"}, kept: []string{"Btse-Nonce"}},
			{name: "Bybit", blanked: []string{"X-Bapi-Api-Key", "X-Bapi-Sign"}, kept: []string{"X-Bapi-Timestamp", "X-Bapi-Sign-Type", "X-Bapi-Recv-Window"}},
			{name: "Coinbase", blanked: []string{"Authorization"}},
			{name: "Coinut", blanked: []string{"X-User", "X-Signature"}},
			{name: "Gate", blanked: []string{"Key", "Sign"}, kept: []string{"Timestamp"}},
			{name: "Gemini", blanked: []string{"X-Gemini-Apikey", "X-Gemini-Signature"}, kept: []string{"X-Gemini-Payload"}},
			{name: "Kraken", blanked: []string{"Api-Key", "Api-Sign"}},
			{name: "Kraken futures", blanked: []string{"Apikey", "Authent"}, kept: []string{"Nonce"}},
			{name: "KuCoin", blanked: []string{"Kc-Api-Key", "Kc-Api-Sign", "Kc-Api-Passphrase"}, kept: []string{"Kc-Api-Key-Version", "Kc-Api-Timestamp"}},
			{name: "MEXC", blanked: []string{"X-Mexc-Apikey"}, kept: []string{"Request-Time"}},
			{name: "OKX", blanked: []string{"Ok-Access-Key", "Ok-Access-Sign", "Ok-Access-Passphrase"}, kept: []string{"Ok-Access-Timestamp", "X-Simulated-Trading"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				resp := &http.Response{Request: &http.Request{Header: http.Header{}}}
				for _, name := range tc.blanked {
					resp.Request.Header.Set(name, "placeholder-"+name)
				}
				for _, name := range tc.kept {
					resp.Request.Header.Set(name, "kept-"+name)
				}
				filtered := GetFilteredHeader(resp, Exclusion{})
				for _, name := range tc.blanked {
					assert.Equalf(t, []string{""}, filtered.Values(name), "header %s should be blanked", name)
					assert.Equalf(t, "placeholder-"+name, resp.Request.Header.Get(name), "request header %s should be left as sent", name)
				}
				for _, name := range tc.kept {
					assert.Equalf(t, "kept-"+name, filtered.Get(name), "header %s should be kept", name)
				}
			})
		}
	})

	t.Run("names in the exclusion list", func(t *testing.T) {
		t.Parallel()
		resp := &http.Response{Request: &http.Request{Header: http.Header{"X-Account-Label": {"placeholder-label"}}}}
		filtered := GetFilteredHeader(resp, Exclusion{Headers: []string{"x-account-label"}})
		assert.Equal(t, []string{""}, filtered.Values("X-Account-Label"), "a header in the exclusion list should be blanked")
	})

	t.Run("request without headers", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, GetFilteredHeader(&http.Response{Request: &http.Request{}}, Exclusion{}), "GetFilteredHeader should return no headers")
	})
}

func TestGetFilteredURLVals(t *testing.T) {
	t.Parallel()
	items, err := getExcludedItems()
	require.NoError(t, err, "getExcludedItems must not error")

	vals := url.Values{}
	vals.Set("real_name", "Dr Seuss")
	vals.Set("user", "admin")
	vals.Set("api_key", "form-api-key")
	vals.Set("currency", "btc")

	result := GetFilteredURLVals(vals, items)
	assert.NotContains(t, result, "Dr Seuss", "excluded real_name value should be removed")
	assert.NotContains(t, result, "admin", "excluded user value should be removed")
	assert.NotContains(t, result, "form-api-key", "excluded api_key value should be removed")
	assert.Contains(t, result, "currency=btc", "non-excluded currency should survive")

	t.Run("credential names", func(t *testing.T) {
		t.Parallel()
		vals := url.Values{
			"AccessKeyId":      {"placeholder-access-key-id"},
			"Signature":        {"placeholder-signature"},
			"SignatureMethod":  {"HmacSHA256"},
			"SignatureVersion": {"2"},
			"api_key":          {"placeholder-api-key"},
			"clientId":         {"order-1"},
			"client_id":        {"placeholder-client-id"},
			"client_secret":    {"placeholder-client-secret"},
			"sign":             {"placeholder-sign"},
			"tfa":              {"placeholder-tfa"},
			"timestamp":        {"1700000000000"},
		}
		assert.Equal(t,
			"AccessKeyId=&Signature=&SignatureMethod=HmacSHA256&SignatureVersion=2&api_key=&clientId=order-1&client_id=&client_secret=&sign=&tfa=&timestamp=1700000000000",
			GetFilteredURLVals(vals, Exclusion{}),
			"GetFilteredURLVals should blank credential names alone")
	})
}

type checkclass struct {
	Counter int     `json:"counter,omitempty"`
	Numbers []int   `json:"numbers,omitempty"`
	Number  float64 `json:"number,omitempty"`
	Name    string  `json:"name,omitempty"`
}

func TestCheckResponsePayload(t *testing.T) {
	t.Parallel()
	type someJSON struct {
		Secret      string      `json:"secret,omitempty"`
		Data        checkclass  `json:"data"`
		DataPointer *checkclass `json:"datapointer,omitempty"`
		Login       int         `json:"login,omitempty"`
		IsEvenNum   bool        `json:"pass,omitempty"`
		Balance     float64     `json:"bsb,omitempty"`
		RealName    string      `json:"real_name,omitempty"`
	}
	inputs := []struct {
		name string
		in   any
		exp  []byte
	}{
		{
			name: "credential and excluded names in a slice of objects",
			in: []someJSON{
				{
					Secret: "REAAAAHHHHH",
					Data: checkclass{
						Name: "the-super-secret-name",
					},
				},
				{},
			}, exp: []byte("[\n {\n  \"data\": {\n   \"name\": \"\"\n  },\n  \"secret\": \"redacted\"\n },\n {\n  \"data\": {}\n }\n]"),
		},
		{name: "empty object", in: someJSON{}, exp: []byte("{\n \"data\": {}\n}")},
		{name: "empty slice", in: []*string{}, exp: []byte(`[]`)},
		{name: "excluded names of each type", in: someJSON{
			Secret:    "",
			Login:     1234,
			IsEvenNum: true,
			Balance:   1234.56,
			RealName:  "sam",
		}, exp: []byte("{\n \"bsb\": 0,\n \"data\": {},\n \"login\": 0,\n \"pass\": true,\n \"real_name\": \"\"\n}")},
		{
			name: "API key listing",
			in:   json.RawMessage(`{"id":7,"jsonrpc":"2.0","result":[{"client_id":"placeholder-client-id","client_secret":"placeholder-client-secret","enabled":true,"id":3,"public_key":"placeholder-public-key"}]}`),
			exp: []byte(`{
 "id": 7,
 "jsonrpc": "2.0",
 "result": [
  {
   "client_id": "redacted",
   "client_secret": "redacted",
   "enabled": true,
   "id": 3,
   "public_key": "redacted"
  }
 ]
}`),
		},
		{
			name: "access and refresh tokens",
			in:   json.RawMessage(`{"result":{"access_token":"placeholder-access-token","expires_in":900,"refresh_token":"placeholder-refresh-token","scope":"session:named","token_type":"bearer"}}`),
			exp: []byte(`{
 "result": {
  "access_token": "redacted",
  "expires_in": 900,
  "refresh_token": "redacted",
  "scope": "session:named",
  "token_type": "bearer"
 }
}`),
		},
		{
			name: "sub-account API secret and listen key",
			in:   json.RawMessage(`{"code":0,"data":{"apiKey":"placeholder-api-key","apiSecret":"placeholder-api-secret","listenKey":"placeholder-listen-key","note":"desk"}}`),
			exp: []byte(`{
 "code": 0,
 "data": {
  "apiKey": "redacted",
  "apiSecret": "redacted",
  "listenKey": "redacted",
  "note": "desk"
 }
}`),
		},
		{
			name: "error reply echoing the signed request in a string",
			in:   json.RawMessage(`{"code":10002,"id":11,"message":"UNAUTHORIZED","original":"{\"id\":11,\"method\":\"private/get-order-detail\",\"api_key\":\"placeholder-api-key\",\"sig\":\"placeholder-signature\",\"nonce\":1700000000000,\"params\":{\"order_id\":\"1234\"}}"}`),
			exp: []byte(`{
 "code": 10002,
 "id": 11,
 "message": "UNAUTHORIZED",
 "original": "{\"api_key\":\"redacted\",\"id\":11,\"method\":\"private/get-order-detail\",\"nonce\":1700000000000,\"params\":{\"order_id\":\"1234\"},\"sig\":\"redacted\"}"
}`),
		},
		{
			name: "currency and page cursor names ending in token",
			in:   json.RawMessage(`{"continuationToken":"page-2","result":{"list":[{"marginToken":"USDC","quote_token":"BTC","token":"USDT"}]}}`),
			exp: []byte(`{
 "continuationToken": "page-2",
 "result": {
  "list": [
   {
    "marginToken": "USDC",
    "quote_token": "BTC",
    "token": "USDT"
   }
  ]
 }
}`),
		},
		{
			name: "key alone naming a currency",
			in:   json.RawMessage(`[{"key":"BTC","value":"BTC"}]`),
			exp: []byte(`[
 {
  "key": "BTC",
  "value": "BTC"
 }
]`),
		},
		{
			name: "strings that are not JSON or hold no credentials",
			in:   json.RawMessage(`{"memo":"{not json","payload":"{\"b\":1, \"a\":2}","tag":"[1"}`),
			exp: []byte(`{
 "memo": "{not json",
 "payload": "{\"b\":1, \"a\":2}",
 "tag": "[1"
}`),
		},
		{
			name: "numbers and slices under credential names",
			in:   json.RawMessage(`{"keys":[1,2],"secretKey":["placeholder-a","placeholder-b"],"subscribeKey":12345}`),
			exp: []byte(`{
 "keys": [
  1,
  2
 ],
 "secretKey": null,
 "subscribeKey": 0
}`),
		},
	}

	items, err := getExcludedItems()
	require.NoError(t, err, "getExcludedItems must not error")
	assert.NotNil(t, items, "getExcludedItems should not return nil")

	for _, tc := range inputs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload, err := json.Marshal(tc.in)
			require.NoError(t, err, "json marshal must not error")

			data, err := CheckResponsePayload(payload, items, 5)
			require.NoError(t, err, "CheckResponsePayload must not error")
			assert.Equal(t, string(tc.exp), string(data), "CheckResponsePayload should return the filtered payload")
		})
	}
}

func TestGetExcludedItems(t *testing.T) {
	t.Parallel()
	exclusionList, err := getExcludedItems()
	require.NoError(t, err, "getExcludedItems must not error")
	assert.NotEmpty(t, exclusionList.Headers, "Headers should not be empty")
	assert.NotEmpty(t, exclusionList.Variables, "Variables should not be empty")
	assert.Contains(t, exclusionList.Headers, "Key", "Key should be in excluded headers")
	assert.Contains(t, exclusionList.Variables, "real_name", "real_name should be in excluded variables")
	assert.Contains(t, exclusionList.Variables, "user", "user should be in excluded variables")
}

type TestStructLevel0 struct {
	StringVal  string           `json:"stringVal"`
	FloatVal   float64          `json:"floatVal"`
	IntVal     int64            `json:"intVal"`
	StructVal  TestStructLevel1 `json:"structVal"`
	MixedSlice []any            `json:"mixedSlice"`
}

type TestStructLevel1 struct {
	OkayVal   string           `json:"okayVal"`
	OkayVal2  float64          `json:"okayVal2"`
	BadVal    string           `json:"user"`
	BadVal2   int              `json:"bsb"`
	OtherData TestStructLevel2 `json:"otherVals"`
}

type TestStructLevel2 struct {
	OkayVal  string         `json:"okayVal"`
	OkayVal2 float64        `json:"okayVal2"`
	OkayVal3 map[string]any `json:"okayVal3"`
	OkayVal4 map[string]any `json:"okayVal4"`
	OkayVal5 []any          `json:"okayVal5"`
	BadVal   int64          `json:"receiver_name"`
	BadVal2  string         `json:"account_number"`
	BadVal3  []any          `json:"secret"`
}

var testVal = []TestStructLevel0{
	{
		StringVal: "somestringstuff",
		FloatVal:  3.14,
		IntVal:    1337,
		StructVal: TestStructLevel1{
			OkayVal:  "stuff",
			OkayVal2: 120938,
			BadVal:   "CriticalBankingStuff",
			BadVal2:  1337,
			OtherData: TestStructLevel2{
				OkayVal:  "stuff",
				OkayVal2: 129219809899009009080980,
				OkayVal3: map[string]any{"a": 1},
				OkayVal4: map[string]any{},
				OkayVal5: []any{},
				BadVal:   1337,
				BadVal2:  "Super Secret Password",
				BadVal3:  []any{123, 'a'},
			},
		},
		MixedSlice: []any{
			[]map[string]any{{"id": 0}, {"id": 2}, {"id": 3}, {"id": 4}, {"id": 5}, {"id": 6}, {}},
			[]any{float64(1586994000000), "6615.23000000", 'a', 1234, false, int64(17866372632), 0},
			"abcd",
		},
	},
	{
		StringVal: "somestringstuff",
		FloatVal:  3.14,
	},
	{
		StringVal: "somestringstuff",
		FloatVal:  3.14,
		IntVal:    1337,
	},
	{
		StringVal: "somestringstuff",
		IntVal:    1337,
	},
	{},
	{},
	{},
}

func TestCheckJSON(t *testing.T) {
	exclusionList, err := getExcludedItems()
	require.NoError(t, err, "getExcludedItems must not error")
	assert.NotNil(t, exclusionList, "getExcludedItems should not return nil")

	data, err := json.Marshal(testVal)
	require.NoError(t, err, "Marshal must not error")
	require.NotNil(t, data, "Marshal must not return nil")

	var input any
	err = json.Unmarshal(data, &input)
	require.NoError(t, err, "Unmarshal must not error")

	vals, err := CheckJSON(input, &exclusionList, 4)
	assert.NoError(t, err, "CheckJSON should not error")

	payload, err := json.Marshal(vals)
	require.NoError(t, err, "Marshal must not error")

	newStruct := []TestStructLevel0{}
	err = json.Unmarshal(payload, &newStruct)
	require.NoError(t, err, "Unmarshal must not error")

	assert.Len(t, newStruct, 4)
	assert.Empty(t, newStruct[0].StructVal.BadVal, "Value not wiped correctly")
	assert.Empty(t, newStruct[0].StructVal.BadVal2, "Value not wiped correctly")
	assert.Empty(t, newStruct[0].StructVal.OtherData.BadVal, "BadVal should be removed")
	assert.Empty(t, newStruct[0].StructVal.OtherData.BadVal2, "BadVal2 should be removed")
	assert.Len(t, newStruct[0].MixedSlice[0], 4)
	assert.Len(t, newStruct[0].MixedSlice[1], 7)
}

func TestHTTPRecord(t *testing.T) {
	service := "mockhttprecord"
	serviceDir := filepath.Join("..", service)
	outputDirPath := filepath.Join("..", service, "testdata")
	err := os.RemoveAll(serviceDir)
	require.NoError(t, err)

	err = os.MkdirAll(outputDirPath, 0o755)
	require.NoError(t, err)

	filePath := filepath.Join(outputDirPath, "http.json")
	err = os.WriteFile(filePath, []byte(`{"routes": null}`), 0o644)
	require.NoError(t, err)

	_, err = os.Stat(filePath)
	require.NoError(t, err, "file not created properly")

	defer func() {
		require.NoErrorf(t, os.RemoveAll(serviceDir), "Remove test exclusion dir %q must not error", serviceDir)
	}()

	content, err := json.Marshal(testVal)
	require.NoError(t, err, "Marshal must not error")
	require.NotNil(t, content, "Marshal must not return nil")

	makeResponse := func(t *testing.T, method, rawURL string, body []byte) *http.Response {
		t.Helper()
		parsed, parseErr := url.Parse(rawURL)
		require.NoError(t, parseErr)
		resp := &http.Response{
			Body: io.NopCloser(bytes.NewReader(nil)),
			Request: &http.Request{
				Method: method,
				URL:    parsed,
			},
		}
		if body != nil {
			resp.Request.Header = map[string][]string{
				contentType: {applicationJSON},
			}
			resp.Request.Body = io.NopCloser(bytes.NewReader(body))
			resp.Request.GetBody = func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(body)), nil
			}
		}
		return resp
	}
	callRecord := func(t *testing.T, method, rawURL string, body []byte) error {
		t.Helper()
		resp := makeResponse(t, method, rawURL, body)
		defer func() {
			require.NoError(t, resp.Body.Close())
		}()
		return HTTPRecord(resp, service, content, 4)
	}

	assertRouteMethodLen := func(t *testing.T, path, method string, expected int) {
		t.Helper()
		finalPayload, readErr := os.ReadFile(filePath)
		require.NoError(t, readErr, "Read final mock file must not error")
		var finalMock VCRMock
		readErr = json.Unmarshal(finalPayload, &finalMock)
		require.NoError(t, readErr, "Unmarshal final mock file must not error")
		require.Contains(t, finalMock.Routes, path)
		assert.Len(t, finalMock.Routes[path][method], expected)
	}

	// Base GET entry for route initialisation coverage.
	err = callRecord(t, http.MethodGet, "https://api.abc.com/test/base", nil)
	require.NoError(t, err)

	// For write methods, repeated same request should overwrite existing record.
	// Cases share the recorded mock file and run in order
	for _, method := range []string{http.MethodPost, http.MethodDelete, http.MethodPut, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			for range 2 {
				err := callRecord(t, method, "https://api.abc.com/test/payload", content)
				require.NoError(t, err, "HTTPRecord must not error")
			}
			assertRouteMethodLen(t, "/test/payload", method, 1)
		})
	}

	// Shape mismatch should return an explicit error.
	err = callRecord(t, http.MethodPost, "https://api.abc.com/test/mismatch", content)
	require.NoError(t, err, "HTTPRecord must not error")
	objectBody := []byte(`{"foo":"bar"}`)
	err = callRecord(t, http.MethodPost, "https://api.abc.com/test/mismatch", objectBody)
	require.ErrorIs(t, err, errMismatchedJSONBodyShape)
	assertRouteMethodLen(t, "/test/mismatch", http.MethodPost, 1)

	existingMockBadParams := VCRMock{
		Routes: map[string]map[string][]HTTPResponse{
			"": {
				http.MethodPost: {
					{
						Headers:    map[string][]string{contentType: {applicationJSON}},
						BodyParams: `{invalid params`,
						Data:       json.RawMessage(`{}`),
					},
				},
			},
		},
	}
	mockData, err := json.Marshal(existingMockBadParams)
	require.NoError(t, err, "Marshal must not error")
	require.NoError(t, os.WriteFile(filePath, mockData, 0o644), "WriteFile must not error")

	invalidBody := []byte(`{invalid json`)
	err = callRecord(t, http.MethodPost, "", invalidBody)
	require.ErrorIs(t, err, errInvalidJSONDocument, "HTTPRecord must error for invalid request body JSON")

	err = callRecord(t, http.MethodPost, "", nil)
	require.Error(t, err, "HTTPRecord must error for invalid stored BodyParams JSON")

	existingMockBadParams.Routes[""]["ABC"] = []HTTPResponse{
		{
			Headers:    map[string][]string{contentType: {applicationJSON}},
			BodyParams: `{invalid params`,
			Data:       json.RawMessage(`{}`),
		},
	}
	mockData, err = json.Marshal(existingMockBadParams)
	require.NoError(t, err, "Marshal must not error")
	require.NoError(t, os.WriteFile(filePath, mockData, 0o644), "WriteFile must not error")

	err = callRecord(t, "ABC", "", nil)
	require.ErrorContains(t, err, "unhandled request method")

	existingMockBadParams.Routes[""][http.MethodPost] = []HTTPResponse{
		{
			Headers:    map[string][]string{contentType: {"ABC"}},
			BodyParams: `{}`,
			Data:       json.RawMessage(`{}`),
		},
	}
	mockData, err = json.Marshal(existingMockBadParams)
	require.NoError(t, err, "Marshal must not error")
	require.NoError(t, os.WriteFile(filePath, mockData, 0o644), "WriteFile must not error")

	moockResponse := &http.Response{
		Request: &http.Request{
			Method: http.MethodPost,
			Header: http.Header{contentType: {"ABC"}},
			URL:    &url.URL{},
		},
	}
	err = HTTPRecord(moockResponse, service, content, 4)
	require.ErrorContains(t, err, "unhandled content type")

	mockData, err = json.Marshal(&VCRMock{
		Routes: map[string]map[string][]HTTPResponse{
			"/test/unknown-shape": {
				http.MethodPost: {{
					Headers:    map[string][]string{contentType: {applicationJSON}},
					BodyParams: `null`,
					Data:       json.RawMessage(`{}`),
				}},
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filePath, mockData, 0o644))

	err = callRecord(t, http.MethodPost, "/test/unknown-shape", []byte(`null`))
	require.ErrorIs(t, err, errUnsupportedJSONBodyShape)

	mockData, err = json.Marshal(&VCRMock{
		Routes: map[string]map[string][]HTTPResponse{
			"/test/array-err": {
				http.MethodPost: {
					{
						Headers:    map[string][]string{contentType: {applicationJSON}},
						BodyParams: `[invalid`,
						Data:       json.RawMessage(`[]`),
					},
				},
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filePath, mockData, 0o644))
	require.Error(t, callRecord(t, http.MethodPost, "/test/array-err", []byte(`[invalid`)), "HTTPRecord must error for invalid array JSON")

	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filePath, mockData, 0o644))
	require.Error(t, callRecord(t, http.MethodPost, "/test/array-err", []byte(`[{}]`)), "HTTPRecord must error for invalid array JSON")

	// Cases share the recorded mock file and run in order
	t.Run("credentials and session secrets are filtered and replay still matches", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filePath, []byte(`{"routes": null}`), 0o644), "WriteFile must not error")

		// CREDS stands in for each request's credentials, which differ between recording, recording again and replay
		withCredentials := func(s, label string) string { return strings.ReplaceAll(s, "CREDS", label) }
		tcs := []struct {
			name       string
			method     string
			path       string
			query      string
			header     map[string]string
			body       string
			response   string
			wantQuery  string
			wantBody   string
			wantHeader http.Header
			replay     string
		}{
			{
				name:   "query and header credentials",
				method: http.MethodGet,
				path:   "/v1/account/apikeys",
				query:  "AccessKeyId=CREDS-access-key-id&Signature=CREDS-query-signature&SignatureMethod=HmacSHA256&symbol=BTCUSDT",
				header: map[string]string{
					"Authorization":        "Bearer CREDS-bearer-token",
					"Ok-Access-Key":        "CREDS-header-key",
					"Ok-Access-Passphrase": "CREDS-header-passphrase",
					"Ok-Access-Sign":       "CREDS-header-signature",
					"Ok-Access-Timestamp":  "2026-12-08T00:00:00.000Z",
				},
				response:  `{"code":"0","data":[{"apiKey":"CREDS-response-key","label":"desk","passphrase":"CREDS-response-passphrase","perm":"read_only","secretKey":"CREDS-response-secret"}]}`,
				wantQuery: "AccessKeyId=&Signature=&SignatureMethod=HmacSHA256&symbol=BTCUSDT",
				wantHeader: http.Header{
					"Authorization":        {""},
					"Ok-Access-Key":        {""},
					"Ok-Access-Passphrase": {""},
					"Ok-Access-Sign":       {""},
					"Ok-Access-Timestamp":  {"2026-12-08T00:00:00.000Z"},
				},
				replay: `{"code":"0","data":[{"apiKey":"redacted","label":"desk","passphrase":"redacted","perm":"read_only","secretKey":"redacted"}]}`,
			},
			{
				name:       "JSON body credentials echoed in an error reply",
				method:     http.MethodPost,
				path:       "/v1/private/get-order-detail",
				header:     map[string]string{contentType: applicationJSON},
				body:       `{"api_key":"CREDS-body-key","id":11,"method":"private/get-order-detail","nonce":1700000000000,"params":{"order_id":"1234"},"sig":"CREDS-body-signature"}`,
				response:   `{"code":10002,"id":11,"message":"UNAUTHORIZED","original":"{\"api_key\":\"CREDS-body-key\",\"id\":11,\"method\":\"private/get-order-detail\",\"nonce\":1700000000000,\"params\":{\"order_id\":\"1234\"},\"sig\":\"CREDS-body-signature\"}"}`,
				wantBody:   `{"api_key":"redacted","id":11,"method":"private/get-order-detail","nonce":1700000000000,"params":{"order_id":"1234"},"sig":"redacted"}`,
				wantHeader: http.Header{contentType: {applicationJSON}},
				replay:     `{"code":10002,"id":11,"message":"UNAUTHORIZED","original":"{\"api_key\":\"redacted\",\"id\":11,\"method\":\"private/get-order-detail\",\"nonce\":1700000000000,\"params\":{\"order_id\":\"1234\"},\"sig\":\"redacted\"}"}`,
			},
			{
				name:       "JSON body credentials in a nested object and a string",
				method:     http.MethodPost,
				path:       "/api/v5/users/subaccount/apikey",
				header:     map[string]string{contentType: applicationJSON},
				body:       `{"label":"desk","options":{"ip":"192.0.2.1","secret":"CREDS-nested-secret"},"settings":"{\"passphrase\":\"CREDS-string-passphrase\",\"perm\":\"read_only\"}"}`,
				response:   `{"code":"0","data":[{"label":"desk"}]}`,
				wantBody:   `{"label":"desk","options":{"ip":"192.0.2.1","secret":"redacted"},"settings":"{\"passphrase\":\"redacted\",\"perm\":\"read_only\"}"}`,
				wantHeader: http.Header{contentType: {applicationJSON}},
				replay:     `{"code":"0","data":[{"label":"desk"}]}`,
			},
			{
				name:       "form body credentials",
				method:     http.MethodPost,
				path:       "/v2/supplement/user_info_account.do",
				header:     map[string]string{contentType: applicationURLEncoded},
				body:       "api_key=CREDS-form-key&currency=btc&sign=CREDS-form-signature&timestamp=1700000000000",
				response:   `{"data":{"balance":"1","currency":"btc"},"result":"true"}`,
				wantBody:   "api_key=&currency=btc&sign=&timestamp=1700000000000",
				wantHeader: http.Header{contentType: {applicationURLEncoded}},
				replay:     `{"data":{"balance":"1","currency":"btc"},"result":"true"}`,
			},
			{
				name:   "Bitstamp websocket token",
				method: http.MethodPost,
				path:   "/api/v2/websockets_token/",
				header: map[string]string{
					contentType:        applicationURLEncoded,
					"X-Auth":           "BITSTAMP CREDS-bitstamp-key",
					"X-Auth-Nonce":     "nonce-1",
					"X-Auth-Signature": "CREDS-bitstamp-signature",
				},
				response: `{"token":"CREDS-session-token","user_id":42,"valid_sec":60}`,
				wantHeader: http.Header{
					contentType:        {applicationURLEncoded},
					"X-Auth":           {""},
					"X-Auth-Nonce":     {"nonce-1"},
					"X-Auth-Signature": {""},
				},
				replay: `{"token":"redacted","user_id":42,"valid_sec":60}`,
			},
			{
				name:       "LBank subscribe key",
				method:     http.MethodPost,
				path:       "/v2/subscribe/get_key.do",
				header:     map[string]string{contentType: applicationURLEncoded},
				body:       "api_key=CREDS-lbank-key&sign=CREDS-lbank-signature&timestamp=1700000000000",
				response:   `{"data":"CREDS-subscribe-key","error_code":0,"result":"true","ts":1700000000000}`,
				wantBody:   "api_key=&sign=&timestamp=1700000000000",
				wantHeader: http.Header{contentType: {applicationURLEncoded}},
				replay:     `{"data":"redacted","error_code":0,"result":"true","ts":1700000000000}`,
			},
			{
				name:   "KuCoin private websocket token",
				method: http.MethodPost,
				path:   "/api/v1/bullet-private",
				header: map[string]string{
					contentType:          applicationJSON,
					"Kc-Api-Key":         "CREDS-kucoin-key",
					"Kc-Api-Key-Version": "3",
					"Kc-Api-Passphrase":  "CREDS-kucoin-passphrase",
					"Kc-Api-Sign":        "CREDS-kucoin-signature",
				},
				body:     `{}`,
				response: `{"code":"200000","data":{"instanceServers":[{"endpoint":"wss://ws-api.example.com/","pingInterval":18000}],"token":"CREDS-bullet-token"}}`,
				wantBody: `{}`,
				wantHeader: http.Header{
					contentType:          {applicationJSON},
					"Kc-Api-Key":         {""},
					"Kc-Api-Key-Version": {"3"},
					"Kc-Api-Passphrase":  {""},
					"Kc-Api-Sign":        {""},
				},
				replay: `{"code":"200000","data":{"instanceServers":[{"endpoint":"wss://ws-api.example.com/","pingInterval":18000}],"token":"redacted"}}`,
			},
			{
				name:   "Kraken websocket token",
				method: http.MethodPost,
				path:   "/0/private/GetWebSocketsToken",
				header: map[string]string{
					contentType: applicationURLEncoded,
					"Api-Key":   "CREDS-kraken-key",
					"Api-Sign":  "CREDS-kraken-signature",
				},
				body:     "nonce=1700000000000",
				response: `{"error":[],"result":{"expires":900,"token":"CREDS-kraken-token"}}`,
				wantBody: "nonce=1700000000000",
				wantHeader: http.Header{
					contentType: {applicationURLEncoded},
					"Api-Key":   {""},
					"Api-Sign":  {""},
				},
				replay: `{"error":[],"result":{"expires":900,"token":"redacted"}}`,
			},
			{
				name:   "currency named token or key on another path",
				method: http.MethodGet,
				path:   "/v5/asset/coin/query-info",
				query:  "coin=USDT",
				header: map[string]string{
					"X-Bapi-Api-Key":   "CREDS-bybit-key",
					"X-Bapi-Sign":      "CREDS-bybit-signature",
					"X-Bapi-Timestamp": "1700000000000",
				},
				response:  `{"result":{"continuationToken":"page-2","rows":[{"coin":"USDT","key":"USDT","marginToken":"USDT","token":"USDT"}]},"retCode":0}`,
				wantQuery: "coin=USDT",
				wantHeader: http.Header{
					"X-Bapi-Api-Key":   {""},
					"X-Bapi-Sign":      {""},
					"X-Bapi-Timestamp": {"1700000000000"},
				},
				replay: `{"result":{"continuationToken":"page-2","rows":[{"coin":"USDT","key":"USDT","marginToken":"USDT","token":"USDT"}]},"retCode":0}`,
			},
		}

		for _, tc := range tcs {
			for _, label := range []string{"recorded", "rerecorded"} {
				parsed, err := url.Parse("https://api.example.com" + tc.path + "?" + withCredentials(tc.query, label))
				require.NoErrorf(t, err, "url.Parse must not error for %s", tc.name)
				req := &http.Request{Method: tc.method, URL: parsed, Header: http.Header{}}
				for name, value := range tc.header {
					req.Header.Set(name, withCredentials(value, label))
				}
				if body := withCredentials(tc.body, label); body != "" {
					req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }
				}
				err = HTTPRecord(&http.Response{Request: req}, service, []byte(withCredentials(tc.response, label)), 0)
				require.NoErrorf(t, err, "HTTPRecord must not error for %s", tc.name)
			}
		}

		recording, err := os.ReadFile(filePath)
		require.NoError(t, err, "ReadFile must not error")
		assert.NotContains(t, string(recording), "recorded-", "the recording should hold no credentials or session secrets")
		var vcr VCRMock
		require.NoError(t, json.Unmarshal(recording, &vcr), "Unmarshal must not error")
		for _, tc := range tcs {
			entries := vcr.Routes[tc.path][tc.method]
			require.Lenf(t, entries, 1, "recording %s again must replace its entry", tc.name)
			assert.Equalf(t, tc.wantQuery, entries[0].QueryString, "the query string of %s should be recorded without credentials", tc.name)
			assert.Equalf(t, tc.wantBody, entries[0].BodyParams, "the body of %s should be recorded without credentials", tc.name)
			assert.Equalf(t, map[string][]string(tc.wantHeader), entries[0].Headers, "the headers of %s should be recorded without credentials", tc.name)
		}

		serverURL, client, err := NewVCRServer(filePath)
		require.NoError(t, err, "NewVCRServer must not error")
		for _, tc := range tcs {
			t.Run(tc.name, func(t *testing.T) {
				target := serverURL + tc.path
				if tc.query != "" {
					target += "?" + withCredentials(tc.query, "replayed")
				}
				req, err := http.NewRequestWithContext(t.Context(), tc.method, target, strings.NewReader(withCredentials(tc.body, "replayed")))
				require.NoError(t, err, "NewRequestWithContext must not error")
				for name, value := range tc.header {
					req.Header.Set(name, withCredentials(value, "replayed"))
				}
				resp, err := client.Do(req)
				require.NoError(t, err, "Do must not error")
				body, err := io.ReadAll(resp.Body)
				assert.NoError(t, resp.Body.Close(), "Close should not error")
				require.NoError(t, err, "ReadAll must not error")
				require.Equal(t, http.StatusOK, resp.StatusCode, "replay must find the recorded response")
				assert.JSONEq(t, tc.replay, string(body), "replay should return the recorded response")
			})
		}
	})
}

func TestIsExcluded(t *testing.T) {
	t.Parallel()
	tcs := []struct {
		name        string
		key         string
		excluded    []string
		hasExcluded bool
	}{
		{name: "exact match", key: "real_name", excluded: []string{"real_name"}, hasExcluded: true},
		{name: "case insensitive uppercase", key: "REAL_NAME", excluded: []string{"real_name"}, hasExcluded: true},
		{name: "case insensitive mixed", key: "Real_Name", excluded: []string{"real_name"}, hasExcluded: true},
		{name: "no match", key: "currency", excluded: []string{"real_name", "apiKey"}, hasExcluded: false},
		{name: "empty excluded list", key: "real_name", excluded: []string{}, hasExcluded: false},
		{name: "nil excluded list", key: "real_name", excluded: nil, hasExcluded: false},
		{name: "match in middle of list", key: "user", excluded: []string{"bsb", "user", "name"}, hasExcluded: true},
		{name: "empty key no match", key: "", excluded: []string{"real_name"}, hasExcluded: false},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.hasExcluded, IsExcluded(tc.key, tc.excluded), "IsExcluded should return %v for key %q", tc.hasExcluded, tc.key)
		})
	}
}

func TestIsCredentialName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		names []string
		want  bool
	}{
		{
			name:  "header names",
			names: []string{"X-Mbx-Apikey", "X-BAPI-API-KEY", "X-BAPI-SIGN", "OK-ACCESS-KEY", "OK-ACCESS-SIGN", "OK-ACCESS-PASSPHRASE", "KC-API-KEY", "KC-API-SIGN", "KC-API-PASSPHRASE", "API-Key", "API-Sign", "APIKey", "Authorization", "X-Auth-Signature", "X-Gemini-Apikey", "X-Gemini-Signature", "btse-sign"},
			want:  true,
		},
		{
			name:  "parameter and field names",
			names: []string{"AccessKeyId", "Signature", "signature", "sign", "sig", "key", "KEY", "api_key", "apiKey", "apiSecret", "secretKey", "listenKey", "subscribeKey", "client_secret", "public_key", "proof_id_signature", "passphrase", "password", "access_token", "accessToken", "refresh_token", "X-Amz-Credential", "X-Amz-Signature"},
			want:  true,
		},
		{
			name:  "names matched as written apart from case",
			names: []string{"Authent", "AUTHENT", "btse-api", "client_id", "CLIENT_ID", "proof_id", "tfa", "X-Auth", "x-auth", "X-User", "X-USER"},
			want:  true,
		},
		{
			name:  "other names",
			names: []string{"", "clientId", "client-id", "clientOid", "token", "marginToken", "quote_token", "continuationToken", "token_type", "KC-API-KEY-VERSION", "X-BAPI-SIGN-TYPE", "SignatureMethod", "SignatureVersion", "signTimestamp", "X-Auth-Nonce", "X-Gemini-Payload", "X-User-Agent", "Authentication", "keys", "nonce", "timestamp", "symbol", "name", "user"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, name := range tc.names {
				assert.Equalf(t, tc.want, isCredentialName(name), "isCredentialName should return %t for %q", tc.want, name)
			}
		})
	}
}

func TestFilterJSONDocument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		document string
		excluded *Exclusion
		want     string
		wantErr  error
	}{
		{
			name:     "credentials at any depth",
			document: `{"api_key":"placeholder-api-key","nonce":1700000000000,"params":{"order_id":"1234","sig":"placeholder-signature"},"sig":"placeholder-signature"}`,
			want:     `{"api_key":"redacted","nonce":1700000000000,"params":{"order_id":"1234","sig":"redacted"},"sig":"redacted"}`,
		},
		{
			name:     "array of objects",
			document: `[{"apiKey":"placeholder-api-key","symbol":"BTC_USDT"},{"symbol":"ETH_USDT"}]`,
			want:     `[{"apiKey":"redacted","symbol":"BTC_USDT"},{"symbol":"ETH_USDT"}]`,
		},
		{
			name:     "JSON object in a string field",
			document: `{"settings":"{\"perm\":\"read_only\",\"passphrase\":\"placeholder-passphrase\"}"}`,
			want:     `{"settings":"{\"passphrase\":\"redacted\",\"perm\":\"read_only\"}"}`,
		},
		{
			name:     "JSON array in a string field",
			document: `{"orders":"[{\"sign\":\"placeholder-sign\",\"symbol\":\"BTC_USDT\"}]"}`,
			want:     `{"orders":"[{\"sign\":\"redacted\",\"symbol\":\"BTC_USDT\"}]"}`,
		},
		{
			name:     "key alone naming a stored file",
			document: `{"apiKey":"placeholder-api-key","key":"otc_temp/certificate.pdf"}`,
			want:     `{"apiKey":"redacted","key":"otc_temp/certificate.pdf"}`,
		},
		{
			name:     "names in the exclusion list",
			document: `{"currency":"btc","user":"placeholder-user"}`,
			excluded: &Exclusion{Variables: []string{"user"}},
			want:     `{"currency":"btc","user":""}`,
		},
		{
			name:     "surrounding whitespace",
			document: " {\"sign\":\"placeholder-sign\"}\n",
			want:     `{"sign":"redacted"}`,
		},
		{
			name:     "document without credentials is kept as sent",
			document: `{ "symbol": "BTC_USDT", "clientId": "order-1", "token": "USDT", "memo": "{not json" }`,
			want:     `{ "symbol": "BTC_USDT", "clientId": "order-1", "token": "USDT", "memo": "{not json" }`,
		},
		{name: "text that is not JSON", document: "currency=btc&amount=1", want: "currency=btc&amount=1"},
		{name: "empty document"},
		{name: "truncated object", document: `{"api_key":"placeholder-api-key"`, wantErr: errInvalidJSONDocument},
		{name: "truncated array", document: `[{"sign":`, wantErr: errInvalidJSONDocument},
		{name: "trailing content", document: `{"sign":"placeholder-sign"}{"sign":"placeholder-sign"}`, wantErr: errInvalidJSONDocument},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			excluded := tc.excluded
			if excluded == nil {
				excluded = new(Exclusion)
			}
			got, err := filterJSONDocument(tc.document, excluded)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr, "filterJSONDocument must return the expected error")
				assert.Empty(t, got, "filterJSONDocument should return no document with an error")
				return
			}
			require.NoError(t, err, "filterJSONDocument must not error")
			assert.Equal(t, tc.want, got, "filterJSONDocument should return the expected document")
		})
	}
}

func TestGetJSONBodyShape(t *testing.T) {
	t.Parallel()
	tcs := []struct {
		name  string
		input string
		want  jsonBodyShape
	}{
		{name: "array", input: `[1,2,3]`, want: jsonBodyArray},
		{name: "object", input: `{"a":"b"}`, want: jsonBodyObject},
		{name: "empty string", input: "", want: jsonBodyUnknown},
		{name: "non-json string", input: "not json", want: jsonBodyUnknown},
		{name: "untrimmed array", input: "  [", want: jsonBodyUnknown},
		{name: "untrimmed object", input: "  {", want: jsonBodyUnknown},
		{name: "null literal", input: "null", want: jsonBodyUnknown},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, getJSONBodyShape(tc.input), "getJSONBodyShape should return correct shape")
		})
	}
}

func TestCheckResponsePayloadTrailingData(t *testing.T) {
	t.Parallel()

	items, err := getExcludedItems()
	require.NoError(t, err, "getExcludedItems must not error")

	data, err := CheckResponsePayload([]byte(`[{"symbol":"BTC_USDT"}]""`), items, 5)
	require.NoError(t, err, "CheckResponsePayload must not error with trailing payload data")
	assert.JSONEq(t, `[{"symbol":"BTC_USDT"}]`, string(data), "CheckResponsePayload should preserve the leading valid JSON value")
}

func TestCheckResponsePayloadUnexpectedTrailingData(t *testing.T) {
	t.Parallel()

	items, err := getExcludedItems()
	require.NoError(t, err, "getExcludedItems must not error")

	_, err = CheckResponsePayload([]byte(`[{"symbol":"BTC_USDT"}]{"extra":true}`), items, 5)
	require.ErrorIs(t, err, errUnexpectedTrailingJSON, "CheckResponsePayload must reject unexpected trailing JSON data")
}

func TestDecodeLeadingJSONValue(t *testing.T) {
	t.Parallel()

	t.Run("invalid json", func(t *testing.T) {
		t.Parallel()
		var v any
		require.Error(t, decodeLeadingJSONValue([]byte(`not-json`), &v), "decodeLeadingJSONValue must return a JSON syntax error")
	})

	tcs := []struct {
		name         string
		input        []byte
		wantErr      error
		wantAnyError bool
	}{
		{name: "valid json no trailing", input: []byte(`[{"symbol":"BTC_USDT"}]`)},
		{name: "trailing empty string", input: []byte(`[{"symbol":"BTC_USDT"}]""`)},
		{name: "trailing whitespace then empty string", input: []byte(`[{"symbol":"BTC_USDT"}]   ""`)},
		{name: "trailing non-empty string", input: []byte(`[{"symbol":"BTC_USDT"}]"extra"`), wantErr: errUnexpectedTrailingJSON},
		{name: "trailing empty string then extra object", input: []byte(`[{"symbol":"BTC_USDT"}]""{"extra":true}`), wantErr: errUnexpectedTrailingJSON},
		{name: "trailing empty string then malformed trailing json", input: []byte(`[{"symbol":"BTC_USDT"}]""{`), wantAnyError: true},
		{name: "unexpected trailing object", input: []byte(`[{"symbol":"BTC_USDT"}]{"extra":true}`), wantErr: errUnexpectedTrailingJSON},
		{name: "unexpected trailing value", input: []byte(`{"a":1}null`), wantErr: errUnexpectedTrailingJSON},
		{name: "malformed trailing json", input: []byte(`{"a":1}{`), wantAnyError: true},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var v any
			err := decodeLeadingJSONValue(tc.input, &v)
			switch {
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr, "decodeLeadingJSONValue must return expected error")
			case tc.wantAnyError:
				require.Error(t, err, "decodeLeadingJSONValue must error")
			default:
				require.NoError(t, err, "decodeLeadingJSONValue must not error")
			}
		})
	}
}
