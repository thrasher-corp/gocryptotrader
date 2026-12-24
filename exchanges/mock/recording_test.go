package mock

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

// freshRecordingEnv names the request TestHTTPRecord records first in a process in which nothing has loaded the
// exclusion list
const freshRecordingEnv = "MOCK_TEST_FRESH_RECORDING"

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
			{name: "Gemini", blanked: []string{"X-Gemini-Apikey", "X-Gemini-Signature"}},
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

	t.Run("credential header sent more than once", func(t *testing.T) {
		t.Parallel()
		resp := &http.Response{Request: &http.Request{Header: http.Header{"Key": {"placeholder-key-1", "placeholder-key-2"}}}}
		assert.Equal(t, []string{""}, GetFilteredHeader(resp, Exclusion{}).Values("Key"), "a credential header sent more than once should be stored as one blank value")
	})

	t.Run("request without headers", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, GetFilteredHeader(&http.Response{Request: &http.Request{}}, Exclusion{}), "GetFilteredHeader should return no headers")
	})

	t.Run("headers without values", func(t *testing.T) {
		t.Parallel()
		resp := &http.Response{Request: &http.Request{Header: http.Header{"Authorization": {}, geminiPayloadHeader: nil}}}
		assert.Equal(t, http.Header{"Authorization": {}, geminiPayloadHeader: nil}, GetFilteredHeader(resp, Exclusion{}), "headers without values should be kept without values")
	})

	t.Run("payload headers", func(t *testing.T) {
		t.Parallel()
		encode := func(payload string) string { return base64.StdEncoding.EncodeToString([]byte(payload)) }
		withCredentials := encode(`{"apiKey":"placeholder-api-key","nonce":"1700000000000","request":"/v1/balances"}`)
		filtered := encode(`{"apiKey":"redacted","nonce":"1700000000000","request":"/v1/balances"}`)
		withoutCredentials := encode(`{"request": "/v1/order/status", "nonce": "1700000000000", "order_id": 265563260}`)
		for _, tc := range []struct {
			name     string
			header   http.Header
			excluded Exclusion
			want     map[string][]string
		}{
			{
				name:   "credentials in the payload read redacted",
				header: http.Header{contentType: {textPlain}, geminiPayloadHeader: {withCredentials}},
				want:   map[string][]string{contentType: {textPlain}, geminiPayloadHeader: {filtered}},
			},
			{
				name:   "payload without credentials is kept as sent",
				header: http.Header{contentType: {textPlain}, geminiPayloadHeader: {withoutCredentials}},
				want:   map[string][]string{contentType: {textPlain}, geminiPayloadHeader: {withoutCredentials}},
			},
			{
				name:   "every value is filtered",
				header: http.Header{geminiPayloadHeader: {withCredentials, withoutCredentials, withCredentials}},
				want:   map[string][]string{geminiPayloadHeader: {filtered, withoutCredentials, filtered}},
			},
			{
				name:   "values after an empty first value are filtered",
				header: http.Header{"X-Bfx-Payload": {"", withCredentials}},
				want:   map[string][]string{"X-Bfx-Payload": {"", filtered}},
			},
			{
				name:   "a value that is not base64 is blanked and the others filtered",
				header: http.Header{"X-Bfx-Payload": {withCredentials, "placeholder-payload"}},
				want:   map[string][]string{"X-Bfx-Payload": {filtered, ""}},
			},
			{
				name:   "payload header named in another case",
				header: http.Header{"x-gemini-payload": {withCredentials}},
				want:   map[string][]string{"x-gemini-payload": {filtered}},
			},
			{
				name:   "payload header beside another content type",
				header: http.Header{contentType: {applicationJSON}, geminiPayloadHeader: {withCredentials}},
				want:   map[string][]string{contentType: {applicationJSON}, geminiPayloadHeader: {filtered}},
			},
			{
				name:   "Bitfinex payload header",
				header: http.Header{"X-Bfx-Apikey": {"placeholder-key"}, "X-Bfx-Payload": {withCredentials}},
				want:   map[string][]string{"X-Bfx-Apikey": {""}, "X-Bfx-Payload": {filtered}},
			},
			{
				name:   "another header ending in payload is kept as sent",
				header: http.Header{"X-Trace-Payload": {withCredentials}},
				want:   map[string][]string{"X-Trace-Payload": {withCredentials}},
			},
			{
				name:   "another header starting with a payload header's name is kept as sent",
				header: http.Header{"X-Gemini-Payload-Version": {"v1"}, geminiPayloadHeader: {withCredentials}},
				want:   map[string][]string{"X-Gemini-Payload-Version": {"v1"}, geminiPayloadHeader: {filtered}},
			},
			{
				name:   "another header ending in a payload header's name is kept as sent",
				header: http.Header{"X-Original-X-Gemini-Payload": {"archive-v2"}, geminiPayloadHeader: {withCredentials}},
				want:   map[string][]string{"X-Original-X-Gemini-Payload": {"archive-v2"}, geminiPayloadHeader: {filtered}},
			},
			{
				name:     "payload header in the exclusion list is blanked",
				header:   http.Header{geminiPayloadHeader: {withoutCredentials}},
				excluded: Exclusion{Headers: []string{"x-gemini-payload"}},
				want:     map[string][]string{geminiPayloadHeader: {""}},
			},
			{
				name:     "names in the exclusion list are kept in the payload",
				header:   http.Header{geminiPayloadHeader: {encode(`{"name":"desk","nonce":"1700000000000","request":"/v1/account/create"}`)}},
				excluded: Exclusion{Variables: []string{"name"}},
				want:     map[string][]string{geminiPayloadHeader: {encode(`{"name":"desk","nonce":"1700000000000","request":"/v1/account/create"}`)}},
			},
			{
				name:   "a payload repeating a member name is re-encoded",
				header: http.Header{"X-Bfx-Payload": {encode(`{"apiKey":"placeholder-api-key","apiKey":"redacted","nonce":"1700000000000","request":"/v1/balances"}`), withoutCredentials}},
				want:   map[string][]string{"X-Bfx-Payload": {encode(`{"apiKey":"redacted","nonce":"1700000000000","request":"/v1/balances"}`), withoutCredentials}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sent := tc.header.Clone()
				resp := &http.Response{Request: &http.Request{Header: tc.header}}
				assert.Equal(t, tc.want, map[string][]string(GetFilteredHeader(resp, tc.excluded)), "GetFilteredHeader should filter the payload header")
				assert.Equal(t, sent, resp.Request.Header, "the request's headers should be left as sent")
			})
		}
	})
}

