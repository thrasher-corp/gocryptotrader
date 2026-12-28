package mock

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

type responsePayload struct {
	Price    float64 `json:"price"`
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

const (
	queryString = "currency=btc&command=getprice"
	testFile    = "test.json"
)

func TestNewVCRServer(t *testing.T) {
	_, err := NewVCRServer("")
	assert.ErrorIs(t, err, errJSONMockFilePathRequired)

	// Set up mock data
	test1 := VCRMock{
		Routes: make(map[string]map[string][]HTTPResponse),
	}
	test1.Routes["/test"] = make(map[string][]HTTPResponse)

	rp, err := json.Marshal(responsePayload{
		Price:    8000.0,
		Amount:   1,
		Currency: "bitcoin",
	})
	require.NoError(t, err, "Marshal must not error")

	testValue := HTTPResponse{Data: rp, QueryString: queryString, BodyParams: queryString}
	test1.Routes["/test"][http.MethodGet] = []HTTPResponse{testValue}

	payload, err := json.Marshal(test1)
	require.NoError(t, err, "Marshal must not error")

	err = os.WriteFile(testFile, payload, os.ModePerm)
	require.NoError(t, err, "WriteFile must not error")

	server, err := NewVCRServer(testFile)
	require.NoError(t, err, "NewVCRServer must not error")
	t.Cleanup(server.Close)

	err = common.SetHTTPClient(server.Client()) // Set common package global HTTP Client
	require.NoError(t, err)

	_, err = common.SendHTTPRequest(t.Context(),
		http.MethodGet,
		"http://localhost:300/somethingElse?"+queryString,
		nil,
		bytes.NewBufferString(""), true)
	var netErr *net.OpError
	assert.ErrorAs(t, err, &netErr, "SendHTTPRequest should return a net.OpError for an invalid host")

	// Expected good outcome
	r, err := common.SendHTTPRequest(t.Context(),
		http.MethodGet,
		server.URL,
		nil,
		bytes.NewBufferString(""), true)
	assert.NoError(t, err, "SendHTTPRequest should not error")
	assert.Contains(t, string(r), "404 page not found", "SendHTTPRequest return should only contain 404")

	r, err = common.SendHTTPRequest(t.Context(),
		http.MethodGet,
		server.URL+"/test?"+queryString,
		nil,
		bytes.NewBufferString(""), true)
	assert.NoError(t, err, "SendHTTPRequest should not error")

	var res responsePayload
	err = json.Unmarshal(r, &res)
	assert.NoError(t, err, "Unmarshal should not error")
	assert.Equalf(t, 8000.0, res.Price, "response error expected 8000 but received: %f", res.Price)
	assert.Equalf(t, 1.0, res.Amount, "response error expected 1 but received: %f", res.Amount)
	assert.Equalf(t, "bitcoin", res.Currency, "response error expected \"bitcoin\" but received: %s", res.Currency)

	// clean up test.json file
	err = os.Remove(testFile)
	require.NoError(t, err, "Remove testFile must not error")

	// The test runs serially, as this case changes the working directory
	t.Run("creates a missing recording", func(t *testing.T) {
		t.Chdir(t.TempDir())
		for _, tc := range []struct {
			name string
			path string
		}{
			{name: "bare file name", path: "http.json"},
			{name: "nested path", path: filepath.Join("testdata", "nested", "http.json")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				server, err := NewVCRServer(tc.path)
				require.NoError(t, err, "NewVCRServer must not error for a missing recording")
				t.Cleanup(server.Close)
				recording, err := os.ReadFile(tc.path)
				require.NoError(t, err, "ReadFile must find the recording NewVCRServer created")
				var created VCRMock
				require.NoError(t, json.Unmarshal(recording, &created), "Unmarshal must decode the created recording")
				assert.Empty(t, created.Routes, "NewVCRServer should create an empty recording")

				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, http.NoBody)
				require.NoError(t, err, "NewRequestWithContext must not error")
				resp, err := server.Client().Do(req)
				require.NoError(t, err, "Do must reach the server")
				assert.NoError(t, resp.Body.Close(), "Close should not error")
				assert.Equal(t, http.StatusNotFound, resp.StatusCode, "the server should answer from the empty recording with not found")
			})
		}
	})

	t.Run("recording path through a file", func(t *testing.T) {
		notADirectory := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(notADirectory, nil, 0o600), "WriteFile must not error")
		_, err := NewVCRServer(filepath.Join(notADirectory, "http.json"))
		assert.Error(t, err, "NewVCRServer should error for a recording path through a file")
	})

	t.Run("existing recording that cannot be read", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "http.json")
		const kept = `{"routes":{"/kept":{}}}`
		require.NoError(t, os.WriteFile(path, []byte(kept), 0o200), "WriteFile must not error")
		t.Cleanup(func() { assert.NoError(t, os.Chmod(path, 0o600), "Chmod should not error") })
		if _, err := os.ReadFile(path); err == nil {
			t.Skip("file permissions cannot stop this user reading the recording")
		}
		_, err := NewVCRServer(path)
		assert.ErrorIs(t, err, fs.ErrPermission, "NewVCRServer should return the error reading the recording")
		require.NoError(t, os.Chmod(path, 0o600), "Chmod must not error")
		recording, err := os.ReadFile(path)
		require.NoError(t, err, "ReadFile must not error")
		assert.JSONEq(t, kept, string(recording), "NewVCRServer should leave a recording it cannot read unchanged")
	})

	t.Run("missing recording in a directory it cannot write", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Chmod(dir, 0o500), "Chmod must not error")
		t.Cleanup(func() { assert.NoError(t, os.Chmod(dir, 0o700), "Chmod should not error") })
		if probe, err := os.CreateTemp(dir, "probe"); err == nil {
			assert.NoError(t, probe.Close(), "Close should not error")
			t.Skip("file permissions cannot stop this user writing to the directory")
		}
		path := filepath.Join(dir, "http.json")
		_, err := NewVCRServer(path)
		assert.ErrorIs(t, err, fs.ErrPermission, "NewVCRServer should return the error creating the recording")
		assert.ErrorContains(t, err, fmt.Sprintf("error creating mock recording %q", path), "NewVCRServer should name the recording it cannot create")
	})

	t.Run("recording that is not JSON", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "http.json")
		require.NoError(t, os.WriteFile(path, []byte("{"), 0o600), "WriteFile must not error")
		_, err := NewVCRServer(path)
		assert.ErrorContains(t, err, "not valid JSON", "NewVCRServer should error for a recording that is not JSON")
	})

	t.Run("recording of the wrong shape", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "http.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"routes":5}`), 0o600), "WriteFile must not error")
		_, err := NewVCRServer(path)
		assert.ErrorContains(t, err, fmt.Sprintf("error decoding mock recording %q", path), "NewVCRServer should name the recording it cannot decode")
	})
}

func TestRegisterHandlerAndMatching(t *testing.T) {
	t.Parallel()
	type payloadAndQuery struct {
		name          string
		method        string
		contentType   string
		requestBody   string
		geminiPayload string
		bodyParams    string
		queryString   string
	}
	tcs := []*payloadAndQuery{
		{
			name:        "post_application_json_array_body",
			method:      http.MethodPost,
			contentType: applicationJSON,
			requestBody: `[{"coin":"btc","amount":1},{"coin":"eth","amount":2}]`,
			bodyParams:  `[{"coin":"btc","amount":1},{"coin":"eth","amount":2}]`,
		},
		{
			name:        "post_application_json_array_of_strings",
			method:      http.MethodPost,
			contentType: applicationJSON,
			requestBody: `["1","2"]`,
			bodyParams:  `["1","2"]`,
		},
		{
			name:          "post_text_plain_array_body",
			method:        http.MethodPost,
			contentType:   textPlain,
			requestBody:   "",
			geminiPayload: `[{"coin":"btc","amount":1},{"coin":"eth","amount":2}]`,
			bodyParams:    `[{"coin":"btc","amount":1},{"coin":"eth","amount":2}]`,
		},
		{
			name:        "put_application_json_object",
			method:      http.MethodPut,
			contentType: applicationJSON,
			requestBody: `{"currency":"btc"}`,
			bodyParams:  `{"currency":"btc"}`,
		},
		{
			name:        "patch_application_json_object",
			method:      http.MethodPatch,
			contentType: applicationJSON,
			requestBody: `{"currency":"btc"}`,
			bodyParams:  `{"currency":"btc"}`,
		},
		{
			name:        "post_application_json_object_with_nested_values",
			method:      http.MethodPost,
			contentType: applicationJSON,
			requestBody: `{"currencies":["btc","eth"],"settings":{"enabled":true}}`,
			bodyParams:  `{"currencies":["btc","eth"],"settings":{"enabled":true}}`,
		},
		{
			name:        "delete_query_string",
			method:      http.MethodDelete,
			queryString: "currency=btc&amount=1",
		},
		{
			name:        "post_application_x-www-form-urlencoded",
			method:      http.MethodPost,
			contentType: applicationURLEncoded,
			requestBody: "currency=btc&amount=1",
			bodyParams:  "currency=btc&amount=1",
		},
		{
			name:        "post_empty_content-type_query_string",
			method:      http.MethodPost,
			queryString: "currency=btc",
		},
		{
			name:        "post_application_json_object_with_credentials",
			method:      http.MethodPost,
			contentType: applicationJSON,
			requestBody: `{"api_key":"replayed-api-key","params":{"order_id":"1234","sig":"replayed-signature"},"sig":"replayed-signature"}`,
			bodyParams:  `{"api_key":"redacted","params":{"order_id":"1234","sig":"redacted"},"sig":"redacted"}`,
		},
		{
			name:        "post_application_json_object_with_credentials_in_a_json_string",
			method:      http.MethodPost,
			contentType: applicationJSON,
			requestBody: `{"settings":"{\"perm\":\"read_only\",\"passphrase\":\"replayed-passphrase\"}"}`,
			bodyParams:  `{"settings":"{\"passphrase\":\"redacted\",\"perm\":\"read_only\"}"}`,
		},
		{
			name:        "post_application_json_array_with_credentials",
			method:      http.MethodPost,
			contentType: applicationJSON,
			requestBody: `[{"apiKey":"replayed-api-key","symbol":"BTC_USDT"}]`,
			bodyParams:  `[{"apiKey":"redacted","symbol":"BTC_USDT"}]`,
		},
		{
			name:        "post_application_x-www-form-urlencoded_with_credentials",
			method:      http.MethodPost,
			contentType: applicationURLEncoded,
			requestBody: "api_key=replayed-api-key&currency=btc&sign=replayed-sign",
			bodyParams:  "api_key=&currency=btc&sign=",
		},
		{
			name:          "post_text_plain_object_with_credentials",
			method:        http.MethodPost,
			contentType:   textPlain,
			geminiPayload: `{"apiKey":"replayed-api-key","nonce":"1700000000001","params":{"secret":"replayed-secret","symbol":"btcusd"},"request":"/v1/account/transfer"}`,
			bodyParams:    `{"apiKey":"redacted","nonce":"1700000000000","params":{"secret":"redacted","symbol":"btcusd"},"request":"/v1/account/transfer"}`,
		},
		{
			name:          "post_text_plain_object_with_an_object_under_a_credential_name",
			method:        http.MethodPost,
			contentType:   textPlain,
			geminiPayload: `{"nonce":"1700000000001","params":{"signature":{"value":"replayed-signature"},"symbol":"btcusd"},"request":"/v1/account/transfer"}`,
			bodyParams:    `{"nonce":"1700000000000","params":{"signature":null,"symbol":"btcusd"},"request":"/v1/account/transfer"}`,
		},
	}

	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mux := http.NewServeMux()
			RegisterHandler("/array-shape", map[string][]HTTPResponse{
				tc.method: {
					{
						Headers: http.Header{
							contentType: {tc.contentType},
						},
						QueryString: tc.queryString,
						BodyParams:  tc.bodyParams,
						Data:        json.RawMessage(fmt.Sprintf(`{"match":%q}`, tc.method)),
					},
				},
			}, mux)

			srv := httptest.NewTestServer(t, mux)
			client := srv.Client()

			req, err := http.NewRequestWithContext(t.Context(),
				tc.method,
				srv.URL+"/array-shape"+"?"+tc.queryString,
				strings.NewReader(tc.requestBody))
			require.NoError(t, err)
			req.Header.Set(contentType, tc.contentType)
			if tc.geminiPayload != "" {
				req.Header.Set("X-Gemini-Payload", base64.StdEncoding.EncodeToString([]byte(tc.geminiPayload)))
			}
			if tc.contentType != "" {
				req.Header.Set(contentType, tc.contentType)
			}

			resp, err := client.Do(req)
			require.NoError(t, err)
			t.Cleanup(func() {
				require.NoError(t, resp.Body.Close())
			})
			require.Equal(t, http.StatusOK, resp.StatusCode)

			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.JSONEq(t, fmt.Sprintf(`{"match":%q}`, tc.method), strings.TrimSpace(string(body)))
		})
	}
}