func TestFilterPayloadHeader(t *testing.T) {
	t.Parallel()
	encode := func(payload string) string { return base64.StdEncoding.EncodeToString([]byte(payload)) }
	for _, tc := range []struct {
		name   string
		header string
		want   string
	}{
		{
			name:   "credentials in a payload object read redacted",
			header: encode(`{"apiKey":"placeholder-api-key","nonce":"1700000000000","params":{"secret":"placeholder-secret","symbol":"btcusd"},"request":"/v1/account/transfer"}`),
			want:   encode(`{"apiKey":"redacted","nonce":"1700000000000","params":{"secret":"redacted","symbol":"btcusd"},"request":"/v1/account/transfer"}`),
		},
		{
			name:   "credentials in a payload array read redacted",
			header: encode(`[{"sign":"placeholder-sign","symbol":"btcusd"},{"symbol":"ethusd"}]`),
			want:   encode(`[{"sign":"redacted","symbol":"btcusd"},{"symbol":"ethusd"}]`),
		},
		{
			name:   "credentials in JSON held in a payload string read redacted",
			header: encode(`{"nonce":"1700000000000","request":"/v1/account/transfer","settings":"{\"passphrase\":\"placeholder-passphrase\"}"}`),
			want:   encode(`{"nonce":"1700000000000","request":"/v1/account/transfer","settings":"{\"passphrase\":\"redacted\"}"}`),
		},
		{
			name:   "credential as long as redacted in a payload whose base64 holds a slash reads redacted",
			header: encode(`{"label":"trading?","nonce":"1700000000000","request":"/v1/deposit/bitcoin/newAddress","sign":"sig-1234"}`),
			want:   encode(`{"label":"trading?","nonce":"1700000000000","request":"/v1/deposit/bitcoin/newAddress","sign":"redacted"}`),
		},
		{
			name:   "object under a credential name reads null",
			header: encode(`{"nonce":"1700000000000","request":"/v1/account/transfer","signature":{"value":"placeholder-signature"}}`),
			want:   encode(`{"nonce":"1700000000000","request":"/v1/account/transfer","signature":null}`),
		},
		{
			name:   "integers in a re-encoded payload keep their digits",
			header: encode(`{"nonce":"1700000000000","order_id":9007199254740993,"request":"/v1/order/status","signature":"placeholder-signature"}`),
			want:   encode(`{"nonce":"1700000000000","order_id":9007199254740993,"request":"/v1/order/status","signature":"redacted"}`),
		},
		{
			name:   "payload without credentials is kept as sent",
			header: encode(`{"request": "/v1/order/status", "nonce": "1700000000000", "order_id": 265563260}`),
			want:   encode(`{"request": "/v1/order/status", "nonce": "1700000000000", "order_id": 265563260}`),
		},
		{
			name:   "payload whose base64 holds a plus is kept as sent",
			header: encode(`{"label":"reserve~","nonce":"1700000000000","request":"/v1/deposit/bitcoin/newAddress"}`),
			want:   encode(`{"label":"reserve~","nonce":"1700000000000","request":"/v1/deposit/bitcoin/newAddress"}`),
		},
		{
			name:   "payload whose credentials already read redacted is kept as sent",
			header: encode(`{"request": "/v1/order/status", "nonce": "1700000000000", "signature": "redacted"}`),
			want:   encode(`{"request": "/v1/order/status", "nonce": "1700000000000", "signature": "redacted"}`),
		},
		{
			name:   "payload whose padding bits are set is kept as sent",
			header: "eyJhIjoxfR==",
			want:   "eyJhIjoxfR==",
		},
		{
			name:   "repeated credential member whose last occurrence reads redacted is re-encoded",
			header: encode(`{"nonce":"1700000000000","request":"/v1/order/status","signature":"placeholder-signature","signature":"redacted"}`),
			want:   encode(`{"nonce":"1700000000000","request":"/v1/order/status","signature":"redacted"}`),
		},
		{
			name:   "repeated credential member whose last occurrence is null is re-encoded",
			header: encode(`{"nonce":"1700000000000","signature":"placeholder-signature","request":"/v1/order/status","signature":null}`),
			want:   encode(`{"nonce":"1700000000000","request":"/v1/order/status","signature":null}`),
		},
		{
			name:   "repeated member without credentials is re-encoded",
			header: encode(`{"request": "/v1/order/status", "nonce": "1700000000000", "request": "/v1/balances"}`),
			want:   encode(`{"nonce":"1700000000000","request":"/v1/balances"}`),
		},
		{
			name:   "repeated member hiding an object with a credential is re-encoded",
			header: encode(`{"nonce":"1700000000000","params":{"secret":"placeholder-secret"},"params":{"symbol":"btcusd"},"request":"/v1/account/transfer"}`),
			want:   encode(`{"nonce":"1700000000000","params":{"symbol":"btcusd"},"request":"/v1/account/transfer"}`),
		},
		{
			name:   "repeated member in a nested payload object is re-encoded",
			header: encode(`{"nonce":"1700000000000","params":{"secret":"placeholder-secret","secret":"redacted"},"request":"/v1/account/transfer"}`),
			want:   encode(`{"nonce":"1700000000000","params":{"secret":"redacted"},"request":"/v1/account/transfer"}`),
		},
		{
			name:   "repeated credential member in a payload array whose last occurrence holds a credential",
			header: encode(`[{"sign":"placeholder-sign","sign":"placeholder-last-sign"}]`),
			want:   encode(`[{"sign":"redacted"}]`),
		},
		{
			name:   "repeated member in a payload array is re-encoded",
			header: encode(`[{"sign":"placeholder-sign","sign":null,"symbol":"btcusd"}]`),
			want:   encode(`[{"sign":null,"symbol":"btcusd"}]`),
		},
		{
			name:   "repeated member hiding an object with a credential in a payload array is re-encoded",
			header: encode(`[{"params":{"secret":"placeholder-secret"},"params":{"symbol":"btcusd"}}]`),
			want:   encode(`[{"params":{"symbol":"btcusd"}}]`),
		},
		{
			name:   "repeated member in JSON held in a payload string is re-encoded",
			header: encode(`{"nonce":"1700000000000","request":"/v1/account/transfer","settings":"{\"passphrase\":\"placeholder-passphrase\",\"passphrase\":\"redacted\"}"}`),
			want:   encode(`{"nonce":"1700000000000","request":"/v1/account/transfer","settings":"{\"passphrase\":\"redacted\"}"}`),
		},
		{
			name:   "repeated member hiding a credential in JSON held in a payload string is re-encoded",
			header: encode(`{"nonce":"1700000000000","request":"/v1/account/transfer","settings":"{\"note\":\"{\\\"sign\\\":\\\"placeholder-sign\\\"}\",\"note\":\"plain\"}"}`),
			want:   encode(`{"nonce":"1700000000000","request":"/v1/account/transfer","settings":"{\"note\":\"plain\"}"}`),
		},
		{name: "text that is not JSON is kept as sent", header: encode("currency=btc&amount=1"), want: encode("currency=btc&amount=1")},
		{name: "empty payload"},
		{name: "payload that is not base64 is blanked", header: "placeholder-payload"},
		{name: "payload in another base64 alphabet is blanked", header: base64.URLEncoding.EncodeToString([]byte(`{"sign":"placeholder-sign?>"}`))},
		{name: "truncated JSON is blanked", header: encode(`{"sign":"placeholder-sign"`)},
		{name: "number beyond the float64 range is blanked", header: encode(`{"amount":1e400,"sign":"placeholder-sign"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, filterPayloadHeader(tc.header), "filterPayloadHeader should return the expected header")
		})
	}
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

	assert.Equal(t, "api_key=&currency=btc&real_name=&user=", getFilteredURLVals(vals, items), "getFilteredURLVals should blank only the values of excluded and credential parameters")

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
			getFilteredURLVals(vals, Exclusion{}),
			"getFilteredURLVals should blank only the values of credential parameters")
	})

	t.Run("capitalised excluded name and refresh token", func(t *testing.T) {
		t.Parallel()
		vals := url.Values{"Name": {"placeholder-name"}, "refresh_token": {"placeholder-refresh-token"}}
		assert.Equal(t, "Name=&refresh_token=", getFilteredURLVals(vals, items), "getFilteredURLVals should blank both values")
	})

	t.Run("names sent more than once", func(t *testing.T) {
		t.Parallel()
		vals := url.Values{"currency": {"btc", "eth"}, "sign": {"placeholder-sign-1", "placeholder-sign-2"}, "user": {"first", "second"}}
		assert.Equal(t, "currency=btc&currency=eth&sign=&user=", getFilteredURLVals(vals, Exclusion{Variables: []string{"user"}}), "getFilteredURLVals should store one blank value for a filtered name sent more than once")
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
		name    string
		in      any
		exp     []byte
		wantErr bool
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
			name: "short and numeric values under filtered names",
			in:   json.RawMessage(`{"client_id":381,"name":"Q","username":"24680"}`),
			exp:  []byte("{\n \"client_id\": 0,\n \"name\": \"\",\n \"username\": \"\"\n}"),
		},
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
			name: "JSON in a string with credentials already redacted is kept as sent",
			in:   json.RawMessage(`{"settings":"{\"perm\":\"read_only\",\"passphrase\":\"redacted\"}"}`),
			exp: []byte(`{
 "settings": "{\"perm\":\"read_only\",\"passphrase\":\"redacted\"}"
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
		{
			name: "numbers keep their digits",
			in:   json.RawMessage(`{"apiKey":"placeholder-api-key","fills":[9007199254740993,1.50],"orderId":9007199254740993,"price":1.50,"rate":1E+5,"step":1e-7}`),
			exp: []byte(`{
 "apiKey": "redacted",
 "fills": [
  9007199254740993,
  1.50
 ],
 "orderId": 9007199254740993,
 "price": 1.50,
 "rate": 1E+5,
 "step": 1e-7
}`),
		},
		{
			name: "JSON in a string held in a list",
			in:   json.RawMessage(`{"echo":["{\"api_key\":\"placeholder-api-key\",\"id\":9007199254740993}","plain"]}`),
			exp: []byte(`{
 "echo": [
  "{\"api_key\":\"redacted\",\"id\":9007199254740993}",
  "plain"
 ]
}`),
		},
		{
			name: "response repeating a member name is filtered",
			in:   json.RawMessage(`{"seq":1,"seq":2,"api_key":"placeholder-api-key"}`),
			exp: []byte(`{
 "api_key": "redacted",
 "seq": 2
}`),
		},
		{
			name: "response repeating a member name without credentials keeps to the slice limit",
			in:   json.RawMessage(`{"trades":[{"id":1,"id":2},{},{},{},{"id":6},{"id":7}]}`),
			exp: []byte(`{
 "trades": [
  {
   "id": 2
  },
  {},
  {},
  {},
  {
   "id": 6
  }
 ]
}`),
		},
		{name: "number beyond the float64 range", in: json.RawMessage(`{"amount":1e400,"apiKey":"placeholder-api-key"}`), wantErr: true},
		{name: "repeated member hiding a number beyond the float64 range", in: json.RawMessage(`{"amount":1e400,"amount":7,"apiKey":"placeholder-api-key"}`), wantErr: true},
		{name: "repeated member hiding a number beyond the float64 range in an array", in: json.RawMessage(`[{"amount":1e400,"amount":7,"apiKey":"placeholder-api-key"}]`), wantErr: true},
		{name: "number beyond the float64 range after the slice limit", in: json.RawMessage(`[{"price":1},{"price":2},{"price":3},{"price":4},{"price":5},{"price":1e400}]`), wantErr: true},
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
			if tc.wantErr {
				assert.Error(t, err, "CheckResponsePayload should error for a number beyond the float64 range")
				return
			}
			require.NoError(t, err, "CheckResponsePayload must not error")
			assert.Equal(t, string(tc.exp), string(data), "CheckResponsePayload should return the filtered payload")
		})
	}
}

func TestGetExcludedItems(t *testing.T) {
	// Serial, so that no other test loads the list between the reset and the first call
	t.Run("first call returns the loaded list", func(t *testing.T) {
		m.Lock()
		saved, wasSet := excludedList, set
		excludedList, set = Exclusion{}, false
		m.Unlock()
		t.Cleanup(func() {
			m.Lock()
			excludedList, set = saved, wasSet
			m.Unlock()
		})
		data, err := os.ReadFile(exclusionFile)
		require.NoError(t, err, "exclusion file must be readable")
		var expected Exclusion
		require.NoError(t, json.Unmarshal(data, &expected), "exclusion file must decode")

		first, err := getExcludedItems()
		require.NoError(t, err, "getExcludedItems must not error when loading the list")
		assert.Equal(t, expected, first, "first call should return the list in the exclusion file")
		cached, err := getExcludedItems()
		require.NoError(t, err, "getExcludedItems must not error once the list is loaded")
		assert.Equal(t, expected, cached, "later calls should return the list in the exclusion file")
	})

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

func TestFilterJSONValue(t *testing.T) {
	t.Parallel()

	t.Run("excluded values are wiped and lists of objects are limited", func(t *testing.T) {
		exclusionList, err := getExcludedItems()
		require.NoError(t, err, "getExcludedItems must not error")
		t.Parallel()
		assert.NotNil(t, exclusionList, "getExcludedItems should not return nil")

		data, err := json.Marshal(testVal)
		require.NoError(t, err, "Marshal must not error")
		require.NotNil(t, data, "Marshal must not return nil")

		var input any
		err = json.Unmarshal(data, &input)
		require.NoError(t, err, "Unmarshal must not error")

		vals, err := filterJSONValue(input, &exclusionList, 4, false)
		require.NoError(t, err, "filterJSONValue must not error")

		payload, err := json.Marshal(vals)
		require.NoError(t, err, "Marshal must not error")

		newStruct := []TestStructLevel0{}
		err = json.Unmarshal(payload, &newStruct)
		require.NoError(t, err, "Unmarshal must not error")

		require.Len(t, newStruct, 4, "filterJSONValue must cut the list to the slice limit")
		assert.Empty(t, newStruct[0].StructVal.BadVal, "StructVal.BadVal should be wiped")
		assert.Empty(t, newStruct[0].StructVal.BadVal2, "StructVal.BadVal2 should be wiped")
		assert.Empty(t, newStruct[0].StructVal.OtherData.BadVal, "BadVal should be removed")
		assert.Empty(t, newStruct[0].StructVal.OtherData.BadVal2, "BadVal2 should be removed")
		require.Len(t, newStruct[0].MixedSlice, 3, "filterJSONValue must keep each entry of the mixed list")
		assert.Len(t, newStruct[0].MixedSlice[0], 4, "the list of objects in the mixed list should be cut to the slice limit")
		assert.Len(t, newStruct[0].MixedSlice[1], 7, "the list of scalars in the mixed list should keep each entry")
	})

	t.Run("JSON in strings held in a list", func(t *testing.T) {
		t.Parallel()
		got, err := filterJSONValue([]any{`{"api_key":"placeholder-api-key"}`, `[{"sign":"placeholder-sign"}]`, "{plain", jsonNumber("1")}, new(Exclusion), 0, false)
		require.NoError(t, err, "filterJSONValue must not error")
		assert.Equal(t, []any{`{"api_key":"redacted"}`, `[{"sign":"redacted"}]`, "{plain", jsonNumber("1")}, got, "filterJSONValue should filter JSON held in strings in a list")
	})

	t.Run("JSON in strings held in lists within a list string", func(t *testing.T) {
		t.Parallel()
		got, err := filterJSONValue([]any{`["{\"api_key\":\"placeholder-api-key\"}","plain"]`}, new(Exclusion), 0, false)
		require.NoError(t, err, "filterJSONValue must not error")
		assert.Equal(t, []any{`["{\"api_key\":\"redacted\"}","plain"]`}, got, "filterJSONValue should filter JSON held in strings at every depth")
	})

	t.Run("JSON in a string repeating a member name is re-encoded", func(t *testing.T) {
		t.Parallel()
		items, err := getExcludedItems()
		require.NoError(t, err, "getExcludedItems must not error")
		got, err := filterJSONValue(map[string]any{
			"note":     `{"memo":"{\"sign\":\"placeholder-sign\"}","memo":"plain"}`,
			"original": `{"sign":"placeholder-sign","sign":"redacted","symbol":"BTC_USDT"}`,
		}, &items, 0, false)
		require.NoError(t, err, "filterJSONValue must not error")
		assert.Equal(t, map[string]any{
			"note":     `{"memo":"plain"}`,
			"original": `{"sign":"redacted","symbol":"BTC_USDT"}`,
		}, got, "filterJSONValue should re-encode JSON held in a string that repeats a member name")
	})

	t.Run("numbers keep their digits", func(t *testing.T) {
		t.Parallel()
		decoded, _, err := decodeJSON([]byte(`{"apiKey":"placeholder-api-key","id":9007199254740993,"list":[9007199254740993,1.50],"order":"{\"id\":9007199254740993,\"sign\":\"placeholder-sign\"}","subscribeKey":12345}`))
		require.NoError(t, err, "decodeJSON must not error")
		got, err := filterJSONValue(decoded, new(Exclusion), 0, false)
		require.NoError(t, err, "filterJSONValue must not error")
		assert.Equal(t, map[string]any{
			"apiKey":       redactedValue,
			"id":           jsonNumber("9007199254740993"),
			"list":         []any{jsonNumber("9007199254740993"), jsonNumber("1.50")},
			"order":        `{"id":9007199254740993,"sign":"redacted"}`,
			"subscribeKey": jsonNumber("0"),
		}, got, "filterJSONValue should keep the digits of each number")
	})

	t.Run("session secret in JSON held in a string", func(t *testing.T) {
		t.Parallel()
		got, err := filterJSONValue(map[string]any{"data": `{"expires":900,"token":"placeholder-token"}`}, &Exclusion{sessionSecrets: []string{"token"}}, 0, false)
		require.NoError(t, err, "filterJSONValue must not error")
		assert.Equal(t, map[string]any{"data": `{"expires":900,"token":"redacted"}`}, got, "filterJSONValue should redact a session secret in JSON held in a string")
	})

	t.Run("objects under excluded names read null", func(t *testing.T) {
		t.Parallel()
		got, err := filterJSONValue(map[string]any{
			"account_number": map[string]any{"branch": "north", "number": "placeholder-account"},
			"apiSecret":      map[string]any{"value": "placeholder-secret"},
			"client_id":      map[string]any{"value": "placeholder-client-id"},
			"order":          map[string]any{"id": "1234", "secret": "placeholder-secret"},
			"token":          map[string]any{"value": "placeholder-token"},
			"user":           map[string]any{"id": "placeholder-user"},
		}, &Exclusion{Variables: []string{"account_number", "user"}, sessionSecrets: []string{"token"}}, 0, false)
		require.NoError(t, err, "filterJSONValue must not error")
		assert.Equal(t, map[string]any{
			"account_number": nil,
			"apiSecret":      nil,
			"client_id":      nil,
			"order":          map[string]any{"id": "1234", "secret": redactedValue},
			"token":          nil,
			"user":           nil,
		}, got, "filterJSONValue should null objects under excluded names and filter other objects")
	})

	t.Run("numbers within objects are returned as jsonNumber", func(t *testing.T) {
		t.Parallel()
		got, err := filterJSONValue([]any{1.5, map[string]any{"price": 1.5}}, new(Exclusion), 0, false)
		require.NoError(t, err, "filterJSONValue must not error")
		assert.Equal(t, []any{1.5, map[string]any{"price": jsonNumber("1.5")}}, got, "filterJSONValue should return numbers within objects as jsonNumber")
	})

	t.Run("number beyond the float64 range", func(t *testing.T) {
		t.Parallel()
		_, err := filterJSONValue(map[string]any{"amount": jsonNumber("1e400")}, new(Exclusion), 0, false)
		require.Error(t, err, "filterJSONValue must error for a number beyond the float64 range")
	})

	t.Run("lists held in a list count towards the slice limit", func(t *testing.T) {
		t.Parallel()
		got, err := filterJSONValue(map[string]any{"bids": []any{[]any{"31.25", "2"}, []any{"31.00", "3"}}}, new(Exclusion), 1, false)
		require.NoError(t, err, "filterJSONValue must not error")
		assert.Equal(t, map[string]any{"bids": []any{[]any{"31.25", "2"}}}, got, "filterJSONValue should keep only as many lists held in a list as the slice limit")
	})

	t.Run("objects in a list within an object count towards the slice limit", func(t *testing.T) {
		t.Parallel()
		got, err := filterJSONValue(map[string]any{"result": map[string]any{"list": []any{map[string]any{"fee": "1"}, map[string]any{"fee": "2"}}}}, new(Exclusion), 1, false)
		require.NoError(t, err, "filterJSONValue must not error")
		assert.Equal(t, map[string]any{"result": map[string]any{"list": []any{map[string]any{"fee": "1"}}}}, got, "filterJSONValue should keep only as many objects in a list within an object as the slice limit")
	})

	t.Run("a slice limit above the default applies within an object", func(t *testing.T) {
		t.Parallel()
		tickers := func(symbols ...string) []any {
			list := make([]any, 0, len(symbols))
			for _, symbol := range symbols {
				list = append(list, map[string]any{"symbol": symbol})
			}
			return list
		}
		got, err := filterJSONValue(map[string]any{"result": map[string]any{"list": tickers("BTCUSDT", "ETHUSDT", "XRPUSDT", "SOLUSDT", "DOGEUSDT", "ADAUSDT", "LTCUSDT")}}, new(Exclusion), defaultDataSliceLimit+1, false)
		require.NoError(t, err, "filterJSONValue must not error")
		assert.Equal(t, map[string]any{"result": map[string]any{"list": tickers("BTCUSDT", "ETHUSDT", "XRPUSDT", "SOLUSDT", "DOGEUSDT", "ADAUSDT")}}, got, "filterJSONValue should keep as many objects in a list within an object as a slice limit above the default")
	})

	t.Run("strings and numbers in a list count towards the slice limit", func(t *testing.T) {
		t.Parallel()
		got, err := filterJSONValue(map[string]any{
			"book":   []any{"snapshot", "full", map[string]any{"seq": 10}, map[string]any{"seq": 11}},
			"levels": []any{72, 73, map[string]any{"seq": 10}, map[string]any{"seq": 11}},
		}, new(Exclusion), 2, false)
		require.NoError(t, err, "filterJSONValue must not error")
		assert.Equal(t, map[string]any{
			"book":   []any{"snapshot", "full", map[string]any{"seq": jsonNumber("10")}},
			"levels": []any{jsonNumber("72"), jsonNumber("73"), map[string]any{"seq": jsonNumber("10")}},
		}, got, "filterJSONValue should count strings and numbers towards the slice limit, stopping after the next object")
	})

	const asSent = `{"perm":"read_only","passphrase":"redacted"}`
	const oneForm = `{"passphrase":"redacted","perm":"read_only"}`
	for _, tc := range []struct {
		name     string
		data     any
		recorded any
		matched  any
	}{
		{
			name:     "JSON in a string field",
			data:     map[string]any{"settings": asSent},
			recorded: map[string]any{"settings": asSent},
			matched:  map[string]any{"settings": oneForm},
		},
		{
			name:     "JSON in a string held in a list",
			data:     map[string]any{"echo": []any{asSent, "plain"}},
			recorded: map[string]any{"echo": []any{asSent, "plain"}},
			matched:  map[string]any{"echo": []any{oneForm, "plain"}},
		},
		{
			name:     "JSON in a string field of a nested object",
			data:     map[string]any{"params": map[string]any{"settings": asSent}},
			recorded: map[string]any{"params": map[string]any{"settings": asSent}},
			matched:  map[string]any{"params": map[string]any{"settings": oneForm}},
		},
		{
			name:     "JSON in a string field of an object in a list",
			data:     []any{map[string]any{"settings": asSent}},
			recorded: []any{map[string]any{"settings": asSent}},
			matched:  []any{map[string]any{"settings": oneForm}},
		},
		{
			name:     "JSON in a string element of a list",
			data:     []any{asSent, "plain"},
			recorded: []any{asSent, "plain"},
			matched:  []any{oneForm, "plain"},
		},
		{
			name:     "JSON in a string element of a nested list",
			data:     []any{[]any{asSent}},
			recorded: []any{[]any{asSent}},
			matched:  []any{[]any{oneForm}},
		},
		{
			name:     "JSON in a string without credentials",
			data:     map[string]any{"payload": `{"b":1, "a":2}`},
			recorded: map[string]any{"payload": `{"b":1, "a":2}`},
			matched:  map[string]any{"payload": `{"b":1, "a":2}`},
		},
		{
			name:     "object under a credential name",
			data:     map[string]any{"params": map[string]any{"signature": map[string]any{"settings": asSent}}},
			recorded: map[string]any{"params": map[string]any{"signature": nil}},
			matched:  map[string]any{"params": map[string]any{"signature": nil}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorded, err := filterJSONValue(tc.data, new(Exclusion), 0, false)
			require.NoError(t, err, "filterJSONValue must not error when recording")
			assert.Equal(t, tc.recorded, recorded, "filterJSONValue should keep JSON held in strings as sent when recording")
			matched, err := filterJSONValue(tc.data, new(Exclusion), 0, true)
			require.NoError(t, err, "filterJSONValue must not error when matching")
			assert.Equal(t, tc.matched, matched, "filterJSONValue should put JSON held in strings that carries a credential in one form when matching")
		})
	}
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
	require.NoError(t, err, "mock file must be created")

	defer func() {
		require.NoErrorf(t, os.RemoveAll(serviceDir), "Remove test exclusion dir %q must not error", serviceDir)
	}()

	if first := os.Getenv(freshRecordingEnv); first != "" {
		// Serial, as the cases share the recording and unload the list. Each value to filter contains placeholder or is
		// 70417, and login is a name only the exclusion file lists
		type route struct{ name, path, reply, wantReply string }
		type shape struct {
			name, mediaType, query, wantQuery, body, wantBody string
			emptyBody                                         bool
		}
		type state struct {
			name                                 string
			header                               http.Header
			unload, again, withoutHeaders, twice bool
			others                               map[string]map[string][]HTTPResponse
		}
		// The plain reply has listed names in a nested object, beside a currency and symbol, in the last element kept of a
		// list past the limit, in JSON held in a string and, for user, only capitalised and over a number
		listed := `{"currency":"BTC","symbol":"BTC","name":"placeholder one","chains":[{"name":"placeholder"}],"note":"{\"name\":\"placeholder\"}"}`
		filtered := `{"currency":"BTC","symbol":"BTC","name":"","chains":[{"name":""}],"note":"{\"name\":\"\"}"}`
		plain := route{
			"plain", "/test/first",
			`{"result":{"login":"[placeholder]"},"data":[` + strings.Repeat(listed+",", 4) + listed + `],"User":70417}`,
			`{"result":{"login":""},"data":[` + strings.Repeat(filtered+",", 3) + filtered + `],"User":0}`,
		}
		// recordingText returns a recording followed by each of its header values that holds base64, decoded, so that a
		// value kept as sent in a payload header is found too, whatever name the header is written under
		recordingText := func(t *testing.T, raw []byte) string {
			t.Helper()
			var recorded VCRMock
			require.NoError(t, json.Unmarshal(raw, &recorded), "the recording must decode")
			var text strings.Builder
			text.Write(raw)
			for _, methods := range recorded.Routes {
				for _, entries := range methods {
					for _, entry := range entries {
						for _, values := range entry.Headers {
							for _, value := range values {
								if payload, err := base64.StdEncoding.DecodeString(value); err == nil {
									text.WriteByte('\n')
									text.Write(payload)
								}
							}
						}
					}
				}
			}
			return text.String()
		}
		record := func(t *testing.T, method string, r route, s shape, st state) {
			t.Helper()
			stored := VCRMock{Routes: st.others}
			if st.again {
				// An entry keeping the request's query and body as sent, with a reply that names nothing, after any others of
				// its method. Unless it was saved without headers, as most entries in the repository's recordings were, it
				// keeps the key header and the content type of a request with a body, as the recorder matches a stored body
				// by its type
				header := http.Header{}
				if !st.withoutHeaders {
					maps.Copy(header, st.header)
					if s.body != "" && s.mediaType != "" {
						header.Set(contentType, s.mediaType)
					}
				}
				entry := HTTPResponse{Data: json.RawMessage(`{}`), QueryString: s.query, BodyParams: s.body, Headers: header}
				stored.Routes = map[string]map[string][]HTTPResponse{r.path: {method: append(slices.Clone(st.others[r.path][method]), entry)}}
			}
			recording, err := json.Marshal(stored)
			require.NoError(t, err, "the recording must encode")
			require.NoError(t, os.WriteFile(filePath, recording, 0o644), "the recording must be written")
			var body io.Reader
			if s.body != "" || s.emptyBody {
				body = strings.NewReader(s.body)
			}
			req, err := http.NewRequestWithContext(t.Context(), method, r.path, body)
			require.NoError(t, err, "the request must be built")
			req.URL.RawQuery = s.query
			maps.Copy(req.Header, st.header)
			if s.mediaType != "" {
				req.Header.Set(contentType, s.mediaType)
			}
			if st.unload {
				m.Lock()
				excludedList, set = Exclusion{}, false
				m.Unlock()
			}
			if st.twice {
				require.NoError(t, HTTPRecord(&http.Response{Request: req}, service, []byte(`{}`), 4), "HTTPRecord must succeed the first time")
				firstWrite, err := os.ReadFile(filePath)
				require.NoError(t, err, "the recording must be readable")
				assert.NotRegexp(t, "placeholder|70417", recordingText(t, firstWrite), "the first recording should keep no filtered value as sent")
			}
			require.NoError(t, HTTPRecord(&http.Response{Request: req}, service, []byte(r.reply), 4), "HTTPRecord must succeed")

			raw, err := os.ReadFile(filePath)
			require.NoError(t, err, "the recording must be readable")
			assert.NotRegexp(t, "placeholder|70417", recordingText(t, raw), "the recording should keep no filtered value as sent")
			var recorded VCRMock
			require.NoError(t, json.Unmarshal(raw, &recorded), "the recording must decode")
			entries := recorded.Routes[r.path][method]
			require.Len(t, entries, len(st.others[r.path][method])+1, "the recording must hold the stored entries and one for the request")
			for path, methods := range st.others {
				for name, want := range methods {
					got := recorded.Routes[path][name]
					if path == r.path && name == method {
						got = got[:len(got)-1]
					}
					assert.Equal(t, want, got, "the stored entries should be kept as they were")
				}
			}
			entry := entries[len(entries)-1]
			assert.Equal(t, s.wantQuery, entry.QueryString, "the query should blank only excluded and credential values")
			assert.Equal(t, s.wantBody, entry.BodyParams, "the body should be filtered as its content type requires")
			if s.mediaType == textPlain {
				assert.Equal(t, []string{base64.StdEncoding.EncodeToString([]byte(s.wantBody))}, entry.Headers[geminiPayloadHeader], "the payload header should carry the filtered body")
			}
			assert.JSONEq(t, r.wantReply, string(entry.Data), "the entry should hold the latest reply, filtered")
		}

		methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
		bitstamp := route{"Bitstamp token", "/api/v2/websockets_token/", `{"token":"placeholder","user_id":1}`, `{"token":"redacted","user_id":1}`}
		lbank := route{"LBank key", "/v2/subscribe/get_key.do", `{"result":"true","data":"placeholder","error_code":0}`, `{"result":"true","data":"redacted","error_code":0}`}
		kucoin := route{"KuCoin token", "/api/v1/bullet-private", `{"code":"200000","data":{"token":"placeholder","instanceServers":[]}}`, `{"code":"200000","data":{"token":"redacted","instanceServers":[]}}`}
		kraken := route{"Kraken token", "/0/private/GetWebSocketsToken", `{"error":[],"result":{"expires":900,"token":"placeholder"}}`, `{"error":[],"result":{"expires":900,"token":"redacted"}}`}
		routes := []route{plain, bitstamp, lbank, kucoin, kraken}

		// Recording one sender's test on its own, as the README says, makes its first request the run's first
		signedQuery := shape{
			query:     "orderId=1&recvWindow=5000&symbol=BTCUSDT&timestamp=1700000000000&signature=placeholder",
			wantQuery: "orderId=1&recvWindow=5000&signature=&symbol=BTCUSDT&timestamp=1700000000000",
		}
		plainAt := func(path string) route {
			r := plain
			r.path = path
			return r
		}
		testOrder := shape{
			query:     "quantity=1&recvWindow=5000&side=BUY&symbol=BTCUSDT&timestamp=1700000000000&type=MARKET&signature=placeholder",
			wantQuery: "quantity=1&recvWindow=5000&side=BUY&signature=&symbol=BTCUSDT&timestamp=1700000000000&type=MARKET",
		}
		apiKey := http.Header{"X-Mbx-Apikey": {"placeholder"}}
		keyed := http.Header{
			"Accept":              {applicationJSON},
			"Key":                 {"placeholder"},
			"Sign":                {"placeholder"},
			"Timestamp":           {"1700000000"},
			"X-Gate-Size-Decimal": {"1"},
		}
		balances := `{"nonce":"1700000000000000000","request":"/v1/balances"}`
		// A payload holding a key, as one of the table's payload rows does, is filtered, where one without a key is kept as
		// sent
		keyedBalances := `{"apiKey":"placeholder","nonce":"1700000000000000000","request":"/v1/balances"}`
		filteredBalances := `{"apiKey":"redacted","nonce":"1700000000000000000","request":"/v1/balances"}`
		const futuresOrder = `{"contract":"BTC_USDT","size":"1","iceberg":"0","price":"0","tif":"ioc"}`
		const futuresAmendment = `{"size":"1"}`
		const spotAmendment = `{"currency_pair":"BTC_USDT","amount":"1"}`
		for _, c := range []struct {
			name, method string
			route        route
			request      shape
			header       http.Header
		}{
			{"POST to the Bitstamp token path", http.MethodPost, bitstamp, shape{}, http.Header{
				"X-Auth":           {"BITSTAMP placeholder"},
				"X-Auth-Nonce":     {"00000000-0000-4000-8000-000000000001"},
				"X-Auth-Timestamp": {"1700000000000"},
				"X-Auth-Version":   {"v2"},
				"X-Auth-Signature": {"placeholder"},
			}},
			{"POST to the LBank key path", http.MethodPost, lbank, shape{mediaType: applicationURLEncoded, body: "api_key=placeholder&sign=placeholder", wantBody: "api_key=&sign="}, http.Header{
				"Echostr":          {"ExampleEchoStringForOfflineTesting1"},
				"Signature_method": {"HmacSHA256"},
				"Timestamp":        {"1700000000000"},
			}},
			{"POST to the KuCoin token path", http.MethodPost, kucoin, shape{mediaType: applicationJSON}, http.Header{
				"Kc-Api-Key":         {"placeholder"},
				"Kc-Api-Passphrase":  {"placeholder"},
				"Kc-Api-Key-Version": {"3"},
				"Kc-Api-Timestamp":   {"1700000000000"},
				"Kc-Api-Sign":        {"placeholder"},
			}},
			{"POST to the Kraken token path", http.MethodPost, kraken, shape{body: "nonce=1700000000000000000", wantBody: "nonce=1700000000000000000"}, http.Header{
				"Api-Key":  {"placeholder"},
				"Api-Sign": {"placeholder"},
			}},
			{"signed GET with a nil body", http.MethodGet, plainAt("/api/v3/order"), signedQuery, apiKey},
			{"signed POST with a nil body", http.MethodPost, plainAt("/api/v3/order/test"), testOrder, apiKey},
			{"signed DELETE with a nil body", http.MethodDelete, plainAt("/api/v3/order"), signedQuery, apiKey},
			{"signed GET with a form type and an empty body", http.MethodGet, plainAt("/v1/order/openOrders"), shape{
				mediaType: applicationURLEncoded,
				query:     "AccessKeyId=placeholder&Signature=placeholder&SignatureMethod=HmacSHA256&SignatureVersion=2&Timestamp=2026-12-08T00%3A00%3A00&account-id=1234&size=10&symbol=btcusdt",
				wantQuery: "AccessKeyId=&Signature=&SignatureMethod=HmacSHA256&SignatureVersion=2&Timestamp=2026-12-08T00%3A00%3A00&account-id=1234&size=10&symbol=btcusdt",
				emptyBody: true,
			}, nil},
			{"keyed GET with a query", http.MethodGet, plainAt("/api/v4/futures/usdt/orders"), shape{mediaType: applicationJSON, query: "contract=BTC_USDT&status=open", wantQuery: "contract=BTC_USDT&status=open", emptyBody: true}, keyed},
			{"keyed JSON POST", http.MethodPost, plainAt("/api/v4/futures/usdt/orders"), shape{mediaType: applicationJSON, body: futuresOrder, wantBody: futuresOrder}, keyed},
			{"keyed JSON PUT", http.MethodPut, plainAt("/api/v4/futures/usdt/orders/123"), shape{mediaType: applicationJSON, body: futuresAmendment, wantBody: futuresAmendment}, keyed},
			{"keyed JSON PATCH", http.MethodPatch, plainAt("/api/v4/spot/orders/123"), shape{mediaType: applicationJSON, body: spotAmendment, wantBody: spotAmendment}, keyed},
			{"keyed DELETE with an empty body", http.MethodDelete, plainAt("/api/v4/futures/usdt/orders/123"), shape{mediaType: applicationJSON, emptyBody: true}, keyed},
			{"signed JSON POST with an empty body", http.MethodPost, plainAt("/v1/order/orders/123/submitcancel"), shape{
				mediaType: applicationJSON,
				query:     "AccessKeyId=placeholder&Signature=placeholder&SignatureMethod=HmacSHA256&SignatureVersion=2&Timestamp=2026-12-08T00%3A00%3A00",
				wantQuery: "AccessKeyId=&Signature=&SignatureMethod=HmacSHA256&SignatureVersion=2&Timestamp=2026-12-08T00%3A00%3A00",
				emptyBody: true,
			}, nil},
			{"POST with a payload header", http.MethodPost, plainAt("/v1/balances"), shape{mediaType: textPlain, wantBody: balances}, http.Header{
				"Content-Length":     {"0"},
				"Cache-Control":      {"no-cache"},
				geminiPayloadHeader:  {base64.StdEncoding.EncodeToString([]byte(balances))},
				"X-Gemini-Apikey":    {"placeholder"},
				"X-Gemini-Signature": {"placeholder"},
			}},
			{"POST with a key in its payload header", http.MethodPost, plainAt("/v1/balances"), shape{mediaType: textPlain, wantBody: filteredBalances}, http.Header{
				"Content-Length":     {"0"},
				"Cache-Control":      {"no-cache"},
				geminiPayloadHeader:  {base64.StdEncoding.EncodeToString([]byte(keyedBalances))},
				"X-Gemini-Apikey":    {"placeholder"},
				"X-Gemini-Signature": {"placeholder"},
			}},
		} {
			if first != c.name {
				continue
			}
			t.Run(c.name, func(t *testing.T) {
				record(t, c.method, c.route, c.request, state{header: c.header})
			})
			otherMethod := http.MethodPost
			if c.method == http.MethodPost {
				otherMethod = http.MethodGet
			}
			ofItsMethod := func(entries ...HTTPResponse) map[string]map[string][]HTTPResponse {
				return map[string]map[string][]HTTPResponse{c.route.path: {c.method: entries}}
			}
			other := HTTPResponse{Data: json.RawMessage(`{}`), QueryString: "other=1"}
			form := HTTPResponse{Data: json.RawMessage(`{}`), BodyParams: "other=1", Headers: http.Header{contentType: {applicationURLEncoded}}}
			kinds := []HTTPResponse{other, form}
			states := []state{
				{name: "in another empty recording"},
				{name: "beside another route", others: map[string]map[string][]HTTPResponse{"/test/other": {c.method: {other}}}},
				{name: "beside another method", others: map[string]map[string][]HTTPResponse{c.route.path: {otherMethod: {other}}}},
				{name: "beside another entry of its method", others: ofItsMethod(other)},
				{name: "beside a form of its method", others: ofItsMethod(form)},
			}
			// A GET is compared with each stored entry of its method by query alone. Any other method is compared by the
			// entry's content type, so it can be recorded beside a stored JSON object only when it sends one, and, with a
			// JSON content type and no body, cannot be compared with the JSON-typed entry its first recording stores
			if c.method == http.MethodGet || c.request.mediaType == textPlain || strings.HasPrefix(c.request.body, "{") {
				objectType := applicationJSON
				if c.request.mediaType == textPlain {
					objectType = textPlain
				}
				object := HTTPResponse{Data: json.RawMessage(`{}`), BodyParams: `{"other":"1"}`, Headers: http.Header{contentType: {objectType}}}
				kinds = append(kinds, object)
				states = append(states, state{name: "beside a JSON object of its method", others: ofItsMethod(object)})
			}
			if c.request.query != "" {
				noQuery := HTTPResponse{Data: json.RawMessage(`{}`)}
				kinds = append(kinds, noQuery)
				states = append(states, state{name: "beside an entry of its method without a query", others: ofItsMethod(noQuery)})
			}
			kinds = append(kinds, HTTPResponse{Data: json.RawMessage(`{}`), QueryString: "other=2"})
			states = append(states,
				state{name: "beside entries of its method of each kind", others: ofItsMethod(kinds...)},
				state{name: "over its own entry as sent", again: true},
				state{name: "over its own entry saved without headers", again: true, withoutHeaders: true},
				state{name: "over its own entry after entries of its method of each kind", again: true, others: ofItsMethod(kinds...)},
			)
			if c.method == http.MethodGet || c.request.mediaType != applicationJSON || c.request.body != "" {
				states = append(states, state{name: "recorded twice", twice: true})
			}
			for _, st := range states {
				st.header = c.header
				t.Run(c.name+", "+st.name, func(t *testing.T) {
					record(t, c.method, c.route, c.request, st)
				})
			}
			return
		}

		if first == "form" {
			// Each recording is the process's first for its path and method, the first of all a POST, and sends listed names
			// in a form and in its query
			s := shape{
				mediaType: applicationURLEncoded,
				query:     "name=placeholder+one",
				wantQuery: "name=",
				body:      "amount=1&login=placeholder&name=placeholder+one",
				wantBody:  "amount=1&login=&name=",
			}
			for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
				for _, r := range routes {
					t.Run(strings.Join([]string{"form and query with listed names", method, r.name}, ", "), func(t *testing.T) {
						record(t, method, r, s, state{})
					})
				}
			}
			return
		}

		require.Equal(t, "bare GET", first, "the child must be launched with a case it records")
		// A run's first request can be a public one carrying nothing. Its reply here is a list with nothing to blank in its
		// first 4 KB, nor before the last element kept
		t.Run("bare GET with a list reply", func(t *testing.T) {
			prefix := `[{"note":"` + strings.Repeat("-", 4096) + `"},{},{},`
			list := route{path: plain.path, reply: prefix + plain.reply + "," + plain.reply + "]", wantReply: prefix + plain.wantReply + "]"}
			record(t, http.MethodGet, list, shape{}, state{unload: true})
		})
		signedJSON := shape{
			name:      "signed query and JSON object",
			mediaType: applicationJSON,
			query:     "recvWindow=5000&signature=placeholder%3D&timestamp=1",
			wantQuery: "recvWindow=5000&signature=&timestamp=1",
			body:      `{"apiKey":"placeholder","password":"placeholder","user":"desk"}`,
			wantBody:  `{"apiKey":"redacted","password":"redacted","user":"desk"}`,
		}
		// Each method's next recording is keyed and sends JSON, as a signed sender's can be
		for _, s := range []shape{
			signedJSON,
			{name: "no query or body"},
			{
				name:      "signed query",
				query:     "instrument_name=BTC-PERPETUAL&listenKey=placeholder&login=placeholder&name=placeholder+one&signature=placeholder%3D",
				wantQuery: "instrument_name=BTC-PERPETUAL&listenKey=&login=&name=&signature=",
			},
			{name: "JSON array", mediaType: applicationJSON, body: `[{"sign":"placeholder","user":"desk"}]`, wantBody: `[{"sign":"redacted","user":"desk"}]`},
			{name: "JSON type without a body", mediaType: applicationJSON, query: "name=placeholder+one", wantQuery: "name="},
			{
				name:      "form",
				mediaType: applicationURLEncoded,
				body:      "amount=1&api_key=placeholder&login=placeholder&name=placeholder+one&sign=placeholder%3D",
				wantBody:  "amount=1&api_key=&login=&name=&sign=",
			},
			{name: "form without a content type", body: "key=desk&nonce=1", wantBody: "key=desk&nonce=1"},
		} {
			for _, method := range methods {
				for _, r := range routes {
					for _, st := range []state{
						{name: "listed header loading the list", header: http.Header{"Key": {"placeholder"}}, unload: true},
						{name: "listed header recorded again", header: http.Header{"Key": {"placeholder"}}, again: true},
						{name: "unlisted header loading the list", header: http.Header{"Kc-Api-Sign": {"placeholder"}}, unload: true},
						{name: "unlisted header recorded again", header: http.Header{"Kc-Api-Sign": {"placeholder"}}, again: true},
						{name: "no header loading the list recorded again", unload: true, again: true},
						{name: "no header"},
						{name: "listed header over an entry without headers", header: http.Header{"Key": {"placeholder"}}, again: true, withoutHeaders: true},
					} {
						t.Run(strings.Join([]string{s.name, method, r.name, st.name}, ", "), func(t *testing.T) {
							record(t, method, r, s, st)
						})
					}
				}
			}
		}
		// The second recording of a request replaces the entry the first made, whose query no longer reads as sent
		for _, s := range []shape{
			signedJSON,
			{
				name:      "signed query and JSON array",
				mediaType: applicationJSON,
				query:     "signature=placeholder%3D&timestamp=1",
				wantQuery: "signature=&timestamp=1",
				body:      `[{"sign":"placeholder","user":"desk"}]`,
				wantBody:  `[{"sign":"redacted","user":"desk"}]`,
			},
			{
				name:      "signed query and form",
				mediaType: applicationURLEncoded,
				query:     "signature=placeholder%3D&timestamp=1",
				wantQuery: "signature=&timestamp=1",
				body:      "amount=1&api_key=placeholder&sign=placeholder%3D",
				wantBody:  "amount=1&api_key=&sign=",
			},
		} {
			for _, method := range methods {
				t.Run(strings.Join([]string{s.name, method, "recorded twice"}, ", "), func(t *testing.T) {
					record(t, method, plain, s, state{header: http.Header{"Key": {"placeholder"}}, twice: true})
				})
			}
		}
		// On their own, as a recorder could read a reply differently for an escape in it or a field beside its token
		for _, r := range []route{
			{"listed name written with an escape", plain.path, `{"user\u006eame":"placeholder"}`, `{"username":""}`},
			{"listed name beside a token", "/api/v2/websockets_token/", `{"token":"placeholder","user":"placeholder"}`, `{"token":"redacted","user":""}`},
		} {
			t.Run(r.name, func(t *testing.T) {
				record(t, http.MethodGet, r, shape{}, state{})
			})
		}
		return
	}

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

	t.Run("recording that loads the exclusion list filters with it", func(t *testing.T) {
		// Serial, so that no other test loads the list between a reset and the recording after it
		m.Lock()
		saved, wasSet := excludedList, set
		m.Unlock()
		initial, err := os.ReadFile(filePath)
		require.NoError(t, err, "the recording must be readable")
		t.Cleanup(func() {
			m.Lock()
			excludedList, set = saved, wasSet
			m.Unlock()
			assert.NoError(t, os.WriteFile(filePath, initial, 0o644), "the recording should be restored")
		})

		const query, wantQuery = "?currency=btc&real_name=sample&login=sample", "currency=btc&login=&real_name="
		payload := []byte(`[{"currency":"btc","name":"sample","user":"sample","login":"sample"}]`)
		// A bare GET with an array reply comes first, and a JSON POST before the form one, as in the recordings below
		for _, tc := range []struct {
			name, method, query, body, wantQuery, wantBody string
			form, otherRoute                               bool
		}{
			{name: "GET without a query", method: http.MethodGet},
			{name: "GET with a query", method: http.MethodGet, query: query, wantQuery: wantQuery},
			{name: "POST with a JSON body", method: http.MethodPost, body: `[{"side":"buy","user":"sample"}]`, wantBody: `[{"side":"buy","user":"sample"}]`},
			{name: "POST with a JSON object body", method: http.MethodPost, body: `{"side":"buy","user":"sample"}`, wantBody: `{"side":"buy","user":"sample"}`},
			{name: "POST with a query and a JSON object body", method: http.MethodPost, query: query, body: `{"side":"buy","user":"sample"}`, wantQuery: wantQuery, wantBody: `{"side":"buy","user":"sample"}`},
			{name: "POST with a query and a form body", method: http.MethodPost, query: query, body: "side=buy&user=sample&login=sample", form: true, wantQuery: wantQuery, wantBody: "login=&side=buy&user="},
			{name: "GET with a query into a recording with another route", method: http.MethodGet, query: query, wantQuery: wantQuery, otherRoute: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				// Keyed first, so that nothing an unkeyed recording leaves behind can hide an unfiltered header
				for _, credentialHeader := range []bool{true, false} {
					name := "without a credential header"
					if credentialHeader {
						name = "with a credential header"
					}
					t.Run(name, func(t *testing.T) {
						recording := `{"routes": null}`
						if tc.otherRoute {
							recording = `{"routes": {"/test/other": {"GET": [{"data": []}]}}}`
						}
						require.NoError(t, os.WriteFile(filePath, []byte(recording), 0o644), "the recording must be written")
						var body []byte
						if tc.body != "" {
							body = []byte(tc.body)
						}
						resp := makeResponse(t, tc.method, "/test/first"+tc.query, body)
						if credentialHeader {
							if resp.Request.Header == nil {
								resp.Request.Header = http.Header{}
							}
							resp.Request.Header.Set("Key", "sample")
						}
						if tc.form {
							resp.Request.Header.Set(contentType, applicationURLEncoded)
						}
						t.Cleanup(func() { assert.NoError(t, resp.Body.Close(), "closing the response should succeed") })
						m.Lock()
						excludedList, set = Exclusion{}, false
						m.Unlock()
						require.NoError(t, HTTPRecord(resp, service, payload, 4), "recording with the list unloaded must succeed")

						raw, err := os.ReadFile(filePath)
						require.NoError(t, err, "the recording must be readable")
						var recorded VCRMock
						require.NoError(t, json.Unmarshal(raw, &recorded), "the recording must decode")
						entries := recorded.Routes["/test/first"][tc.method]
						require.Len(t, entries, 1, "the recording must have one entry")
						assert.Equal(t, tc.wantQuery, entries[0].QueryString, "the query should blank only excluded values")
						assert.Equal(t, tc.wantBody, entries[0].BodyParams, "the body should be filtered as its content type requires")
						if credentialHeader {
							assert.Equal(t, []string{""}, entries[0].Headers["Key"], "the credential header should be blanked")
						}
						assert.JSONEq(t, `[{"currency":"btc","name":"","user":"","login":""}]`, string(entries[0].Data), "the response should blank only excluded fields")
					})
				}
			})
		}
	})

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

	t.Run("concurrent recordings each keep their entry", func(t *testing.T) {
		// Each barrier expects 20 arrivals. Holding the file lock across GetBody, the returned reader's first Read or the
		// Read that supplies its last byte makes a waiter time out or the twentieth arrival's TryLock fail
		const recordings = 20
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		gotBody, startedRead, readBody := newBarrier(ctx.Done(), recordings), newBarrier(ctx.Done(), recordings), newBarrier(ctx.Done(), recordings)
		bodies := make([][]byte, recordings)
		resps := make([]*http.Response, recordings)
		for i := range resps {
			bodies[i] = []byte(`{"recording":` + strconv.Itoa(i) + `}`)
			resp := makeResponse(t, http.MethodPost, "https://api.abc.com/test/concurrent/"+strconv.Itoa(i), bodies[i])
			t.Cleanup(func() { assert.NoError(t, resp.Body.Close(), "Close should not error") })
			// The transport has read a sent request's own body, so only GetBody can supply it
			resp.Request.Body = http.NoBody
			getBody := resp.Request.GetBody
			resp.Request.GetBody = func() (io.ReadCloser, error) {
				gotBody.wait()
				body, err := getBody()
				return &heldReader{ReadCloser: body, size: len(bodies[i]), atStart: startedRead.wait, atEnd: readBody.wait}, err
			}
			resps[i] = resp
		}
		var wg sync.WaitGroup
		for _, resp := range resps {
			wg.Go(func() {
				assert.NoError(t, HTTPRecord(resp, service, content, 4), "HTTPRecord should not error when recording concurrently")
			})
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Minute):
			require.FailNow(t, "every recording must return within a minute")
		}
		for _, b := range []struct {
			point string
			*barrier
		}{{"GetBody", gotBody}, {"its first body read", startedRead}, {"the end of its body", readBody}} {
			assert.Equalf(t, int32(recordings), b.arrived.Load(), "HTTPRecord should reach %s once for each request", b.point)
			assert.Falsef(t, b.timedOut.Load(), "HTTPRecord should reach %s for every request before waiting for another recording", b.point)
			assert.Falsef(t, b.lockHeld.Load(), "HTTPRecord should not hold its file lock while every request is at %s", b.point)
		}
		payload, err := os.ReadFile(filePath)
		require.NoError(t, err, "ReadFile must not error")
		var recorded VCRMock
		require.NoError(t, json.Unmarshal(payload, &recorded), "Unmarshal must not error")
		for i, body := range bodies {
			entries := recorded.Routes["/test/concurrent/"+strconv.Itoa(i)][http.MethodPost]
			if assert.Lenf(t, entries, 1, "HTTPRecord should keep one entry for recording %d", i) {
				assert.JSONEqf(t, string(body), entries[0].BodyParams, "HTTPRecord should keep recording %d's own request body", i)
			}
		}
	})

	// Cases share the recorded mock file and run in order
	t.Run("credentials and session secrets are filtered and replay still matches", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filePath, []byte(`{"routes": null}`), 0o644), "WriteFile must not error")

		// CREDS stands in for each request's credentials, which differ between recording, recording again and replay
		withCredentials := func(s, label string) string { return strings.ReplaceAll(s, "CREDS", label) }
		encode := func(payload string) string { return base64.StdEncoding.EncodeToString([]byte(payload)) }
		tcs := []struct {
			name       string
			method     string
			path       string
			query      string
			header     map[string]string
			body       string
			payload    string
			response   string
			wantQuery  string
			wantBody   string
			wantHeader http.Header
			replay     string
			emptyBody  bool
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
			{
				name:       "LBank server time named data on another path",
				method:     http.MethodGet,
				path:       "/v2/timestamp.do",
				header:     map[string]string{contentType: applicationJSON},
				response:   `{"data":1700000000000,"error_code":0,"msg":"Success","result":"true","ts":1700000000000}`,
				wantHeader: http.Header{contentType: {applicationJSON}},
				replay:     `{"data":1700000000000,"error_code":0,"msg":"Success","result":"true","ts":1700000000000}`,
			},
			{
				name:       "LBank currency pairs named data on another path",
				method:     http.MethodGet,
				path:       "/v2/currencyPairs.do",
				header:     map[string]string{contentType: applicationJSON},
				response:   `{"data":["btc_usdt","eth_usdt","btc3l_usdt"],"error_code":0,"msg":"Success","result":"true","ts":1700000000000}`,
				wantHeader: http.Header{contentType: {applicationJSON}},
				replay:     `{"data":["btc_usdt","eth_usdt","btc3l_usdt"],"error_code":0,"msg":"Success","result":"true","ts":1700000000000}`,
			},
			{
				name:       "JSON body credentials in a string held in a list",
				method:     http.MethodPost,
				path:       "/v1/private/echo-list",
				header:     map[string]string{contentType: applicationJSON},
				body:       `{"echo":["{\"api_key\":\"CREDS-echo-key\"}","plain"]}`,
				response:   `{"echo":["{\"api_key\":\"CREDS-echo-key\"}","plain"]}`,
				wantBody:   `{"echo":["{\"api_key\":\"redacted\"}","plain"]}`,
				wantHeader: http.Header{contentType: {applicationJSON}},
				replay:     `{"echo":["{\"api_key\":\"redacted\"}","plain"]}`,
			},
			{
				name:       "JSON array body credentials in a string element",
				method:     http.MethodPost,
				path:       "/v1/private/batch-strings",
				header:     map[string]string{contentType: applicationJSON},
				body:       `["{\"api_key\":\"CREDS-batch-key\",\"symbol\":\"BTC_USDT\"}","ETH_USDT"]`,
				response:   `{"code":0}`,
				wantBody:   `["{\"api_key\":\"redacted\",\"symbol\":\"BTC_USDT\"}","ETH_USDT"]`,
				wantHeader: http.Header{contentType: {applicationJSON}},
				replay:     `{"code":0}`,
			},
			{
				name:       "large integers beside JSON array body credentials",
				method:     http.MethodPost,
				path:       "/v1/private/cancel-batch",
				header:     map[string]string{contentType: applicationJSON},
				body:       `[9007199254740993,{"apiKey":"CREDS-batch-key","price":1.50}]`,
				response:   `{"apiKey":"CREDS-response-key","orderId":9007199254740993,"price":1.50}`,
				wantBody:   `[9007199254740993,{"apiKey":"redacted","price":1.50}]`,
				wantHeader: http.Header{contentType: {applicationJSON}},
				replay:     `{"apiKey":"redacted","orderId":9007199254740993,"price":1.50}`,
			},
			{
				name:       "large integers in a JSON string beside credentials",
				method:     http.MethodPost,
				path:       "/v1/private/amend-order",
				header:     map[string]string{contentType: applicationJSON},
				body:       `{"order":"{\"id\":9007199254740993,\"sign\":\"CREDS-order-signature\"}"}`,
				response:   `{"original":"{\"id\":9007199254740993,\"sign\":\"CREDS-order-signature\"}"}`,
				wantBody:   `{"order":"{\"id\":9007199254740993,\"sign\":\"redacted\"}"}`,
				wantHeader: http.Header{contentType: {applicationJSON}},
				replay:     `{"original":"{\"id\":9007199254740993,\"sign\":\"redacted\"}"}`,
			},
			{
				name:       "JSON body and response objects under credential names",
				method:     http.MethodPost,
				path:       "/v1/private/sign-order",
				header:     map[string]string{contentType: applicationJSON},
				body:       `{"order":{"price":"1","symbol":"BTC_USDT"},"signature":{"nonce":1700000000000,"value":"CREDS-object-signature"}}`,
				response:   `{"apiSecret":{"value":"CREDS-response-secret"},"order":{"id":"1234","secret":"CREDS-order-secret"}}`,
				wantBody:   `{"order":{"price":"1","symbol":"BTC_USDT"},"signature":null}`,
				wantHeader: http.Header{contentType: {applicationJSON}},
				replay:     `{"apiSecret":null,"order":{"id":"1234","secret":"redacted"}}`,
			},
			{
				name:   "text/plain payload credentials",
				method: http.MethodPost,
				path:   "/v1/account/transfer/btc",
				header: map[string]string{
					contentType:          textPlain,
					"X-Gemini-Apikey":    "CREDS-gemini-key",
					"X-Gemini-Signature": "CREDS-gemini-signature",
				},
				payload:  `{"amount":"1","apiKey":"CREDS-payload-key","nonce":"1700000000000","params":{"secret":"CREDS-payload-secret","sourceAccount":"primary"},"request":"/v1/account/transfer/btc"}`,
				response: `{"amount":"1","currency":"BTC","status":"Complete"}`,
				wantBody: `{"amount":"1","apiKey":"redacted","nonce":"1700000000000","params":{"secret":"redacted","sourceAccount":"primary"},"request":"/v1/account/transfer/btc"}`,
				wantHeader: http.Header{
					contentType:          {textPlain},
					"X-Gemini-Apikey":    {""},
					geminiPayloadHeader:  {encode(`{"amount":"1","apiKey":"redacted","nonce":"1700000000000","params":{"secret":"redacted","sourceAccount":"primary"},"request":"/v1/account/transfer/btc"}`)},
					"X-Gemini-Signature": {""},
				},
				replay: `{"amount":"1","currency":"BTC","status":"Complete"}`,
			},
			{
				name:   "text/plain payload names in the exclusion list",
				method: http.MethodPost,
				path:   "/v1/account/create",
				header: map[string]string{
					contentType:          textPlain,
					"X-Gemini-Apikey":    "CREDS-gemini-key",
					"X-Gemini-Signature": "CREDS-gemini-signature",
				},
				payload:  `{"name":"My Secondary Account","nonce":"1700000000000","request":"/v1/account/create","type":"exchange"}`,
				response: `{"account":"my-secondary-account","name":"My Secondary Account","type":"exchange"}`,
				wantBody: `{"name":"My Secondary Account","nonce":"1700000000000","request":"/v1/account/create","type":"exchange"}`,
				wantHeader: http.Header{
					contentType:          {textPlain},
					"X-Gemini-Apikey":    {""},
					geminiPayloadHeader:  {encode(`{"name":"My Secondary Account","nonce":"1700000000000","request":"/v1/account/create","type":"exchange"}`)},
					"X-Gemini-Signature": {""},
				},
				replay: `{"account":"my-secondary-account","name":"","type":"exchange"}`,
			},
			{
				name:   "text/plain payload whose base64 holds a slash",
				method: http.MethodPost,
				path:   "/v1/deposit/bitcoin/newAddress",
				header: map[string]string{
					contentType:          textPlain,
					"X-Gemini-Apikey":    "CREDS-gemini-key",
					"X-Gemini-Signature": "CREDS-gemini-signature",
				},
				payload:  `{"label":"trading?","nonce":"1700000000000","request":"/v1/deposit/bitcoin/newAddress","signature":"CREDS-payload-signature"}`,
				response: `{"address":"placeholder-address","label":"trading?"}`,
				wantBody: `{"label":"trading?","nonce":"1700000000000","request":"/v1/deposit/bitcoin/newAddress","signature":"redacted"}`,
				wantHeader: http.Header{
					contentType:          {textPlain},
					"X-Gemini-Apikey":    {""},
					geminiPayloadHeader:  {encode(`{"label":"trading?","nonce":"1700000000000","request":"/v1/deposit/bitcoin/newAddress","signature":"redacted"}`)},
					"X-Gemini-Signature": {""},
				},
				replay: `{"address":"placeholder-address","label":"trading?"}`,
			},
			{
				name:   "text/plain payload holding a plus sign and a percent escape is stored as sent",
				method: http.MethodPost,
				path:   "/v1/deposit/btc/newAddress",
				header: map[string]string{
					contentType:          textPlain,
					"X-Gemini-Apikey":    "CREDS-gemini-key",
					"X-Gemini-Signature": "CREDS-gemini-signature",
				},
				payload:  `{"label":"savings+fees%2F2026~","nonce":"1700000000000","request":"/v1/deposit/btc/newAddress"}`,
				response: `{"address":"placeholder-address","label":"savings+fees%2F2026~"}`,
				wantBody: `{"label":"savings+fees%2F2026~","nonce":"1700000000000","request":"/v1/deposit/btc/newAddress"}`,
				wantHeader: http.Header{
					contentType:          {textPlain},
					"X-Gemini-Apikey":    {""},
					geminiPayloadHeader:  {encode(`{"label":"savings+fees%2F2026~","nonce":"1700000000000","request":"/v1/deposit/btc/newAddress"}`)},
					"X-Gemini-Signature": {""},
				},
				replay: `{"address":"placeholder-address","label":"savings+fees%2F2026~"}`,
			},
			{
				name:   "text/plain payload whose credential needs no change is stored as sent",
				method: http.MethodPost,
				path:   "/v1/heartbeat",
				header: map[string]string{
					contentType:          textPlain,
					"X-Gemini-Apikey":    "CREDS-gemini-key",
					"X-Gemini-Signature": "CREDS-gemini-signature",
				},
				payload:  `{"request": "/v1/heartbeat", "nonce": "1700000000000", "signature": null}`,
				response: `{"result":"ok"}`,
				wantBody: `{"request": "/v1/heartbeat", "nonce": "1700000000000", "signature": null}`,
				wantHeader: http.Header{
					contentType:          {textPlain},
					"X-Gemini-Apikey":    {""},
					geminiPayloadHeader:  {encode(`{"request": "/v1/heartbeat", "nonce": "1700000000000", "signature": null}`)},
					"X-Gemini-Signature": {""},
				},
				replay: `{"result":"ok"}`,
			},
			{
				name:       "JSON body whose credential needs no change is stored as sent",
				method:     http.MethodPost,
				path:       "/v1/private/cancel-all",
				header:     map[string]string{contentType: applicationJSON},
				body:       `{"symbol": "BTC_USDT", "signature": null}`,
				response:   `{"code":0}`,
				wantBody:   `{"symbol": "BTC_USDT", "signature": null}`,
				wantHeader: http.Header{contentType: {applicationJSON}},
				replay:     `{"code":0}`,
			},
			{
				name:       "JSON body repeating credential members whose last occurrences need no change",
				method:     http.MethodPost,
				path:       "/v1/private/amend-all",
				header:     map[string]string{contentType: applicationJSON},
				body:       `{"api_key":"CREDS-first-key","api_key":"redacted","params":{"sig":"CREDS-first-signature","sig":null},"symbol":"BTC_USDT"}`,
				response:   `{"code":0}`,
				wantBody:   `{"api_key":"redacted","params":{"sig":null},"symbol":"BTC_USDT"}`,
				wantHeader: http.Header{contentType: {applicationJSON}},
				replay:     `{"code":0}`,
			},
			{
				name:       "JSON body repeating a member name over JSON with a credential in a string",
				method:     http.MethodPost,
				path:       "/v1/private/annotate-order",
				header:     map[string]string{contentType: applicationJSON},
				body:       `{"note":"{\"sign\":\"CREDS-note-signature\"}","note":"plain","symbol":"BTC_USDT"}`,
				response:   `{"code":0}`,
				wantBody:   `{"note":"plain","symbol":"BTC_USDT"}`,
				wantHeader: http.Header{contentType: {applicationJSON}},
				replay:     `{"code":0}`,
			},
			{
				name:   "text/plain payload repeating a credential member whose last occurrence needs no change",
				method: http.MethodPost,
				path:   "/v1/order/cancel/session",
				header: map[string]string{
					contentType:          textPlain,
					"X-Gemini-Apikey":    "CREDS-gemini-key",
					"X-Gemini-Signature": "CREDS-gemini-signature",
				},
				payload:  `{"nonce":"1700000000000","request":"/v1/order/cancel/session","signature":"CREDS-payload-signature","signature":"redacted"}`,
				response: `{"result":"ok"}`,
				wantBody: `{"nonce":"1700000000000","request":"/v1/order/cancel/session","signature":"redacted"}`,
				wantHeader: http.Header{
					contentType:          {textPlain},
					"X-Gemini-Apikey":    {""},
					geminiPayloadHeader:  {encode(`{"nonce":"1700000000000","request":"/v1/order/cancel/session","signature":"redacted"}`)},
					"X-Gemini-Signature": {""},
				},
				replay: `{"result":"ok"}`,
			},
			{
				name:   "Bitfinex payload header without a body",
				method: http.MethodPost,
				path:   "/v1/balances",
				header: map[string]string{
					"X-Bfx-Apikey":    "CREDS-bitfinex-key",
					"X-Bfx-Payload":   encode(`{"apiKey":"placeholder-key","nonce":"1700000000000","request":"/v1/balances"}`),
					"X-Bfx-Signature": "CREDS-bitfinex-signature",
				},
				response: `[{"amount":"1","currency":"btc","type":"exchange"}]`,
				wantHeader: http.Header{
					"X-Bfx-Apikey":    {""},
					"X-Bfx-Payload":   {encode(`{"apiKey":"redacted","nonce":"1700000000000","request":"/v1/balances"}`)},
					"X-Bfx-Signature": {""},
				},
				replay: `[{"amount":"1","currency":"btc","type":"exchange"}]`,
			},
			{
				name:       "JSON body credentials without a content type",
				method:     http.MethodPost,
				path:       "/v1/private/untyped-order",
				header:     map[string]string{"Api-Key": "CREDS-untyped-key"},
				body:       `{"amount":"1","file_key":"CREDS-file-key"}`,
				response:   `{"code":0}`,
				wantBody:   `{"amount":"1","file_key":"redacted"}`,
				wantHeader: http.Header{"Api-Key": {""}},
				replay:     `{"code":0}`,
			},
			{
				name:       "signed query on a GET",
				method:     http.MethodGet,
				path:       "/api/v3/order",
				query:      "orderId=1&recvWindow=5000&symbol=BTCUSDT&timestamp=1700000000000&signature=CREDS-order-signature",
				header:     map[string]string{"X-Mbx-Apikey": "CREDS-binance-key"},
				response:   `{"orderId":1,"status":"NEW","symbol":"BTCUSDT"}`,
				wantQuery:  "orderId=1&recvWindow=5000&signature=&symbol=BTCUSDT&timestamp=1700000000000",
				wantHeader: http.Header{"X-Mbx-Apikey": {""}},
				replay:     `{"orderId":1,"status":"NEW","symbol":"BTCUSDT"}`,
			},
			{
				name:       "signed query on a DELETE to a path recorded for a GET",
				method:     http.MethodDelete,
				path:       "/api/v3/order",
				query:      "orderId=1&recvWindow=5000&symbol=BTCUSDT&timestamp=1700000000000&signature=CREDS-cancel-signature",
				header:     map[string]string{"X-Mbx-Apikey": "CREDS-binance-key"},
				response:   `{"orderId":1,"status":"CANCELED","symbol":"BTCUSDT"}`,
				wantQuery:  "orderId=1&recvWindow=5000&signature=&symbol=BTCUSDT&timestamp=1700000000000",
				wantHeader: http.Header{"X-Mbx-Apikey": {""}},
				replay:     `{"orderId":1,"status":"CANCELED","symbol":"BTCUSDT"}`,
			},
			{
				name:       "signed query answered with an empty list",
				method:     http.MethodGet,
				path:       "/api/v3/openOrders",
				query:      "recvWindow=5000&symbol=BTCUSDT&timestamp=1700000000000&signature=CREDS-open-orders-signature",
				header:     map[string]string{"X-Mbx-Apikey": "CREDS-binance-key"},
				response:   `[]`,
				wantQuery:  "recvWindow=5000&signature=&symbol=BTCUSDT&timestamp=1700000000000",
				wantHeader: http.Header{"X-Mbx-Apikey": {""}},
				replay:     `[]`,
			},
			{
				name:       "signed query answered with an empty object",
				method:     http.MethodPost,
				path:       "/api/v3/order/test",
				query:      "quantity=1&recvWindow=5000&side=BUY&symbol=BTCUSDT&timestamp=1700000000000&type=MARKET&signature=CREDS-test-order-signature",
				header:     map[string]string{"X-Mbx-Apikey": "CREDS-binance-key"},
				response:   `{}`,
				wantQuery:  "quantity=1&recvWindow=5000&side=BUY&signature=&symbol=BTCUSDT&timestamp=1700000000000&type=MARKET",
				wantHeader: http.Header{"X-Mbx-Apikey": {""}},
				replay:     `{}`,
			},
			{
				name:       "signed query on a form-typed GET with an empty body",
				method:     http.MethodGet,
				path:       "/v1/order/openOrders",
				query:      "AccessKeyId=CREDS-access-key-id&Signature=CREDS-query-signature&SignatureMethod=HmacSHA256&SignatureVersion=2&Timestamp=2026-12-08T00%3A00%3A00&account-id=1234&size=10&symbol=btcusdt",
				header:     map[string]string{contentType: applicationURLEncoded},
				response:   `{"data":[],"status":"ok"}`,
				wantQuery:  "AccessKeyId=&Signature=&SignatureMethod=HmacSHA256&SignatureVersion=2&Timestamp=2026-12-08T00%3A00%3A00&account-id=1234&size=10&symbol=btcusdt",
				wantHeader: http.Header{contentType: {applicationURLEncoded}},
				replay:     `{"data":[],"status":"ok"}`,
				emptyBody:  true,
			},
			{
				name:   "header credentials on a GET with an empty body",
				method: http.MethodGet,
				path:   "/api/v4/futures/usdt/orders",
				query:  "contract=BTC_USDT&status=open",
				header: map[string]string{
					"Accept":              applicationJSON,
					contentType:           applicationJSON,
					"Key":                 "CREDS-gate-key",
					"Sign":                "CREDS-gate-signature",
					"Timestamp":           "1700000000",
					"X-Gate-Size-Decimal": "1",
				},
				response:  `[{"contract":"BTC_USDT","id":1}]`,
				wantQuery: "contract=BTC_USDT&status=open",
				wantHeader: http.Header{
					"Accept":              {applicationJSON},
					contentType:           {applicationJSON},
					"Key":                 {""},
					"Sign":                {""},
					"Timestamp":           {"1700000000"},
					"X-Gate-Size-Decimal": {"1"},
				},
				replay:    `[{"contract":"BTC_USDT","id":1}]`,
				emptyBody: true,
			},
			{
				name:   "header credentials on a form-typed GET with an empty body",
				method: http.MethodGet,
				path:   "/v5/account/wallet-balance",
				query:  "accountType=UNIFIED&coin=USDT",
				header: map[string]string{
					contentType:          applicationURLEncoded,
					"X-Bapi-Api-Key":     "CREDS-bybit-key",
					"X-Bapi-Recv-Window": "5000",
					"X-Bapi-Sign":        "CREDS-bybit-signature",
					"X-Bapi-Timestamp":   "1700000000000",
				},
				response:  `{"result":{"list":[]},"retCode":0}`,
				wantQuery: "accountType=UNIFIED&coin=USDT",
				wantHeader: http.Header{
					contentType:          {applicationURLEncoded},
					"X-Bapi-Api-Key":     {""},
					"X-Bapi-Recv-Window": {"5000"},
					"X-Bapi-Sign":        {""},
					"X-Bapi-Timestamp":   {"1700000000000"},
				},
				replay:    `{"result":{"list":[]},"retCode":0}`,
				emptyBody: true,
			},
			{
				name:   "query credential made only of digits",
				method: http.MethodGet,
				path:   "/api/v2/private/cancel_transfer_by_id",
				query:  "currency=BTC&id=1&tfa=123456",
				header: map[string]string{
					"Authorization": "deri-hmac-sha256 id=CREDS-deribit-key,ts=1700000000000,sig=CREDS-deribit-signature,nonce=1",
					contentType:     applicationJSON,
				},
				response:   `{"id":1,"jsonrpc":"2.0","result":{"id":1,"state":"cancelled"}}`,
				wantQuery:  "currency=BTC&id=1&tfa=",
				wantHeader: http.Header{"Authorization": {""}, contentType: {applicationJSON}},
				replay:     `{"id":1,"jsonrpc":"2.0","result":{"id":1,"state":"cancelled"}}`,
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
				if tc.payload != "" {
					req.Header.Set(geminiPayloadHeader, encode(withCredentials(tc.payload, label)))
				}
				if body := withCredentials(tc.body, label); body != "" {
					req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }
				}
				if tc.emptyBody {
					req.Body = http.NoBody
					req.GetBody = func() (io.ReadCloser, error) { return http.NoBody, nil }
				}
				err = HTTPRecord(&http.Response{Request: req}, service, []byte(withCredentials(tc.response, label)), 0)
				require.NoErrorf(t, err, "HTTPRecord must not error for %s", tc.name)
				// Checked before the next write, which could filter what this one stored
				t.Run(tc.name+" when "+label, func(t *testing.T) {
					written, err := os.ReadFile(filePath)
					require.NoError(t, err, "ReadFile must not error")
					assert.NotContainsf(t, string(written), "recorded-", "the recording should hold no credentials or session secrets once %s is %s", tc.name, label)
					var current VCRMock
					require.NoError(t, json.Unmarshal(written, &current), "Unmarshal must not error")
					entries := current.Routes[tc.path][tc.method]
					require.Lenf(t, entries, 1, "recording %s must leave one entry", tc.name)
					assert.Equalf(t, tc.wantQuery, entries[0].QueryString, "the query string of %s should be filtered once it is %s", tc.name, label)
					assert.Equalf(t, tc.wantBody, entries[0].BodyParams, "the body of %s should be filtered once it is %s", tc.name, label)
					assert.Equalf(t, map[string][]string(tc.wantHeader), entries[0].Headers, "the headers of %s should be filtered once it is %s", tc.name, label)
				})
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

		server, err := NewVCRServer(filePath)
		require.NoError(t, err, "NewVCRServer must not error")
		t.Cleanup(server.Close)
		client, serverURL := server.Client(), server.URL
		for _, tc := range tcs {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				target := serverURL + tc.path
				if tc.query != "" {
					target += "?" + withCredentials(tc.query, "replayed")
				}
				req, err := http.NewRequestWithContext(t.Context(), tc.method, target, strings.NewReader(withCredentials(tc.body, "replayed")))
				require.NoError(t, err, "NewRequestWithContext must not error")
				for name, value := range tc.header {
					req.Header.Set(name, withCredentials(value, "replayed"))
				}
				if tc.payload != "" {
					req.Header.Set(geminiPayloadHeader, encode(withCredentials(tc.payload, "replayed")))
				}
				resp, err := client.Do(req)
				require.NoError(t, err, "Do must not error")
				body, err := io.ReadAll(resp.Body)
				assert.NoError(t, resp.Body.Close(), "Close should not error")
				require.NoError(t, err, "ReadAll must not error")
				require.Equal(t, http.StatusOK, resp.StatusCode, "replay must find the recorded response")
				// Compared as text, as JSONEq reads numbers as float64 and would pass a rounded integer
				assert.Equal(t, tc.replay, strings.TrimSpace(string(body)), "replay should return the recorded response")
			})
		}
	})

	// Cases share the recorded mock file and run in order
	t.Run("JSON held in a string compares in one form whatever its key order", func(t *testing.T) {
		const path = "/api/v5/users/subaccount/modify-apikey"
		record := func(body, response string) {
			t.Helper()
			parsed, err := url.Parse("https://api.example.com" + path)
			require.NoError(t, err, "url.Parse must not error")
			req := &http.Request{Method: http.MethodPost, URL: parsed, Header: http.Header{contentType: {applicationJSON}}}
			req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }
			require.NoError(t, HTTPRecord(&http.Response{Request: req}, service, []byte(response), 0), "HTTPRecord must not error")
		}
		const readOnly = `{"perm":"read_only"}`
		const trade = `{"perm":"trade"}`
		record(`{"label":"desk","settings":"{\"perm\":\"read_only\",\"passphrase\":\"recorded-passphrase\"}"}`, readOnly)
		const redactedAlready = `{"label":"desk","settings":"{\"perm\":\"read_only\",\"passphrase\":\"redacted\"}"}`
		record(redactedAlready, readOnly)
		record(`{"label":"desk","settings":"{\"perm\":\"trade\",\"passphrase\":\"recorded-passphrase\"}"}`, trade)

		recording, err := os.ReadFile(filePath)
		require.NoError(t, err, "ReadFile must not error")
		var vcr VCRMock
		require.NoError(t, json.Unmarshal(recording, &vcr), "Unmarshal must not error")
		entries := vcr.Routes[path][http.MethodPost]
		require.Len(t, entries, 2, "recording a request again with its credentials already redacted must replace its entry")
		assert.Equal(t, []string{
			redactedAlready,
			`{"label":"desk","settings":"{\"passphrase\":\"redacted\",\"perm\":\"trade\"}"}`,
		}, []string{entries[0].BodyParams, entries[1].BodyParams}, "a request whose credentials already read redacted should be recorded as sent and another request should keep its own entry")

		server, err := NewVCRServer(filePath)
		require.NoError(t, err, "NewVCRServer must not error")
		t.Cleanup(server.Close)
		client, serverURL := server.Client(), server.URL
		for _, tc := range []struct {
			name string
			body string
			want string
		}{
			{name: "redacted in the order recorded", body: redactedAlready, want: readOnly},
			{name: "replayed credentials in another order", body: `{"label":"desk","settings":"{\"passphrase\":\"replayed-passphrase\",\"perm\":\"read_only\"}"}`, want: readOnly},
			{name: "redacted in another order than recorded", body: `{"label":"desk","settings":"{\"perm\":\"trade\",\"passphrase\":\"redacted\"}"}`, want: trade},
			{name: "replayed credentials in the order sent", body: `{"label":"desk","settings":"{\"perm\":\"trade\",\"passphrase\":\"replayed-passphrase\"}"}`, want: trade},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, serverURL+path, strings.NewReader(tc.body))
				require.NoError(t, err, "NewRequestWithContext must not error")
				req.Header.Set(contentType, applicationJSON)
				resp, err := client.Do(req)
				require.NoError(t, err, "Do must not error")
				body, err := io.ReadAll(resp.Body)
				assert.NoError(t, resp.Body.Close(), "Close should not error")
				require.NoError(t, err, "ReadAll must not error")
				require.Equal(t, http.StatusOK, resp.StatusCode, "replay must find the recorded response")
				assert.Equal(t, tc.want, strings.TrimSpace(string(body)), "replay should return the response recorded for the request")
			})
		}
	})

	// Cases share the recorded mock file and run in order
	t.Run("recording a request again replaces only its own entry", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			method    string
			mediaType string
			query     string
			body      string
		}{
			{name: "query on a get", method: http.MethodGet, query: "signature=CREDS&symbol=SYMBOL&timestamp=NONCE"},
			{name: "query on a post", method: http.MethodPost, query: "signature=CREDS&symbol=SYMBOL&timestamp=NONCE"},
			{name: "query on a delete", method: http.MethodDelete, query: "apiKey=CREDS&nonce=NONCE&symbol=SYMBOL"},
			{name: "form body", method: http.MethodPost, mediaType: applicationURLEncoded, body: "nonce=NONCE&passphrase=CREDS&symbol=SYMBOL"},
			{name: "json object body", method: http.MethodPost, mediaType: applicationJSON, body: `{"apiSecret":"CREDS","nonce":NONCE,"symbol":"SYMBOL"}`},
			{name: "json object body on a delete", method: http.MethodDelete, mediaType: applicationJSON, body: `{"apiSecret":"CREDS","nonce":NONCE,"symbol":"SYMBOL"}`},
			{name: "json object body on a put", method: http.MethodPut, mediaType: applicationJSON, body: `{"apiSecret":"CREDS","nonce":NONCE,"symbol":"SYMBOL"}`},
			{name: "json object body on a patch", method: http.MethodPatch, mediaType: applicationJSON, body: `{"apiSecret":"CREDS","nonce":NONCE,"symbol":"SYMBOL"}`},
			{name: "json array body", method: http.MethodPost, mediaType: applicationJSON, body: `[{"apiKey":"CREDS","nonce":NONCE,"symbol":"XRP_USDT"},{"apiKey":"CREDS","nonce":NONCE,"symbol":"SYMBOL"},{"apiKey":"CREDS","nonce":NONCE,"symbol":"DOGE_USDT"}]`},
			{name: "text/plain payload", method: http.MethodPost, mediaType: textPlain, body: `{"apiSecret":"CREDS","nonce":NONCE,"symbol":"SYMBOL"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				path := "/test/rerecord/" + strings.ReplaceAll(tc.name, " ", "-")
				sent := make(map[string]http.Header)
				record := func(method, symbol, credentials, nonce string, header http.Header) {
					t.Helper()
					values := strings.NewReplacer("SYMBOL", symbol, "CREDS", credentials, "NONCE", nonce)
					parsed, err := url.Parse("https://api.abc.com" + path + "?" + values.Replace(tc.query))
					require.NoError(t, err, "url.Parse must not error")
					req := &http.Request{Method: method, URL: parsed, Header: header}
					if tc.mediaType != "" {
						req.Header.Set(contentType, tc.mediaType)
					}
					if body := values.Replace(tc.body); tc.mediaType == textPlain {
						req.Header.Set(geminiPayloadHeader, base64.StdEncoding.EncodeToString([]byte(body)))
					} else if body != "" {
						req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }
					}
					sent[symbol] = header.Clone()
					if tc.mediaType == textPlain {
						recorded := strings.NewReplacer("SYMBOL", symbol, "CREDS", redactedValue, "NONCE", nonce)
						sent[symbol].Set(geminiPayloadHeader, base64.StdEncoding.EncodeToString([]byte(recorded.Replace(tc.body))))
					}
					response := `{"method":"` + method + `","nonce":"` + nonce + `","symbol":"` + symbol + `"}`
					require.NoError(t, HTTPRecord(&http.Response{Request: req}, service, []byte(response), 0), "HTTPRecord must not error")
				}
				otherMethod := http.MethodGet
				if tc.method == http.MethodGet {
					otherMethod = http.MethodPost
				}
				// The query and body of the last request recorded below, under another method
				record(otherMethod, "BTC_USDT", "second-credentials", "4", http.Header{"X-Recording": {"other"}})
				// Recorded with its own query, as the other method's entries are matched by query alone
				otherURL, err := url.Parse("https://api.abc.com" + path + "?symbol=ADA_USDT")
				require.NoError(t, err, "url.Parse must not error")
				otherRequest := &http.Request{Method: otherMethod, URL: otherURL, Header: http.Header{"X-Recording": {"other"}}}
				require.NoError(t, HTTPRecord(&http.Response{Request: otherRequest}, service, []byte(`{"method":"`+otherMethod+`","nonce":"5","symbol":"ADA_USDT"}`), 0), "HTTPRecord must not error")
				// Entries the re-record below must leave alone, though they hold the query and body of the entry it replaces:
				// an exact copy at its index under a third method, and a lone entry with other headers and response under a fourth
				thirdMethod, fourthMethod := http.MethodPatch, http.MethodDelete
				if tc.method == http.MethodPatch {
					thirdMethod = http.MethodPut
				}
				if tc.method == http.MethodDelete {
					fourthMethod = http.MethodPut
				}
				record(thirdMethod, "ETH_USDT", "first-credentials", "1", http.Header{"X-Recording": {"first"}, "X-Sub-Account": {"desk"}})
				// Recorded directly, as record names its own method in the response
				values := strings.NewReplacer("SYMBOL", "BTC_USDT", "CREDS", "first-credentials", "NONCE", "2")
				copyRequest, err := http.NewRequestWithContext(t.Context(), thirdMethod, "https://api.abc.com"+path+"?"+values.Replace(tc.query), strings.NewReader(values.Replace(tc.body)))
				require.NoError(t, err, "NewRequestWithContext must not error")
				copyRequest.Header = http.Header{"X-Recording": {"first"}, "X-Sub-Account": {"desk"}}
				if tc.mediaType != "" {
					copyRequest.Header.Set(contentType, tc.mediaType)
				}
				if tc.mediaType == textPlain {
					copyRequest.Header.Set(geminiPayloadHeader, base64.StdEncoding.EncodeToString([]byte(values.Replace(tc.body))))
				}
				require.NoError(t, HTTPRecord(&http.Response{Request: copyRequest}, service, []byte(`{"method":"`+tc.method+`","nonce":"2","symbol":"BTC_USDT"}`), 0), "HTTPRecord must not error")
				record(fourthMethod, "BTC_USDT", "first-credentials", "2", http.Header{"X-Recording": {"other"}})
				// The replaced entry's request and headers at its index under a fifth method, with that method's own responses
				fifthMethod := http.MethodPost
				if tc.method == http.MethodGet || tc.method == http.MethodPost {
					fifthMethod = http.MethodPut
				}
				record(fifthMethod, "ETH_USDT", "first-credentials", "1", http.Header{"X-Recording": {"first"}, "X-Sub-Account": {"desk"}})
				record(fifthMethod, "BTC_USDT", "first-credentials", "2", http.Header{"X-Recording": {"first"}, "X-Sub-Account": {"desk"}})
				recorded, err := os.ReadFile(filePath)
				require.NoError(t, err, "ReadFile must not error")
				var before VCRMock
				require.NoError(t, json.Unmarshal(recorded, &before), "Unmarshal must not error")
				require.Len(t, before.Routes[path][otherMethod], 2, "recording another method twice must store two entries")
				assert.JSONEq(t, `{"method":"`+otherMethod+`","nonce":"4","symbol":"BTC_USDT"}`, string(before.Routes[path][otherMethod][0].Data), "recording another method should store its response")
				assert.JSONEq(t, `{"method":"`+otherMethod+`","nonce":"5","symbol":"ADA_USDT"}`, string(before.Routes[path][otherMethod][1].Data), "recording another method again should store its second response")
				assert.Len(t, before.Routes[path][thirdMethod], 2, "recording a third method twice should store two entries")
				assert.Len(t, before.Routes[path][fourthMethod], 1, "recording a fourth method should store one entry")
				assert.Len(t, before.Routes[path][fifthMethod], 2, "recording a fifth method twice should store two entries")
				record(tc.method, "ETH_USDT", "first-credentials", "1", http.Header{"X-Recording": {"first"}, "X-Sub-Account": {"desk"}})
				record(tc.method, "BTC_USDT", "first-credentials", "2", http.Header{"X-Recording": {"first"}, "X-Sub-Account": {"desk"}})
				record(tc.method, "LTC_USDT", "first-credentials", "3", http.Header{"X-Recording": {"first"}, "X-Sub-Account": {"desk"}})
				record(tc.method, "BTC_USDT", "second-credentials", "4", http.Header{"X-Recording": {"second"}})

				recording, err := os.ReadFile(filePath)
				require.NoError(t, err, "ReadFile must not error")
				var vcr VCRMock
				require.NoError(t, json.Unmarshal(recording, &vcr), "Unmarshal must not error")
				pathEntries, err := json.Marshal(vcr.Routes[path])
				require.NoError(t, err, "Marshal must not error")
				assert.NotContains(t, string(pathEntries), "-credentials", "no method's entries should keep a credential as sent")
				assert.Equal(t, before.Routes[path][otherMethod], vcr.Routes[path][otherMethod], "recording a request again should keep the route's entries for other methods as recorded")
				assert.Equal(t, before.Routes[path][thirdMethod], vcr.Routes[path][thirdMethod], "recording a request again should keep another method's entries for the same requests")
				assert.Equal(t, before.Routes[path][fourthMethod], vcr.Routes[path][fourthMethod], "recording a request again should keep another method's lone entry for the same request")
				assert.Equal(t, before.Routes[path][fifthMethod], vcr.Routes[path][fifthMethod], "recording a request again should keep another method's own responses for the same requests")
				entries := vcr.Routes[path][tc.method]
				require.Len(t, entries, 3, "recording a request again must replace its entry")
				want := map[string]string{"BTC_USDT": "4", "ETH_USDT": "1", "LTC_USDT": "3"}
				for _, entry := range entries {
					var response map[string]string
					require.NoError(t, json.Unmarshal(entry.Data, &response), "Unmarshal must not error")
					symbol, nonce := response["symbol"], response["nonce"]
					assert.Equal(t, want[symbol], nonce, "each request should keep only its latest response")
					assert.Equal(t, tc.method, response["method"], "each entry should hold the response recorded for its own method")
					request := entry.QueryString + entry.BodyParams
					assert.Contains(t, request, symbol, "each entry should hold the request sent with its response")
					// Nonces are the only digits in a recorded request
					digits := strings.Map(func(r rune) rune {
						if r < '0' || r > '9' {
							return -1
						}
						return r
					}, request)
					assert.Equal(t, strings.Repeat(nonce, strings.Count(tc.query+tc.body, "NONCE")), digits, "each entry should hold the request sent with its response")
					assert.Equal(t, map[string][]string(sent[symbol]), entry.Headers, "each entry should hold the headers sent with its response")
					delete(want, symbol)
				}
				assert.Empty(t, want, "recording a request again should keep every other request's entry")
			})
		}
	})

	// Cases share the recorded mock file and run in order
	t.Run("recording text/plain requests matches an entry whose payload header is blank by its body", func(t *testing.T) {
		const path = "/v1/order/status"
		stored, err := json.Marshal(&VCRMock{Routes: map[string]map[string][]HTTPResponse{path: {http.MethodPost: {{
			Headers:    map[string][]string{contentType: {textPlain}, geminiPayloadHeader: {""}},
			BodyParams: `{"nonce":"1700000000000","order_id":301,"request":"/v1/order/status","signature":"redacted"}`,
			Data:       json.RawMessage(`{"order_id":301,"status":"open"}`),
		}}}}})
		require.NoError(t, err, "Marshal must not error")
		require.NoError(t, os.WriteFile(filePath, stored, 0o644), "WriteFile must not error")

		record := func(orderID, status string) {
			t.Helper()
			parsed, err := url.Parse("https://api.example.com" + path)
			require.NoError(t, err, "url.Parse must not error")
			req := &http.Request{Method: http.MethodPost, URL: parsed, Header: http.Header{contentType: {textPlain}}}
			req.Header.Set(geminiPayloadHeader, base64.StdEncoding.EncodeToString([]byte(`{"nonce":"1700000000000","order_id":`+orderID+`,"request":"/v1/order/status","signature":"placeholder-signature"}`)))
			require.NoError(t, HTTPRecord(&http.Response{Request: req}, service, []byte(`{"order_id":`+orderID+`,"status":"`+status+`"}`), 0), "HTTPRecord must not error")
		}
		type orderStatus struct {
			OrderID int64  `json:"order_id"`
			Status  string `json:"status"`
		}
		entries := func() []orderStatus {
			t.Helper()
			recording, err := os.ReadFile(filePath)
			require.NoError(t, err, "ReadFile must not error")
			var vcr VCRMock
			require.NoError(t, json.Unmarshal(recording, &vcr), "Unmarshal must not error")
			got := make([]orderStatus, 0, len(vcr.Routes[path][http.MethodPost]))
			for _, entry := range vcr.Routes[path][http.MethodPost] {
				var order orderStatus
				require.NoError(t, json.Unmarshal(entry.Data, &order), "Unmarshal must not error")
				got = append(got, order)
			}
			return got
		}

		record("302", "open")
		assert.ElementsMatch(t, []orderStatus{{OrderID: 301, Status: "open"}, {OrderID: 302, Status: "open"}}, entries(), "recording another order should keep the entry whose payload header is blank")
		record("301", "filled")
		assert.ElementsMatch(t, []orderStatus{{OrderID: 301, Status: "filled"}, {OrderID: 302, Status: "open"}}, entries(), "recording the same order again should replace the entry whose payload header is blank")
	})

	// Cases write their own recording and run in order
	t.Run("recording a request again over stored entries replaces only its own", func(t *testing.T) {
		formHeader := map[string][]string{contentType: {applicationURLEncoded}}
		for _, tc := range []struct {
			name, method, path, query, mediaType, response string
			stored, want                                   []HTTPResponse
		}{
			{
				name:      "form-typed GET without a body among GETs differing by query",
				method:    http.MethodGet,
				path:      "/v5/sample/list",
				query:     "category=linear",
				mediaType: applicationURLEncoded,
				response:  `{"category":"linear","page":2}`,
				stored: []HTTPResponse{
					{Headers: formHeader, QueryString: "category=spot", Data: json.RawMessage(`{"category":"spot"}`)},
					{Headers: formHeader, QueryString: "category=linear", Data: json.RawMessage(`{"category":"linear"}`)},
				},
				want: []HTTPResponse{
					{Headers: formHeader, QueryString: "category=spot", Data: json.RawMessage(`{"category":"spot"}`)},
					{Headers: formHeader, QueryString: "category=linear", Data: json.RawMessage(`{"category":"linear","page":2}`)},
				},
			},
			{
				name:     "DELETE whose query another entry extends",
				method:   http.MethodDelete,
				path:     "/api/v4/sample/orders",
				query:    "contract=BTC_USD&settle=usd",
				response: `{"cancelled":3}`,
				stored: []HTTPResponse{
					{Headers: map[string][]string{}, QueryString: "contract=BTC_USD&settle=usd", Data: json.RawMessage(`{"cancelled":1}`)},
					{Headers: map[string][]string{}, QueryString: "contract=BTC_USD&settle=usd&underlying=BTC_USD", Data: json.RawMessage(`{"cancelled":2}`)},
				},
				want: []HTTPResponse{
					{Headers: map[string][]string{}, QueryString: "contract=BTC_USD&settle=usd&underlying=BTC_USD", Data: json.RawMessage(`{"cancelled":2}`)},
					{Headers: map[string][]string{}, QueryString: "contract=BTC_USD&settle=usd", Data: json.RawMessage(`{"cancelled":3}`)},
				},
			},
			{
				name:     "session reply over one already redacted",
				method:   http.MethodPost,
				path:     "/api/v2/websockets_token/",
				response: `{"token":"placeholder","user_id":2}`,
				stored:   []HTTPResponse{{Headers: map[string][]string{}, Data: json.RawMessage(`{"token":"redacted","user_id":1}`)}},
				want:     []HTTPResponse{{Headers: map[string][]string{}, Data: json.RawMessage(`{"token":"redacted","user_id":2}`)}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				stored, err := json.Marshal(&VCRMock{Routes: map[string]map[string][]HTTPResponse{tc.path: {tc.method: tc.stored}}})
				require.NoError(t, err, "Marshal must not error")
				require.NoError(t, os.WriteFile(filePath, stored, 0o644), "WriteFile must not error")
				parsed, err := url.Parse("https://api.example.com" + tc.path + "?" + tc.query)
				require.NoError(t, err, "url.Parse must not error")
				req := &http.Request{Method: tc.method, URL: parsed, Header: http.Header{}}
				if tc.mediaType != "" {
					req.Header.Set(contentType, tc.mediaType)
				}
				require.NoError(t, HTTPRecord(&http.Response{Request: req}, service, []byte(tc.response), 0), "HTTPRecord must not error")

				recording, err := os.ReadFile(filePath)
				require.NoError(t, err, "ReadFile must not error")
				var vcr VCRMock
				require.NoError(t, json.Unmarshal(recording, &vcr), "Unmarshal must not error")
				entries := vcr.Routes[tc.path][tc.method]
				require.Len(t, entries, len(tc.want), "recording a request again must replace one entry")
				for i, want := range tc.want {
					assert.Equal(t, want.QueryString, entries[i].QueryString, "each entry should keep its own query, in order")
					assert.Empty(t, entries[i].BodyParams, "each entry should keep an empty body")
					assert.Equal(t, want.Headers, entries[i].Headers, "each entry should keep its own headers")
					assert.JSONEq(t, string(want.Data), string(entries[i].Data), "each entry should keep its own latest reply")
				}
			})
		}
	})

	// Not last, so that the tests after this one follow a recording this process started
	pattern := "-test.run=^" + t.Name() + "$"
	t.Run("first recordings of a fresh process", func(t *testing.T) {
		self, err := os.Executable()
		require.NoError(t, err, "the test binary must be found")
		for _, first := range []string{
			"bare GET",
			"form",
			"POST to the Bitstamp token path",
			"POST to the LBank key path",
			"POST to the KuCoin token path",
			"POST to the Kraken token path",
			"signed GET with a nil body",
			"signed POST with a nil body",
			"signed DELETE with a nil body",
			"signed GET with a form type and an empty body",
			"keyed GET with a query",
			"keyed JSON POST",
			"keyed JSON PUT",
			"keyed JSON PATCH",
			"keyed DELETE with an empty body",
			"signed JSON POST with an empty body",
			"POST with a payload header",
			"POST with a key in its payload header",
		} {
			t.Run("starting with a "+first, func(t *testing.T) {
				t.Parallel()
				// It records in a tree of its own: this process is still using its recording, and other packages' tests walk
				// the repository
				dir := filepath.Join(t.TempDir(), "exchanges", "mock")
				require.NoError(t, os.MkdirAll(dir, 0o755), "the process's directory must be created")
				require.NoError(t, os.CopyFS(filepath.Join(dir, DefaultDirectory), os.DirFS(DefaultDirectory)), "the exclusion list must be copied")
				cmd := exec.CommandContext(t.Context(), self, pattern, "-test.failfast", "-test.timeout=5m")
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), freshRecordingEnv+"="+first)
				out, err := cmd.CombinedOutput()
				require.NoErrorf(t, err, "recording in a fresh process must succeed:\n%s", out)
			})
		}
	})

	// Cases share the recorded mock file and run in order
	t.Run("recording a request again keeps another method's entries for the same request", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filePath, []byte(`{"routes": null}`), 0o644), "WriteFile must not error")
		const orderPath, orderIDPath, ordersPath = "/test/methods/order", "/test/methods/order/1234", "/test/methods/orders"
		record := func(method, target, body string, header http.Header, response string) {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), method, "https://api.abc.com"+target, strings.NewReader(body))
			require.NoError(t, err, "NewRequestWithContext must not error")
			req.Header = header.Clone()
			require.NoError(t, HTTPRecord(&http.Response{Request: req}, service, []byte(response), 0), "HTTPRecord must not error")
		}
		readRoutes := func() map[string]map[string][]HTTPResponse {
			t.Helper()
			recording, err := os.ReadFile(filePath)
			require.NoError(t, err, "ReadFile must not error")
			var vcr VCRMock
			require.NoError(t, json.Unmarshal(recording, &vcr), "Unmarshal must not error")
			return vcr.Routes
		}
		// On each of two paths a GET and a DELETE have the same query, body and headers: by query, with the GET between two
		// others so a moved entry shows and with the reply the last DELETE on that path gets so their entries match in full,
		// and by path with neither parameters nor headers, as some committed routes hold them
		signed := http.Header{"Authorization": {"Bearer placeholder-token"}}
		const cancelQuery = "?order_id=1234&symbol=BTC_USDT"
		record(http.MethodGet, orderPath+"?order_id=5678&symbol=ETH_USDT", "", signed, `{"status":"open","symbol":"ETH_USDT"}`)
		record(http.MethodGet, orderPath+cancelQuery, "", signed, `{"status":"cancelled","symbol":"BTC_USDT"}`)
		record(http.MethodGet, orderPath+"?order_id=9012&symbol=LTC_USDT", "", signed, `{"status":"open","symbol":"LTC_USDT"}`)
		record(http.MethodGet, orderIDPath, "", nil, `{"status":"open","symbol":"BTC_USDT"}`)
		// Distinct POST bodies under the DELETE's headers make an overwrite of either body visible
		jsonSigned := http.Header{"Authorization": {"Bearer placeholder-token"}, contentType: {applicationJSON}}
		record(http.MethodPost, ordersPath, `{"side":"buy","symbol":"BTC_USDT"}`, jsonSigned, `{"order_id":"2468","symbol":"BTC_USDT"}`)
		record(http.MethodPost, ordersPath, `{"side":"sell","symbol":"ETH_USDT"}`, jsonSigned, `{"order_id":"1357","symbol":"ETH_USDT"}`)
		before := readRoutes()
		require.Len(t, before[orderPath][http.MethodGet], 3, "recording three orders must store three entries")
		require.Len(t, before[orderIDPath][http.MethodGet], 1, "recording an order named in the path must store one entry")
		require.Len(t, before[ordersPath][http.MethodPost], 2, "placing two orders must store two entries")
		for _, status := range []string{"cancelling", "cancelled"} {
			response := `{"status":"` + status + `","symbol":"BTC_USDT"}`
			record(http.MethodDelete, orderPath+cancelQuery, "", signed, response)
			record(http.MethodDelete, orderIDPath, "", nil, response)
			record(http.MethodDelete, ordersPath, `{"symbols":["BTC_USDT"]}`, jsonSigned, response)
		}

		after := readRoutes()
		for _, tc := range []struct{ name, path, otherMethod string }{
			{name: "cancel by query", path: orderPath, otherMethod: http.MethodGet},
			{name: "cancel by path", path: orderIDPath, otherMethod: http.MethodGet},
			{name: "cancel by JSON body", path: ordersPath, otherMethod: http.MethodPost},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				assert.Equalf(t, before[tc.path][tc.otherMethod], after[tc.path][tc.otherMethod], "recording a cancel again should keep the %s entries as recorded", tc.otherMethod)
				cancels := after[tc.path][http.MethodDelete]
				require.Len(t, cancels, 1, "recording a cancel again must replace its entry")
				assert.JSONEq(t, `{"status":"cancelled","symbol":"BTC_USDT"}`, string(cancels[0].Data), "recording a cancel again should store its latest response")
			})
		}
	})

	// Cases share the recorded mock file and run in order
	t.Run("numbers beyond the float64 range", func(t *testing.T) {
		const objectPath, arrayPath = "/v1/order/beyond-range", "/v1/orders/beyond-range"
		jsonHeader := func() http.Header { return http.Header{contentType: {applicationJSON}} }
		geminiHeader := func(payload string) http.Header {
			return http.Header{contentType: {textPlain}, "X-Gemini-Payload": {base64.StdEncoding.EncodeToString([]byte(payload))}}
		}
		// A fixture can hold a payload that HTTPRecord refuses to record
		fixture, err := json.Marshal(&VCRMock{Routes: map[string]map[string][]HTTPResponse{arrayPath: {http.MethodPost: {{
			Data:       json.RawMessage(`{"id":1}`),
			BodyParams: `[1e400]`,
			Headers:    geminiHeader(`[1e400]`),
		}}}}})
		require.NoError(t, err, "Marshal must not error")
		require.NoError(t, os.WriteFile(filePath, fixture, 0o644), "WriteFile must not error")
		record := func(path string, header http.Header, body, response string) error {
			t.Helper()
			parsed, err := url.Parse("https://api.example.com" + path)
			require.NoError(t, err, "url.Parse must not error")
			req := &http.Request{Method: http.MethodPost, URL: parsed, Header: header}
			if body != "" {
				req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }
			}
			return HTTPRecord(&http.Response{Request: req}, service, []byte(response), 0)
		}

		err = record(objectPath, jsonHeader(), `{"id":1e400,"id":7}`, `{"id":7}`)
		require.ErrorIs(t, err, errInvalidJSONDocument, "HTTPRecord must refuse a body whose repeated member hides a number beyond the float64 range")
		require.NoError(t, record(objectPath, jsonHeader(), `{"id":9}`, `{"id":9}`), "HTTPRecord must record a later request on the same path")
		err = record(arrayPath, geminiHeader(`[1e400]`), "", `{"id":2}`)
		require.ErrorIs(t, err, errInvalidJSONDocument, "HTTPRecord must refuse a header payload holding a number beyond the float64 range")
		require.NoError(t, record(arrayPath, jsonHeader(), `[7]`, `{"id":7}`), "HTTPRecord must record an array beside a recorded array holding a number beyond the float64 range")

		server, err := NewVCRServer(filePath)
		require.NoError(t, err, "NewVCRServer must not error")
		t.Cleanup(server.Close)
		client, serverURL := server.Client(), server.URL
		for _, tc := range []struct {
			name   string
			path   string
			header http.Header
			body   string
			want   string
		}{
			{name: "object recorded after a refused one", path: objectPath, header: jsonHeader(), body: `{"id":9}`, want: `{"id":9}`},
			{name: "array recorded beside one holding a number beyond the float64 range", path: arrayPath, header: jsonHeader(), body: `[7]`, want: `{"id":7}`},
			{name: "header payload holding a number beyond the float64 range", path: arrayPath, header: geminiHeader(`[1e400]`), want: `{"id":1}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, serverURL+tc.path, strings.NewReader(tc.body))
				require.NoError(t, err, "NewRequestWithContext must not error")
				req.Header = tc.header
				resp, err := client.Do(req)
				require.NoError(t, err, "Do must not error")
				body, err := io.ReadAll(resp.Body)
				assert.NoError(t, resp.Body.Close(), "Close should not error")
				require.NoError(t, err, "ReadAll must not error")
				require.Equal(t, http.StatusOK, resp.StatusCode, "replay must find the recorded response")
				assert.Equal(t, tc.want, strings.TrimSpace(string(body)), "replay should return the response recorded for the request")
			})
		}
	})

	// Cases share the recorded mock file and run in order
	t.Run("integers that differ beyond float64 precision keep their own entries", func(t *testing.T) {
		const path = "/v1/private/cancel-adjacent"
		ids := []string{"9007199254740992", "9007199254740993"}
		for _, id := range ids {
			resp := makeResponse(t, http.MethodPost, "https://api.example.com"+path, []byte("["+id+`,{"apiKey":"recorded-key"}]`))
			err := HTTPRecord(resp, service, []byte(`{"orderId":`+id+`}`), 0)
			assert.NoError(t, resp.Body.Close(), "Close should not error")
			require.NoError(t, err, "HTTPRecord must not error")
		}

		recording, err := os.ReadFile(filePath)
		require.NoError(t, err, "ReadFile must not error")
		var vcr VCRMock
		require.NoError(t, json.Unmarshal(recording, &vcr), "Unmarshal must not error")
		require.Len(t, vcr.Routes[path][http.MethodPost], len(ids), "requests whose integers differ beyond float64 precision must keep their own entries")

		mux := http.NewServeMux()
		RegisterHandler(path, vcr.Routes[path], mux)
		for _, id := range ids {
			t.Run(id, func(t *testing.T) {
				t.Parallel()
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader("["+id+`,{"apiKey":"replayed-key"}]`))
				req.Header.Set(contentType, applicationJSON)
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				require.Equal(t, http.StatusOK, rec.Code, "replay must find the recorded response")
				assert.Equal(t, `{"orderId":`+id+`}`, strings.TrimSpace(rec.Body.String()), "replay should return the response recorded for the request")
			})
		}
	})
}

// barrier holds each caller of wait until n callers have arrived or done is closed, and notes whether the recording
// lock was held when the last arrived
type barrier struct {
	done     <-chan struct{}
	n        int32
	arrived  atomic.Int32
	timedOut atomic.Bool
	lockHeld atomic.Bool
	all      chan struct{}
}

func newBarrier(done <-chan struct{}, n int32) *barrier {
	return &barrier{done: done, n: n, all: make(chan struct{})}
}

func (b *barrier) wait() {
	if b.arrived.Add(1) == b.n {
		if httpRecordMu.TryLock() {
			httpRecordMu.Unlock()
		} else {
			b.lockHeld.Store(true)
		}
		close(b.all)
	}
	select {
	case <-b.all:
	case <-b.done:
		select {
		case <-b.all:
		default:
			b.timedOut.Store(true)
		}
	}
}

// heldReader runs atStart before its first Read and atEnd once size bytes have been read from it
type heldReader struct {
	io.ReadCloser
	size           int
	read           int
	started, ended sync.Once
	atStart, atEnd func()
}

func (r *heldReader) Read(p []byte) (int, error) {
	r.started.Do(r.atStart)
	n, err := r.ReadCloser.Read(p)
	if r.read += n; r.read >= r.size {
		r.ended.Do(r.atEnd)
	}
	return n, err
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
			assert.Equalf(t, tc.hasExcluded, isExcluded(tc.key, tc.excluded), "isExcluded should return %v for key %q", tc.hasExcluded, tc.key)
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

func TestExclusionRedactsField(t *testing.T) {
	t.Parallel()
	excluded := &Exclusion{Variables: []string{"Name"}, sessionSecrets: []string{"token", "data"}}
	for _, tc := range []struct {
		field string
		want  bool
	}{
		{field: "apiSecret", want: true},
		{field: "apiKey", want: true},
		{field: "apikey", want: true},
		{field: "key"},
		{field: "KEY"},
		{field: "token", want: true},
		{field: "TOKEN", want: true},
		{field: "data", want: true},
		{field: "continuationToken"},
		{field: "token_type"},
		{field: "name"},
		{field: "symbol"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, excluded.redactsField(tc.field), "redactsField should report whether the field's value is redacted")
		})
	}
}