func TestMatchAndGetResponseJSONSlice(t *testing.T) {
	t.Parallel()

	type reqAndMockBody struct {
		name       string
		mockBody   string
		request    []url.Values
		wantErr    bool
		wantResult string
	}
	tcs := []*reqAndMockBody{
		{
			name:     "match_array_payload",
			mockBody: `[{"coin":"btc","amount":1},{"coin":"eth","amount":2}]`,
			request: []url.Values{
				{
					"coin":   {"btc"},
					"amount": {"1"},
				},
				{
					"coin":   {"eth"},
					"amount": {"2"},
				},
			},
			wantResult: `{"match":"array"}`,
		},
		{
			name:     "erroring_match_array_payload",
			mockBody: `[{"coin":"btc","amount":1},{"coin":"eth","amount":2]`,
			request: []url.Values{
				{
					"coin":   {"btc"},
					"amount": {"1"},
				},
				{
					"coin":   {"eth"},
					"amount": {"2"},
				},
			},
			wantErr: true,
		},
		{
			name:     "match_array_payload_recorded_with_credentials",
			mockBody: `[{"apiKey":"recorded-api-key","coin":"btc"}]`,
			request: []url.Values{
				{
					"apiKey": {"replayed-api-key"},
					"coin":   {"btc"},
				},
			},
			wantResult: `{"match":"array"}`,
		},
		{
			name:     "no_match_array_payload",
			mockBody: `[{"coin":"btc","amount":1},{"coin":"eth","amount":2}]`,
			request: []url.Values{
				{
					"coin":   {"btc"},
					"amount": {"10"},
				},
				{
					"coin":   {"eth"},
					"amount": {"20"},
				},
			},
			wantErr: true,
		},
	}

	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mockData := []HTTPResponse{
				{
					BodyParams: tc.mockBody,
					Data:       json.RawMessage(`{"match":"array"}`),
				},
			}

			got, err := MatchAndGetResponseJSONSlice(mockData, tc.request)
			if tc.wantErr {
				require.ErrorIs(t, err, errNoDataMatched)
				return
			}
			require.NoError(t, err)
			assert.JSONEq(t, tc.wantResult, string(got))
		})
	}
}

func TestMatchAndGetResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		mockData    []HTTPResponse
		requestVals url.Values
		// requestBody is a JSON request body, whose values are derived as the server derives them
		requestBody string
		isQueryData bool
		wantResult  string
		wantErr     error
		decodeError bool
	}{
		{
			name:        "valid JSON with an overflowing number",
			mockData:    []HTTPResponse{{BodyParams: `{"amount":1e1000}`, Data: json.RawMessage(`{"match":"overflow"}`)}},
			requestVals: url.Values{"amount": {"1e1000"}},
			wantErr:     errInvalidJSONDocument,
			decodeError: true,
		},
		{
			name:        "invalid query escape",
			mockData:    []HTTPResponse{{QueryString: "currency=%ZZ", Data: json.RawMessage(`{"match":"invalid"}`)}},
			requestVals: url.Values{"currency": {"%ZZ"}},
			isQueryData: true,
			wantErr:     url.EscapeError("%ZZ"),
		},
		{
			name:        "invalid body escape",
			mockData:    []HTTPResponse{{BodyParams: "currency=%ZZ", Data: json.RawMessage(`{"match":"invalid"}`)}},
			requestVals: url.Values{"currency": {"%ZZ"}},
			wantErr:     url.EscapeError("%ZZ"),
		},
		{
			name:        "query string match",
			mockData:    []HTTPResponse{{QueryString: "currency=btc&amount=1", Data: json.RawMessage(`{"match":"query"}`)}},
			requestVals: url.Values{"currency": {"btc"}, "amount": {"1"}},
			isQueryData: true,
			wantResult:  `{"match":"query"}`,
		},
		{
			name:        "body params match non-json",
			mockData:    []HTTPResponse{{BodyParams: "currency=btc&amount=1", Data: json.RawMessage(`{"match":"body"}`)}},
			requestVals: url.Values{"currency": {"btc"}, "amount": {"1"}},
			isQueryData: false,
			wantResult:  `{"match":"body"}`,
		},
		{
			name:        "json object body with string value",
			mockData:    []HTTPResponse{{BodyParams: `{"currency":"btc"}`, Data: json.RawMessage(`{"match":"string"}`)}},
			requestVals: url.Values{"currency": {"btc"}},
			isQueryData: false,
			wantResult:  `{"match":"string"}`,
		},
		{
			name:        "json object body with bool value",
			mockData:    []HTTPResponse{{BodyParams: `{"active":true}`, Data: json.RawMessage(`{"match":"bool"}`)}},
			requestVals: url.Values{"active": {"true"}},
			isQueryData: false,
			wantResult:  `{"match":"bool"}`,
		},
		{
			name:        "json object body with float64 value",
			mockData:    []HTTPResponse{{BodyParams: `{"amount":1.5}`, Data: json.RawMessage(`{"match":"float"}`)}},
			requestVals: url.Values{"amount": {"1.5"}},
			isQueryData: false,
			wantResult:  `{"match":"float"}`,
		},
		{
			name:        "json object body with nested object value",
			mockData:    []HTTPResponse{{BodyParams: `{"type":"candleSnapshot","req":{"coin":"BTC","interval":"1m","startTime":1,"endTime":2}}`, Data: json.RawMessage(`{"match":"nested object"}`)}},
			requestBody: `{"type":"candleSnapshot","req":{"coin":"BTC","endTime":2,"interval":"1m","startTime":1}}`,
			isQueryData: false,
			wantResult:  `{"match":"nested object"}`,
		},
		{
			name:        "json object body with nested object value returns errNoDataMatched for a string holding its JSON",
			mockData:    []HTTPResponse{{BodyParams: `{"type":"candleSnapshot","req":{"coin":"BTC","interval":"1m","startTime":1,"endTime":2}}`, Data: json.RawMessage(`{"match":"nested object"}`)}},
			requestBody: `{"type":"candleSnapshot","req":"{\"coin\":\"BTC\",\"endTime\":2,\"interval\":\"1m\",\"startTime\":1}"}`,
			isQueryData: false,
			wantErr:     errNoDataMatched,
		},
		{
			name:        "json object body with string value returns errNoDataMatched for a nested object of the same JSON",
			mockData:    []HTTPResponse{{BodyParams: `{"type":"candleSnapshot","req":"{\"coin\":\"BTC\"}"}`, Data: json.RawMessage(`{"match":"string"}`)}},
			requestBody: `{"type":"candleSnapshot","req":{"coin":"BTC"}}`,
			isQueryData: false,
			wantErr:     errNoDataMatched,
		},
		{
			name:        "json object body with reordered and spaced nested object",
			mockData:    []HTTPResponse{{BodyParams: `{ "req": { "endTime": 2, "startTime": 1, "interval": "1m", "coin": "BTC" }, "type": "candleSnapshot" }`, Data: json.RawMessage(`{"match":"reordered"}`)}},
			requestBody: `{"type":"candleSnapshot","req":{"coin":"BTC","endTime":2,"interval":"1m","startTime":1}}`,
			isQueryData: false,
			wantResult:  `{"match":"reordered"}`,
		},
		{
			name:        "json object body with different nested object value returns errNoDataMatched",
			mockData:    []HTTPResponse{{BodyParams: `{"type":"candleSnapshot","req":{"coin":"ETH","interval":"1m","startTime":1,"endTime":2}}`, Data: json.RawMessage(`{"match":"eth"}`)}},
			requestBody: `{"type":"candleSnapshot","req":{"coin":"BTC","endTime":2,"interval":"1m","startTime":1}}`,
			isQueryData: false,
			wantErr:     errNoDataMatched,
		},
		{
			name:        "json object body with nested array value",
			mockData:    []HTTPResponse{{BodyParams: `{"type":"cancel","cancels":[{"a":0,"o":1}]}`, Data: json.RawMessage(`{"match":"nested array"}`)}},
			requestBody: `{"type":"cancel","cancels":[{"a":0,"o":1}]}`,
			isQueryData: false,
			wantResult:  `{"match":"nested array"}`,
		},
		{
			name:        "json object body with nested array value returns errNoDataMatched for a string holding its JSON",
			mockData:    []HTTPResponse{{BodyParams: `{"type":"cancel","cancels":[{"a":0,"o":1}]}`, Data: json.RawMessage(`{"match":"nested array"}`)}},
			requestBody: `{"type":"cancel","cancels":"[{\"a\":0,\"o\":1}]"}`,
			isQueryData: false,
			wantErr:     errNoDataMatched,
		},
		{
			name:        "json object body with null value",
			mockData:    []HTTPResponse{{BodyParams: `{"type":"meta","dex":null}`, Data: json.RawMessage(`{"match":"null"}`)}},
			requestBody: `{"type":"meta","dex":null}`,
			isQueryData: false,
			wantResult:  `{"match":"null"}`,
		},
		{
			name:        "json object body with null value returns errNoDataMatched for the string null",
			mockData:    []HTTPResponse{{BodyParams: `{"type":"meta","dex":null}`, Data: json.RawMessage(`{"match":"null"}`)}},
			requestBody: `{"type":"meta","dex":"null"}`,
			isQueryData: false,
			wantErr:     errNoDataMatched,
		},
		{
			name:        "json object body with nested and null values",
			mockData:    []HTTPResponse{{BodyParams: `{"currencies":["BTC","ETH"],"settings":{"enabled":true},"note":null}`, Data: json.RawMessage(`{"match":"nested"}`)}},
			requestBody: `{"currencies":["BTC","ETH"],"settings":{"enabled":true},"note":null}`,
			isQueryData: false,
			wantResult:  `{"match":"nested"}`,
		},
		{
			name: "json array body params entry skipped falling through to next",
			mockData: []HTTPResponse{
				{BodyParams: `[1,2,3]`, Data: json.RawMessage(`{"match":"should-not-reach"}`)},
				{BodyParams: "currency=btc", Data: json.RawMessage(`{"match":"fallback"}`)},
			},
			requestVals: url.Values{"currency": {"btc"}},
			isQueryData: false,
			wantResult:  `{"match":"fallback"}`,
		},
		{
			name:        "empty mock data returns errNoDataMatched",
			mockData:    []HTTPResponse{},
			requestVals: url.Values{"currency": {"btc"}},
			isQueryData: false,
			wantErr:     errNoDataMatched,
		},
		{
			name:        "no matching entry returns errNoDataMatched",
			mockData:    []HTTPResponse{{BodyParams: "currency=eth", Data: json.RawMessage(`{"match":"eth"}`)}},
			requestVals: url.Values{"currency": {"btc"}},
			isQueryData: false,
			wantErr:     errNoDataMatched,
		},
		{
			name:        "empty body params matches empty request vals",
			mockData:    []HTTPResponse{{Data: json.RawMessage(`{"match":"empty"}`)}},
			isQueryData: false,
			wantResult:  `{"match":"empty"}`,
		},
		{
			name:        "query string with blanked credentials matches set ones",
			mockData:    []HTTPResponse{{QueryString: "AccessKeyId=&Signature=&symbol=BTCUSDT", Data: json.RawMessage(`{"match":"query"}`)}},
			requestVals: url.Values{"AccessKeyId": {"replayed-access-key-id"}, "Signature": {"replayed-signature"}, "symbol": {"BTCUSDT"}},
			isQueryData: true,
			wantResult:  `{"match":"query"}`,
		},
		{
			name:        "json body recorded with credentials matches other credentials",
			mockData:    []HTTPResponse{{BodyParams: `{"api_key":"recorded-api-key","params":{"order_id":"1234","sig":"recorded-signature"}}`, Data: json.RawMessage(`{"match":"recorded"}`)}},
			requestVals: url.Values{"api_key": {"replayed-api-key"}, "params": {structuredValuePrefix + `{"order_id":"1234","sig":"redacted"}`}},
			wantResult:  `{"match":"recorded"}`,
		},
		{
			name:        "json body with redacted credentials and a different nested value",
			mockData:    []HTTPResponse{{BodyParams: `{"api_key":"redacted","params":{"order_id":"1234","sig":"redacted"}}`, Data: json.RawMessage(`{"match":"redacted"}`)}},
			requestVals: url.Values{"api_key": {"replayed-api-key"}, "params": {structuredValuePrefix + `{"order_id":"9999","sig":"redacted"}`}},
			wantErr:     errNoDataMatched,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requestVals := tc.requestVals
			if tc.requestBody != "" {
				var err error
				requestVals, err = DeriveURLValsFromJSONMap([]byte(tc.requestBody))
				require.NoError(t, err, "DeriveURLValsFromJSONMap must not error for the request body")
			}
			got, err := MatchAndGetResponse(tc.mockData, requestVals, tc.isQueryData)
			if tc.decodeError {
				body := []byte(tc.mockData[0].BodyParams)
				require.True(t, json.Valid(body), "Valid must accept the overflow fixture's JSON syntax")
				decodeErr := json.Unmarshal(body, new(any))
				require.Error(t, decodeErr, "Unmarshal must reject the overflowing number")
				assert.ErrorContains(t, err, decodeErr.Error(), "MatchAndGetResponse should propagate the JSON decoding error")
			}
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr, "MatchAndGetResponse must return expected error")
				assert.Nil(t, got, "MatchAndGetResponse should return no data after a matching error")
				return
			}
			require.NoError(t, err, "MatchAndGetResponse must not error")
			assert.JSONEq(t, tc.wantResult, string(got), "MatchAndGetResponse should return correct data")
		})
	}
}