func TestExclusionExcludesField(t *testing.T) {
	t.Parallel()
	excluded := &Exclusion{Variables: []string{"Name"}, sessionSecrets: []string{"token"}}
	for _, tc := range []struct {
		field string
		want  bool
	}{
		{field: "apiSecret", want: true},
		{field: "key"},
		{field: "token", want: true},
		{field: "name", want: true},
		{field: "NAME", want: true},
		{field: "symbol"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, excluded.excludesField(tc.field), "excludesField should report whether the field's value is redacted or blanked")
		})
	}
}

func TestExclusionCarriesCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		excluded *Exclusion
		value    any
		want     bool
	}{
		{name: "credential field", value: map[string]any{"apiKey": redactedValue}, want: true},
		{name: "credential field holding a number", value: map[string]any{"subscribeKey": jsonNumber("0")}, want: true},
		{name: "credential field in a nested object", value: map[string]any{"params": map[string]any{"sig": "placeholder-signature"}}, want: true},
		{name: "credential field in a list", value: []any{"BTC_USDT", map[string]any{"sign": "placeholder-sign"}}, want: true},
		{name: "JSON object in a string", value: map[string]any{"settings": `{"passphrase":"redacted"}`}, want: true},
		{name: "JSON array in a string held in a list", value: []any{`[{"sign":"redacted"}]`}, want: true},
		{name: "JSON array in a string with the credential in a later element", value: map[string]any{"orders": `[41,{"symbol":"BTC_USDT"},{"sign":"placeholder-sign"}]`}, want: true},
		{name: "JSON in a string with surrounding whitespace", value: " {\"sign\":\"redacted\"}\n", want: true},
		{name: "JSON in a string after a tab and line breaks", value: "\t\r\n{\"sign\":\"redacted\"}", want: true},
		{name: "JSON in a string after a line break and indentation", value: "\n  {\"sign\":\"redacted\"}", want: true},
		{name: "JSON array in a string after a line break and indentation", value: "\n  [{\"sign\":\"redacted\"}]", want: true},
		{name: "JSON in a string after a lone carriage return", value: "\r{\"sign\":\"redacted\"}", want: true},
		{name: "credential field holding null", value: map[string]any{"sign": nil}, want: true},
		{name: "credential field in an earlier list element", value: []any{map[string]any{"apiKey": redactedValue}, map[string]any{"symbol": "BTC_USDT"}}, want: true},
		{name: "name in the exclusion list", excluded: &Exclusion{Variables: []string{"user"}}, value: map[string]any{"user": ""}, want: true},
		{name: "session secret in JSON held in a string", excluded: &Exclusion{sessionSecrets: []string{"token"}}, value: map[string]any{"data": `{"token":"placeholder-token"}`}, want: true},
		{name: "JSON in a string repeating a member name", value: map[string]any{"payload": `{"side":"buy","side":"sell"}`}, want: true},
		{name: "JSON in a string repeating a member name in a nested object", value: []any{"BTC_USDT", `[{"params":{"side":"buy","side":"sell"}}]`}, want: true},
		{name: "JSON in a string held in JSON in a string repeating a member name", value: map[string]any{"payload": `{"inner":"{\"side\":\"buy\",\"side\":\"sell\"}"}`}, want: true},
		{name: "JSON in a string whose member names differ in case", value: map[string]any{"payload": `{"Side":"buy","side":"sell"}`}},
		{name: "key alone", value: map[string]any{"key": "BTC"}},
		{name: "JSON in a string without credentials", value: map[string]any{"payload": `{"b":1,"a":2}`, "symbol": "BTC_USDT"}},
		{name: "string that only starts like JSON", value: map[string]any{"memo": `{"sign":`}},
		{name: "JSON in a string with a repeated member hiding a number beyond the float64 range", value: map[string]any{"payload": `{"id":1e400,"id":7,"sign":"placeholder-sign"}`}},
		{name: "string that is not JSON", value: "sign"},
		{name: "number", value: jsonNumber("9007199254740993")},
		{name: "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			excluded := tc.excluded
			if excluded == nil {
				excluded = new(Exclusion)
			}
			assert.Equal(t, tc.want, excluded.carriesCredential(tc.value), "carriesCredential should report whether the value holds a credential")
		})
	}
}

func TestFilterJSONDocument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		document string
		excluded *Exclusion
		matching bool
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
			name:     "JSON array in a string field with the credential in a later element",
			document: `{"orders":"[41,{\"symbol\":\"BTC_USDT\"},{\"sign\":\"placeholder-sign\",\"symbol\":\"ETH_USDT\"}]"}`,
			want:     `{"orders":"[41,{\"symbol\":\"BTC_USDT\"},{\"sign\":\"redacted\",\"symbol\":\"ETH_USDT\"}]"}`,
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
			name:     "session secrets of the exclusion",
			document: `{"expires":900,"token":"placeholder-token"}`,
			excluded: &Exclusion{sessionSecrets: []string{"token"}},
			want:     `{"expires":900,"token":"redacted"}`,
		},
		{
			name:     "list under a name in the exclusion list reads null",
			document: `{"currency":"btc","user":["placeholder-user"]}`,
			excluded: &Exclusion{Variables: []string{"user"}},
			want:     `{"currency":"btc","user":null}`,
		},
		{
			name:     "names in the exclusion list in another case",
			document: `{"USER":1234,"User":["placeholder-user"],"uSer":"placeholder-user"}`,
			excluded: &Exclusion{Variables: []string{"user"}},
			want:     `{"USER":0,"User":null,"uSer":""}`,
		},
		{
			name:     "names in the exclusion list match only whole names",
			document: `{"end_user":"desk","user":"placeholder-user","user_id":"123456789","user_ids":[123456789],"user_level":2}`,
			excluded: &Exclusion{Variables: []string{"user"}},
			want:     `{"end_user":"desk","user":"","user_id":"123456789","user_ids":[123456789],"user_level":2}`,
		},
		{
			name:     "list under a session secret reads null",
			document: `{"expires":900,"token":["placeholder-token"]}`,
			excluded: &Exclusion{sessionSecrets: []string{"token"}},
			want:     `{"expires":900,"token":null}`,
		},
		{
			name:     "number under a session secret reads 0",
			document: `{"expires":900,"token":12345}`,
			excluded: &Exclusion{sessionSecrets: []string{"token"}},
			want:     `{"expires":900,"token":0}`,
		},
		{
			name:     "number under key alone is kept as sent",
			document: `{"apiKey":"placeholder-api-key","key":7}`,
			want:     `{"apiKey":"redacted","key":7}`,
		},
		{
			name:     "list under key alone is filtered like any other list",
			document: `{"key":[{"secret":"placeholder-secret"}]}`,
			want:     `{"key":[{"secret":"redacted"}]}`,
		},
		{
			name:     "key alone in another case is treated as key",
			document: `[{"KEY":[{"secret":"placeholder-secret"}],"Key":7},{"KEY":7,"Key":[{"secret":"placeholder-secret"}]}]`,
			want:     `[{"KEY":[{"secret":"redacted"}],"Key":7},{"KEY":7,"Key":[{"secret":"redacted"}]}]`,
		},
		{
			name:     "key alone in the exclusion list is excluded",
			document: `[{"key":"otc_temp/certificate.pdf"},{"key":7},{"key":[7]}]`,
			excluded: &Exclusion{Variables: []string{"Key"}},
			want:     `[{"key":""},{"key":0},{"key":null}]`,
		},
		{
			name:     "header names in the exclusion are not applied to JSON fields",
			document: `[{"Key":[17,29],"apiKey":"placeholder-api-key","key":[17,29]},{"Key":7,"key":7},{"Key":"otc_temp/certificate.pdf","key":"otc_temp/certificate.pdf"}]`,
			excluded: &Exclusion{Headers: []string{"Key"}},
			want:     `[{"Key":[17,29],"apiKey":"redacted","key":[17,29]},{"Key":7,"key":7},{"Key":"otc_temp/certificate.pdf","key":"otc_temp/certificate.pdf"}]`,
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
		{
			name:     "document without credentials keeps its surrounding whitespace",
			document: "\n {\"symbol\":\"BTC_USDT\"} \n",
			want:     "\n {\"symbol\":\"BTC_USDT\"} \n",
		},
		{
			name:     "document with credentials already redacted keeps its surrounding whitespace",
			document: "\n {\"sign\":\"redacted\"} \n",
			want:     "\n {\"sign\":\"redacted\"} \n",
		},
		{
			name:     "array with credentials already redacted is kept as sent",
			document: `[ {"apiKey": "redacted", "symbol": "BTC_USDT"} ]`,
			want:     `[ {"apiKey": "redacted", "symbol": "BTC_USDT"} ]`,
		},
		{
			name:     "JSON object in a string held in a list",
			document: `{"echo":["{\"api_key\":\"placeholder-api-key\"}","plain"]}`,
			want:     `{"echo":["{\"api_key\":\"redacted\"}","plain"]}`,
		},
		{
			name:     "JSON object in a string element of an array",
			document: `["{\"api_key\":\"placeholder-api-key\",\"symbol\":\"BTC_USDT\"}","ETH_USDT"]`,
			want:     `["{\"api_key\":\"redacted\",\"symbol\":\"BTC_USDT\"}","ETH_USDT"]`,
		},
		{
			name:     "numbers keep their digits",
			document: `[9007199254740993,{"apiKey":"placeholder-api-key","price":1.50,"rate":1E+5,"size":-0,"step":1e-7}]`,
			want:     `[9007199254740993,{"apiKey":"redacted","price":1.50,"rate":1E+5,"size":-0,"step":1e-7}]`,
		},
		{
			name:     "numbers in a JSON string keep their digits",
			document: `{"order":"{\"id\":9007199254740993,\"price\":1.50,\"sign\":\"placeholder-sign\"}"}`,
			want:     `{"order":"{\"id\":9007199254740993,\"price\":1.50,\"sign\":\"redacted\"}"}`,
		},
		{
			name:     "credentials already redacted are kept as sent",
			document: `{"settings":"{\"perm\":\"read_only\",\"passphrase\":\"redacted\"}"}`,
			want:     `{"settings":"{\"perm\":\"read_only\",\"passphrase\":\"redacted\"}"}`,
		},
		{
			name:     "JSON object with leading spaces in a string held in a list",
			document: `{"echo":["  {\"api_key\":\"placeholder-api-key\"}","plain"]}`,
			want:     `{"echo":["{\"api_key\":\"redacted\"}","plain"]}`,
		},
		{
			name:     "list held in a list",
			document: `[[{"sig":"placeholder-signature","symbol":"BTC_USDT"}]]`,
			want:     `[[{"sig":"redacted","symbol":"BTC_USDT"}]]`,
		},
		{
			name:     "empty list under a credential name is kept as sent",
			document: `{"sig":[],"symbol":"BTC_USDT"}`,
			want:     `{"sig":[],"symbol":"BTC_USDT"}`,
		},
		{
			name:     "list of one under a credential name reads null",
			document: `{"sig":["placeholder-signature"],"symbol":"BTC_USDT"}`,
			want:     `{"sig":null,"symbol":"BTC_USDT"}`,
		},
		{
			name:     "list holding an object under a credential name reads null",
			document: `{"sig":[{"value":"placeholder-signature"}],"symbol":"BTC_USDT"}`,
			want:     `{"sig":null,"symbol":"BTC_USDT"}`,
		},
		{
			name:     "list of nulls under a credential name reads null",
			document: `{"sig":[null,null],"symbol":"BTC_USDT"}`,
			want:     `{"sig":null,"symbol":"BTC_USDT"}`,
		},
		{
			name:     "list of numbers under a credential name reads null",
			document: `{"sig":[17,29],"symbol":"BTC_USDT"}`,
			want:     `{"sig":null,"symbol":"BTC_USDT"}`,
		},
		{
			name:     "list of lists under a credential name reads null",
			document: `{"sig":[["placeholder-signature"]],"symbol":"BTC_USDT"}`,
			want:     `{"sig":null,"symbol":"BTC_USDT"}`,
		},
		{
			name:     "empty object under a credential name is kept as sent",
			document: `{"sig":{},"symbol":"BTC_USDT"}`,
			want:     `{"sig":{},"symbol":"BTC_USDT"}`,
		},
		{
			name:     "object under a credential name reads null",
			document: `{"sig":{"algorithm":"HmacSHA256","value":"placeholder-signature"},"symbol":"BTC_USDT"}`,
			want:     `{"sig":null,"symbol":"BTC_USDT"}`,
		},
		{
			name:     "object of nulls under a credential name reads null",
			document: `{"sig":{"value":null},"symbol":"BTC_USDT"}`,
			want:     `{"sig":null,"symbol":"BTC_USDT"}`,
		},
		{
			name:     "object under a credential name in a nested object reads null",
			document: `{"params":{"order_id":"1234","secretKey":{"value":"placeholder-secret"}}}`,
			want:     `{"params":{"order_id":"1234","secretKey":null}}`,
		},
		{
			name:     "object under a credential name in a list reads null",
			document: `[{"symbol":"BTC_USDT"},{"signature":{"value":"placeholder-signature"},"symbol":"ETH_USDT"}]`,
			want:     `[{"symbol":"BTC_USDT"},{"signature":null,"symbol":"ETH_USDT"}]`,
		},
		{
			name:     "object under a credential name in a JSON string reads null",
			document: `{"settings":"{\"passphrase\":{\"value\":\"placeholder-passphrase\"},\"perm\":\"read_only\"}"}`,
			want:     `{"settings":"{\"passphrase\":null,\"perm\":\"read_only\"}"}`,
		},
		{
			name:     "objects under credential names in another case read null",
			document: `{"Api_Secret":{"value":"placeholder-secret"},"SIGNATURE":{"value":"placeholder-signature"}}`,
			want:     `{"Api_Secret":null,"SIGNATURE":null}`,
		},
		{
			name:     "object under a name in the exclusion list reads null",
			document: `{"currency":"btc","user":{"id":"placeholder-user"}}`,
			excluded: &Exclusion{Variables: []string{"user"}},
			want:     `{"currency":"btc","user":null}`,
		},
		{
			name:     "object under a session secret reads null",
			document: `{"expires":900,"token":{"value":"placeholder-token"}}`,
			excluded: &Exclusion{sessionSecrets: []string{"token"}},
			want:     `{"expires":900,"token":null}`,
		},
		{
			name:     "object under key alone is filtered like any other object",
			document: `{"key":{"file":"otc_temp/certificate.pdf","secret":"placeholder-secret"}}`,
			want:     `{"key":{"file":"otc_temp/certificate.pdf","secret":"redacted"}}`,
		},
		{
			name:     "object under key alone in the exclusion list reads null",
			document: `{"key":{"file":"otc_temp/certificate.pdf"}}`,
			excluded: &Exclusion{Variables: []string{"Key"}},
			want:     `{"key":null}`,
		},
		{
			name:     "object under a header name in the exclusion is filtered like any other object",
			document: `{"Key":{"file":"otc_temp/certificate.pdf","sign":"placeholder-sign"}}`,
			excluded: &Exclusion{Headers: []string{"Key"}},
			want:     `{"Key":{"file":"otc_temp/certificate.pdf","sign":"redacted"}}`,
		},
		{
			name:     "for matching, an object under a credential name reads null",
			document: `{"signature":{"value":"placeholder-signature"},"symbol":"BTC_USDT"}`,
			matching: true,
			want:     `{"signature":null,"symbol":"BTC_USDT"}`,
		},
		{
			name:     "for matching, a JSON array in a string with credentials already redacted is put in one form",
			document: `{"orders":"[{\"symbol\":\"BTC_USDT\",\"sign\":\"redacted\"}]"}`,
			matching: true,
			want:     `{"orders":"[{\"sign\":\"redacted\",\"symbol\":\"BTC_USDT\"}]"}`,
		},
		{
			name:     "for matching, a spaced JSON array in a string with credentials already redacted is put in one form",
			document: `{"orders":"[ {\"symbol\":\"BTC_USDT\",\"sign\":\"redacted\"} ]"}`,
			matching: true,
			want:     `{"orders":"[{\"sign\":\"redacted\",\"symbol\":\"BTC_USDT\"}]"}`,
		},
		{
			name:     "for matching, JSON in a string with credentials already redacted is put in one form",
			document: `{"settings":"{\"perm\":\"read_only\",\"passphrase\":\"redacted\"}"}`,
			matching: true,
			want:     `{"settings":"{\"passphrase\":\"redacted\",\"perm\":\"read_only\"}"}`,
		},
		{
			name:     "for matching, a document with credentials already redacted keeps its numbers",
			document: `[9007199254740993, {"apiKey":"redacted","price":1.50}]`,
			matching: true,
			want:     `[9007199254740993,{"apiKey":"redacted","price":1.50}]`,
		},
		{
			name:     "for matching, a document without credentials is kept as sent",
			document: `{ "symbol": "BTC_USDT", "payload": "{\"b\":1, \"a\":2}" }`,
			matching: true,
			want:     `{ "symbol": "BTC_USDT", "payload": "{\"b\":1, \"a\":2}" }`,
		},
		{
			name:     "for matching, a JSON array in a string without credentials is kept as sent",
			document: `{"orders":"[ {\"symbol\": \"BTC_USDT\"} ]"}`,
			matching: true,
			want:     `{"orders":"[ {\"symbol\": \"BTC_USDT\"} ]"}`,
		},
		{
			name:     "repeated credential member whose last occurrence reads redacted is re-encoded",
			document: `{"sign":"placeholder-sign","sign":"redacted","symbol":"BTC_USDT"}`,
			want:     `{"sign":"redacted","symbol":"BTC_USDT"}`,
		},
		{
			name:     "repeated credential member whose last occurrence is null is re-encoded",
			document: `{"sign":"placeholder-sign","symbol":"BTC_USDT","sign":null}`,
			want:     `{"sign":null,"symbol":"BTC_USDT"}`,
		},
		{
			name:     "repeated credential member whose last occurrence holds a credential",
			document: `{"sign":"redacted","sign":"placeholder-sign"}`,
			want:     `{"sign":"redacted"}`,
		},
		{
			name:     "repeated member name spelt with an escape is re-encoded",
			document: "{\"sign\":\"placeholder-sign\",\"\x5cu0073ign\":\"redacted\"}",
			want:     `{"sign":"redacted"}`,
		},
		{
			name:     "repeated member without credentials is re-encoded",
			document: `{ "symbol": "BTC_USDT", "symbol": "ETH_USDT" }`,
			want:     `{"symbol":"ETH_USDT"}`,
		},
		{
			name:     "member repeated three times is re-encoded",
			document: `{"symbol":"BTC_USDT","symbol":"ETH_USDT","symbol":"SOL_USDT"}`,
			want:     `{"symbol":"SOL_USDT"}`,
		},
		{
			name:     "repeated member hiding an object with a credential is re-encoded",
			document: `{"params":{"sign":"placeholder-sign"},"params":{"symbol":"BTC_USDT"}}`,
			want:     `{"params":{"symbol":"BTC_USDT"}}`,
		},
		{
			name:     "repeated member hiding a list with a credential is re-encoded",
			document: `{"orders":[{"sign":"placeholder-sign"}],"orders":[]}`,
			want:     `{"orders":[]}`,
		},
		{
			name:     "repeated member hiding JSON with a credential in a string is re-encoded",
			document: `{"note":"{\"sign\":\"placeholder-sign\"}","note":"plain"}`,
			want:     `{"note":"plain"}`,
		},
		{
			name:     "repeated member in a nested object is re-encoded",
			document: `{"params":{"sig":"placeholder-signature","sig":"redacted"},"symbol":"BTC_USDT"}`,
			want:     `{"params":{"sig":"redacted"},"symbol":"BTC_USDT"}`,
		},
		{
			name:     "repeated member in an object in an array is re-encoded",
			document: `[{"symbol":"BTC_USDT"},{"apiKey":"placeholder-api-key","apiKey":null}]`,
			want:     `[{"symbol":"BTC_USDT"},{"apiKey":null}]`,
		},
		{
			name:     "repeated member hiding an object with a credential in an array is re-encoded",
			document: `[{"params":{"sign":"placeholder-sign"},"params":{"symbol":"BTC_USDT"}}]`,
			want:     `[{"params":{"symbol":"BTC_USDT"}}]`,
		},
		{
			name:     "repeated members in two elements of an array are re-encoded",
			document: `[{"sign":"placeholder-sign","sign":null},{"side":"buy","side":"sell"}]`,
			want:     `[{"sign":null},{"side":"sell"}]`,
		},
		{
			name:     "repeated member after an opening brace in a string is re-encoded",
			document: `{"memo":"left {","sign":"placeholder-sign","sign":null}`,
			want:     `{"memo":"left {","sign":null}`,
		},
		{
			name:     "repeated member after an opening brace in a nested string is re-encoded",
			document: `{"params":{"memo":"left {"},"side":"buy","side":"sell"}`,
			want:     `{"params":{"memo":"left {"},"side":"sell"}`,
		},
		{
			name:     "repeated member after an escaped backslash and an escaped quote in a string is re-encoded",
			document: `{"memo":"end\\\"quoted","side":"buy","side":"sell"}`,
			want:     `{"memo":"end\\\"quoted","side":"sell"}`,
		},
		{
			name:     "repeated member in an array field followed by a null element is re-encoded",
			document: `{"events":[{"id":1,"id":2},null]}`,
			want:     `{"events":[{"id":2},null]}`,
		},
		{
			name:     "repeated member beside JSON in a string that needs no change keeps that JSON as sent",
			document: `{"seq":1,"seq":2,"note":"{\"z\":\"\\u0041\",\"sign\":null}"}`,
			want:     `{"note":"{\"z\":\"\\u0041\",\"sign\":null}","seq":2}`,
		},
		{
			name:     "repeated member spaced around its colons is re-encoded",
			document: `{"sign" : "placeholder-sign", "sign" : null}`,
			want:     `{"sign":null}`,
		},
		{
			name:     "repeated member in a list held in a list is re-encoded",
			document: `[[{"sig":"placeholder-signature","sig":"redacted"}]]`,
			want:     `[[{"sig":"redacted"}]]`,
		},
		{
			name:     "repeated credential member in JSON held in a string is re-encoded",
			document: `{"settings":"{\"passphrase\":\"placeholder-passphrase\",\"passphrase\":\"redacted\"}"}`,
			want:     `{"settings":"{\"passphrase\":\"redacted\"}"}`,
		},
		{
			name:     "repeated member hiding a credential in JSON held in a string is re-encoded",
			document: `{"settings":"{\"params\":{\"secret\":\"placeholder-secret\"},\"params\":{}}"}`,
			want:     `{"settings":"{\"params\":{}}"}`,
		},
		{
			name:     "repeated member in JSON held in a string held in JSON in a string is re-encoded",
			document: `{"settings":"{\"note\":\"{\\\"sign\\\":\\\"placeholder-sign\\\",\\\"sign\\\":\\\"redacted\\\"}\"}"}`,
			want:     `{"settings":"{\"note\":\"{\\\"sign\\\":\\\"redacted\\\"}\"}"}`,
		},
		{
			name:     "repeated member hiding JSON with a credential in a string held in JSON in a string is re-encoded",
			document: `{"settings":"{\"note\":\"{\\\"sign\\\":\\\"placeholder-sign\\\"}\",\"note\":\"plain\"}"}`,
			want:     `{"settings":"{\"note\":\"plain\"}"}`,
		},
		{
			name:     "repeated member in JSON held in a string held in a list is re-encoded",
			document: `{"echo":["{\"api_key\":\"placeholder-api-key\",\"api_key\":\"redacted\"}","plain"]}`,
			want:     `{"echo":["{\"api_key\":\"redacted\"}","plain"]}`,
		},
		{
			name:     "repeated member in JSON held in a string element of an array is re-encoded",
			document: `["{\"sign\":\"placeholder-sign\",\"sign\":null}","ETH_USDT"]`,
			want:     `["{\"sign\":null}","ETH_USDT"]`,
		},
		{
			name:     "repeated member without credentials in JSON held in a string is re-encoded",
			document: `{"payload":"{\"b\":1, \"b\":2}","symbol":"BTC_USDT"}`,
			want:     `{"payload":"{\"b\":2}","symbol":"BTC_USDT"}`,
		},
		{
			name:     "repeated member in a document keeps its numbers",
			document: `{"id":9007199254740993,"price":1.50,"price":1E+5}`,
			want:     `{"id":9007199254740993,"price":1E+5}`,
		},
		{
			name:     "member names that differ in case are kept as sent",
			document: `{"Sign":"redacted", "sign":"redacted"}`,
			want:     `{"Sign":"redacted", "sign":"redacted"}`,
		},
		{
			name:     "colons and braces in strings are kept as sent",
			document: `{"memo":"a:{\"b\":1}, c:[d]", "sign":"redacted"}`,
			want:     `{"memo":"a:{\"b\":1}, c:[d]", "sign":"redacted"}`,
		},
		{
			name:     "member after a nested object's own nested object is kept as sent",
			document: `{ "params": {"filter": {}, "symbol": "BTC_USDT"}, "side": "buy" }`,
			want:     `{ "params": {"filter": {}, "symbol": "BTC_USDT"}, "side": "buy" }`,
		},
		{
			name:     "colon in a string of an object without nesting is kept as sent",
			document: `{ "time": "10:30", "side": "buy" }`,
			want:     `{ "time": "10:30", "side": "buy" }`,
		},
		{
			name:     "for matching, a repeated member without credentials is re-encoded",
			document: `{ "symbol": "BTC_USDT", "symbol": "ETH_USDT" }`,
			matching: true,
			want:     `{"symbol":"ETH_USDT"}`,
		},
		{
			name:     "for matching, a repeated member without credentials in JSON held in a string is re-encoded",
			document: `{"payload":"{\"b\":1, \"b\":2}"}`,
			matching: true,
			want:     `{"payload":"{\"b\":2}"}`,
		},
		{
			name:     "for matching, a repeated member beside JSON with a credential in a string re-encodes that JSON",
			document: `{"side":"buy","side":"sell","params":"{\"symbol\":\"BTC_USDT\",\"sign\":\"redacted\"}"}`,
			matching: true,
			want:     `{"params":"{\"sign\":\"redacted\",\"symbol\":\"BTC_USDT\"}","side":"sell"}`,
		},
		{name: "text that is not JSON", document: "currency=btc&amount=1", want: "currency=btc&amount=1"},
		{name: "empty document"},
		{name: "truncated object", document: `{"api_key":"placeholder-api-key"`, wantErr: errInvalidJSONDocument},
		{name: "truncated array", document: `[{"sign":`, wantErr: errInvalidJSONDocument},
		{name: "trailing content", document: `{"sign":"placeholder-sign"}{"sign":"placeholder-sign"}`, wantErr: errInvalidJSONDocument},
		{name: "number beyond the float64 range", document: `{"amount":1e400,"sign":"placeholder-sign"}`, wantErr: errInvalidJSONDocument},
		{name: "repeated member hiding a number beyond the float64 range", document: `{"id":1e400,"id":7,"sign":"placeholder-sign"}`, wantErr: errInvalidJSONDocument},
		{name: "repeated member hiding a malformed escape", document: `{"id":"\uQQQQ","id":7,"sign":"redacted"}`, wantErr: errInvalidJSONDocument},
		{name: "document padded with a non-breaking space", document: "\u00a0{\"sign\":\"placeholder-sign\"}", wantErr: errInvalidJSONDocument},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			excluded := tc.excluded
			if excluded == nil {
				excluded = new(Exclusion)
			}
			got, err := filterJSONDocument(tc.document, excluded, tc.matching)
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

func TestFilterJSONText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		excluded *Exclusion
		matching bool
		text     string
		want     string
	}{
		{name: "JSON object with credentials", text: `{"symbol":"BTC_USDT","sign":"placeholder-sign"}`, want: `{"sign":"redacted","symbol":"BTC_USDT"}`},
		{name: "JSON array with credentials", text: `[{"apiKey":"placeholder-api-key"}]`, want: `[{"apiKey":"redacted"}]`},
		{name: "names in the exclusion list", excluded: &Exclusion{Variables: []string{"user"}}, text: `{"currency":"btc","user":"placeholder-user"}`, want: `{"currency":"btc","user":""}`},
		{name: "credentials already redacted", text: `{"symbol":"BTC_USDT","sign":"redacted"}`, want: `{"symbol":"BTC_USDT","sign":"redacted"}`},
		{name: "for matching, credentials already redacted", matching: true, text: `{"symbol":"BTC_USDT","sign":"redacted"}`, want: `{"sign":"redacted","symbol":"BTC_USDT"}`},
		{name: "for matching, JSON without credentials", matching: true, text: `{"symbol":"BTC_USDT", "side":"buy"}`, want: `{"symbol":"BTC_USDT", "side":"buy"}`},
		{name: "repeated credential member whose last occurrence reads redacted", text: `{"symbol":"BTC_USDT","sign":"placeholder-sign","sign":"redacted"}`, want: `{"sign":"redacted","symbol":"BTC_USDT"}`},
		{name: "repeated member without credentials", text: `{"side":"buy", "side":"sell"}`, want: `{"side":"sell"}`},
		{name: "for matching, repeated member without credentials", matching: true, text: `{"side":"buy", "side":"sell"}`, want: `{"side":"sell"}`},
		{name: "text that only starts like JSON", text: `{"sign":"placeholder-sign"`, want: `{"sign":"placeholder-sign"`},
		{name: "number beyond the float64 range", text: `{"amount":1e400,"sign":"placeholder-sign"}`, want: `{"amount":1e400,"sign":"placeholder-sign"}`},
		{name: "repeated member hiding a number beyond the float64 range", text: `{"id":1e400,"id":7,"sign":"placeholder-sign"}`, want: `{"id":1e400,"id":7,"sign":"placeholder-sign"}`},
		{name: "text that is not JSON", text: "sign", want: "sign"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			excluded := tc.excluded
			if excluded == nil {
				excluded = new(Exclusion)
			}
			assert.Equal(t, tc.want, filterJSONText(tc.text, excluded, tc.matching), "filterJSONText should return the expected text")
		})
	}
}