func TestMatchAndGetResponseNestedJSONBody(t *testing.T) {
	t.Parallel()
	// Recorded bodies must encode nested values exactly as DeriveURLValsFromJSONMap encodes the request body
	body := `{"market":"BTC_USDT","trigger":{"rule":">=","price":"100","expiration":3600},"ids":["1","2"],"note":null}`
	requestVals, err := DeriveURLValsFromJSONMap([]byte(body))
	require.NoError(t, err, "DeriveURLValsFromJSONMap must not error")

	got, err := MatchAndGetResponse([]HTTPResponse{{BodyParams: body, Data: json.RawMessage(`{"match":"nested"}`)}}, requestVals, false)
	require.NoError(t, err, "MatchAndGetResponse must match nested body values")
	assert.JSONEq(t, `{"match":"nested"}`, string(got), "MatchAndGetResponse should return the nested body payload")

	requestVals.Set("trigger", structuredValuePrefix+`{"rule":"<=","price":"100","expiration":3600}`)
	_, err = MatchAndGetResponse([]HTTPResponse{{BodyParams: body, Data: json.RawMessage(`{"match":"nested"}`)}}, requestVals, false)
	assert.ErrorIs(t, err, errNoDataMatched, "MatchAndGetResponse should not match a different nested value")
}