func TestJSONNumberMarshalJSON(t *testing.T) {
	t.Parallel()
	for _, number := range []string{"9007199254740993", "1.50", "1E+5", "-0", "1e-7"} {
		t.Run(number, func(t *testing.T) {
			t.Parallel()
			got, err := jsonNumber(number).MarshalJSON()
			require.NoError(t, err, "MarshalJSON must not error")
			assert.Equal(t, number, string(got), "MarshalJSON should return the number as it was sent")
			encoded, err := json.Marshal(map[string]any{"number": jsonNumber(number)})
			require.NoError(t, err, "Marshal must not error")
			assert.Equal(t, `{"number":`+number+`}`, string(encoded), "Marshal should write the number as it was sent")
		})
	}
}

func TestDecodeJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		data         string
		want         any
		wantRepeated bool
		wantErr      bool
	}{
		{
			name: "object",
			data: `{"id":9007199254740993,"list":[1.50,"BTC_USDT",true,null],"params":{"size":-0}}`,
			want: map[string]any{
				"id":     jsonNumber("9007199254740993"),
				"list":   []any{jsonNumber("1.50"), "BTC_USDT", true, nil},
				"params": map[string]any{"size": jsonNumber("-0")},
			},
		},
		{name: "array with surrounding whitespace", data: " [1E+5, \"ETH_USDT\", {}, []]\n", want: []any{jsonNumber("1E+5"), "ETH_USDT", map[string]any{}, []any{}}},
		{name: "object padded with JSON whitespace", data: "\r\n\t {\"id\":9007199254740993} \t\r\n", want: map[string]any{"id": jsonNumber("9007199254740993")}},
		{name: "number", data: "1e-7", want: jsonNumber("1e-7")},
		{name: "string", data: `"9007199254740993"`, want: "9007199254740993"},
		{name: "bool", data: "false", want: false},
		{name: "null", data: "null"},
		{name: "repeated member keeps the last", data: `{"sign":"placeholder-sign","sign":"redacted"}`, want: map[string]any{"sign": "redacted"}, wantRepeated: true},
		{name: "repeated member in a nested object", data: `{"params":{"id":1,"id":2},"symbol":"BTC_USDT"}`, want: map[string]any{"params": map[string]any{"id": jsonNumber("2")}, "symbol": "BTC_USDT"}, wantRepeated: true},
		{name: "repeated member in an object in an array", data: `[{"id":1},{"id":2,"id":3}]`, want: []any{map[string]any{"id": jsonNumber("1")}, map[string]any{"id": jsonNumber("3")}}, wantRepeated: true},
		{name: "repeated member name spelt with an escape", data: "{\"sign\":\"placeholder-sign\",\"\x5cu0073ign\":null}", want: map[string]any{"sign": nil}, wantRepeated: true},
		{name: "member names that differ in case", data: `{"Sign":"placeholder-sign","sign":"redacted"}`, want: map[string]any{"Sign": "placeholder-sign", "sign": "redacted"}},
		{name: "repeated member in JSON held in a string is left in the string", data: `{"settings":"{\"perm\":1,\"perm\":2}"}`, want: map[string]any{"settings": `{"perm":1,"perm":2}`}},
		{name: "number beyond the float64 range in an array", data: "[1e400]", wantErr: true},
		{name: "number beyond the float64 range in an object", data: `{"amount":1e400}`, wantErr: true},
		{name: "repeated member hiding a number beyond the float64 range", data: `{"id":1e400,"id":7}`, wantErr: true},
		{name: "repeated member hiding a number beyond the float64 range in an array", data: `[{"id":1e400,"id":7}]`, wantErr: true},
		{name: "repeated member hiding a malformed escape", data: `{"id":"\uQQQQ","id":7,"sign":"redacted"}`, wantErr: true},
		{name: "truncated object", data: `{"sign":`, wantErr: true},
		{name: "truncated array", data: "[1,", wantErr: true},
		{name: "text that is not JSON", data: "sign", wantErr: true},
		{name: "value padded with a non-breaking space", data: "\u00a0{\"id\":1}", wantErr: true},
		{name: "empty", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, repeated, err := decodeJSON([]byte(tc.data))
			if tc.wantErr {
				require.Error(t, err, "decodeJSON must error")
				assert.Nil(t, got, "decodeJSON should return no value with an error")
				assert.False(t, repeated, "decodeJSON should report no repeated member with an error")
				return
			}
			require.NoError(t, err, "decodeJSON must not error")
			assert.Equal(t, tc.want, got, "decodeJSON should return the expected value")
			assert.Equal(t, tc.wantRepeated, repeated, "decodeJSON should report whether an object repeats a member name")
		})
	}
}

func TestDecodeJSONValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		data         string
		want         any
		wantRepeated bool
		wantErr      bool
	}{
		{name: "object padded with JSON whitespace", data: "\r\n\t {\"id\":9007199254740993} \t\r\n", want: map[string]any{"id": jsonNumber("9007199254740993")}},
		{name: "array padded with JSON whitespace", data: "\r\n[9007199254740993]\t", want: []any{jsonNumber("9007199254740993")}},
		{name: "member that a later one of the same name replaces is left unchecked", data: `{"id":1e400,"id":7}`, want: map[string]any{"id": jsonNumber("7")}, wantRepeated: true},
		{name: "repeated member in a later element of an array", data: `[{"id":1},[{"id":2,"id":3}]]`, want: []any{map[string]any{"id": jsonNumber("1")}, []any{map[string]any{"id": jsonNumber("3")}}}, wantRepeated: true},
		{name: "repeated member in an earlier element of an array", data: `[{"id":2,"id":3},{"id":1}]`, want: []any{map[string]any{"id": jsonNumber("3")}, map[string]any{"id": jsonNumber("1")}}, wantRepeated: true},
		{name: "repeated members in two elements of an array", data: `[{"id":1,"id":2},{"id":3,"id":4}]`, want: []any{map[string]any{"id": jsonNumber("2")}, map[string]any{"id": jsonNumber("4")}}, wantRepeated: true},
		{name: "number beyond the float64 range in an array", data: "[1e400]", wantErr: true},
		{name: "repeated member before a number beyond the float64 range in an array", data: `[{"id":1,"id":2},1e400]`, wantErr: true},
		{name: "truncated array", data: "[1,", wantErr: true},
		{name: "value padded with a non-breaking space", data: "\u00a0{\"id\":1}", wantErr: true},
		{name: "value padded with a vertical tab", data: "\v{\"id\":1}", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, repeated, err := decodeJSONValue([]byte(tc.data))
			if tc.wantErr {
				require.Error(t, err, "decodeJSONValue must error")
				assert.Nil(t, got, "decodeJSONValue should return no value with an error")
				assert.False(t, repeated, "decodeJSONValue should report no repeated member with an error")
				return
			}
			require.NoError(t, err, "decodeJSONValue must not error")
			assert.Equal(t, tc.want, got, "decodeJSONValue should return the expected value")
			assert.Equal(t, tc.wantRepeated, repeated, "decodeJSONValue should report whether an object repeats a member name")
		})
	}
}