func TestJSONBodyArrayRegression(t *testing.T) {
	t.Parallel()

	// Regression proof:
	// Before the fix, playback attempted DeriveURLValsFromJSONMap for JSON body
	// payloads, which fails for arrays.
	arrayPayload := []byte(`[{"coin":"btc","amount":1},{"coin":"eth","amount":2}]`)
	_, err := DeriveURLValsFromJSONMap(arrayPayload)
	require.ErrorIs(t, err, errJSONMapPayloadMustBeObject)

	// Fixed behaviour: array payloads are matched via DeriveURLValsFromJSONSlice
	// + MatchAndGetResponseJSONSlice.
	reqVals, err := DeriveURLValsFromJSONArray(arrayPayload)
	require.NoError(t, err)

	mockData := []HTTPResponse{
		{
			BodyParams: string(arrayPayload),
			Data:       json.RawMessage(`{"match":"array"}`),
		},
	}

	got, err := MatchAndGetResponseJSONSlice(mockData, reqVals)
	require.NoError(t, err)
	assert.JSONEq(t, `{"match":"array"}`, string(got))
}

func TestMessageWriteJSON(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	MessageWriteJSON(w, http.StatusOK, nil)
	assert.Equal(t, http.StatusOK, w.Code, "status code should be correct")
	assert.Equal(t, applicationJSON, w.Header().Get(contentType), "Content-Type should be set") //nolint:testifylint //false positive; assert.JSONEq is not applicable for Content-Type header comparison
	assert.Empty(t, w.Body.String(), "nil data should produce empty body")

	w = httptest.NewRecorder()
	MessageWriteJSON(w, http.StatusCreated, map[string]string{"key": "value"})
	assert.Equal(t, http.StatusCreated, w.Code, "status code should be correct")
	assert.Equal(t, applicationJSON, w.Header().Get(contentType), "Content-Type should be set") //nolint:testifylint //false positive; assert.JSONEq is not applicable for Content-Type header comparison
	assert.JSONEq(t, `{"key":"value"}`, strings.TrimSpace(w.Body.String()), "body should contain encoded JSON")

	w = httptest.NewRecorder()
	MessageWriteJSON(w, http.StatusCreated, &struct {
		Key string `json:"key"`
	}{
		Key: "value",
	})
	assert.Equal(t, http.StatusCreated, w.Code, "status code should be correct")
	assert.JSONEq(t, `{"key":"value"}`, strings.TrimSpace(w.Body.String()), "body should contain encoded JSON")

	w = httptest.NewRecorder()
	MessageWriteJSON(w, http.StatusAccepted, json.RawMessage(`{"price":8000}`))
	assert.Equal(t, http.StatusAccepted, w.Code, "status code should be correct")
	assert.JSONEq(t, `{"price":8000}`, strings.TrimSpace(w.Body.String()), "body should match raw JSON")
}