func TestDecodeJSONObject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		data         string
		want         map[string]any
		wantRepeated bool
		wantErr      bool
	}{
		{name: "object", data: `{"apiKey":"placeholder-api-key","id":9007199254740993}`, want: map[string]any{"apiKey": "placeholder-api-key", "id": jsonNumber("9007199254740993")}},
		{name: "null", data: "null", want: map[string]any{}},
		{name: "repeated member", data: `{"apiKey":"placeholder-api-key","apiKey":null}`, want: map[string]any{"apiKey": nil}, wantRepeated: true},
		{name: "repeated member in a nested object", data: `{"params":{"secret":"placeholder-secret","secret":"redacted"}}`, want: map[string]any{"params": map[string]any{"secret": "redacted"}}, wantRepeated: true},
		{name: "repeated member in a list", data: `{"orders":[{"sign":"placeholder-sign","sign":"redacted"}]}`, want: map[string]any{"orders": []any{map[string]any{"sign": "redacted"}}}, wantRepeated: true},
		{name: "member repeated three times", data: `{"side":"buy","side":"sell","side":"buy"}`, want: map[string]any{"side": "buy"}, wantRepeated: true},
		{name: "array", data: `[{"id":1}]`, wantErr: true},
		{name: "number beyond the float64 range", data: `{"amount":1e400}`, wantErr: true},
		{name: "repeated member beside a number beyond the float64 range", data: `{"amount":1e400,"sign":"placeholder-sign","sign":"redacted"}`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, repeated, err := decodeJSONObject([]byte(tc.data))
			if tc.wantErr {
				require.Error(t, err, "decodeJSONObject must error")
				assert.Nil(t, got, "decodeJSONObject should return no value with an error")
				assert.False(t, repeated, "decodeJSONObject should report no repeated member with an error")
				return
			}
			require.NoError(t, err, "decodeJSONObject must not error")
			assert.Equal(t, tc.want, got, "decodeJSONObject should return the expected object")
			assert.Equal(t, tc.wantRepeated, repeated, "decodeJSONObject should report whether the object repeats a member name")
		})
	}
}

func TestCountMembers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		object string
		want   int
	}{
		{name: "empty object", object: `{}`},
		{name: "null", object: "null"},
		{name: "one member", object: `{"sign":"placeholder-sign"}`, want: 1},
		{name: "members of a repeated name", object: `{"sign":"placeholder-sign","sign":"redacted","sign":null}`, want: 3},
		{name: "members spaced over lines", object: "{\n \"id\" : 1 ,\n \"sign\" : \"redacted\"\n}", want: 2},
		{name: "members of nested objects and arrays are not counted", object: `{"params":{"id":1,"sign":"redacted"},"orders":[{"id":2},[{"id":3}]],"symbol":"BTC_USDT"}`, want: 3},
		{name: "colons and brackets in strings are not counted", object: `{"memo":"a:{b}[c]:d","note":":"}`, want: 2},
		{name: "escaped quotes in strings are not counted", object: `{"memo":"say \"id\":1","note":"\":"}`, want: 2},
		{name: "escaped backslash ending a string", object: `{"path":"C:\\","sign":"redacted"}`, want: 2},
		{name: "member names holding colons", object: `{"a:b":1,"c:d":{"e:f":2}}`, want: 2},
		{name: "member after a nested object's own nested object", object: `{"params":{"filter":{},"symbol":"BTC_USDT"},"side":"buy"}`, want: 2},
		{name: "colon in a string of an object without nesting", object: `{"time":"10:30","id":1}`, want: 2},
		{name: "opening brace in a string", object: `{"memo":"left {","sign":"redacted","sign":null}`, want: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, countMembers([]byte(tc.object)), "countMembers should count the object's own members")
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
