package mock

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/thrasher-corp/gocryptotrader/common/file"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

// defaultDataSliceLimit the mock slice data size limit to a default of 5
const defaultDataSliceLimit = 5

var (
	// ErrResponseBodyNotJSON is returned, wrapped, by HTTPRecord and CheckResponsePayload for a response body they
	// cannot read as JSON, such as a file, so a caller can tell a body with nothing to record from a failure to record
	ErrResponseBodyNotJSON = errors.New("response body is not JSON")

	errMismatchedJSONBodyShape  = errors.New("mismatched JSON body shape")
	errUnsupportedJSONBodyShape = errors.New("unsupported JSON body shape")
	errUnexpectedTrailingJSON   = errors.New("unexpected trailing JSON content")
	errInvalidJSONDocument      = errors.New("invalid JSON document")
)

// HTTPResponse defines expected response from the end point including request
// data for pathing on the VCR server
type HTTPResponse struct {
	Data        json.RawMessage     `json:"data"`
	QueryString string              `json:"queryString"`
	BodyParams  string              `json:"bodyParams"`
	Headers     map[string][]string `json:"headers"`
}

// HTTPRecord will record the request and response to a default JSON file for
// mocking purposes, with credentials and session secrets filtered
// mockDataSliceLimit defaults to 5
func HTTPRecord(res *http.Response, service string, respContents []byte, mockDataSliceLimit int) error {
	if res == nil {
		return errors.New("http.Response cannot be nil")
	}

	if res.Request == nil {
		return errors.New("http.Request cannot be nil")
	}

	if res.Request.Method == "" {
		return errors.New("request method not supplied")
	}

	if service == "" {
		return errors.New("service not supplied cannot access correct mock file")
	}
	service = strings.ToLower(service)
	if mockDataSliceLimit == 0 {
		mockDataSliceLimit = defaultDataSliceLimit
	}
	outputFilePath := filepath.Join(DefaultDirectory, service, service+".json")
	_, err := os.Stat(outputFilePath)
	if err != nil {
		if os.IsExist(err) {
			return err
		}
		// check alternative path to add compatibility with /internal/testing/exchange/exchange.go MockHTTPInstance
		outputFilePath = filepath.Join("..", service, "testdata", "http.json")
		_, err = os.Stat(outputFilePath)
		if err != nil {
			return err
		}
	}

	contents, err := os.ReadFile(outputFilePath)
	if err != nil {
		return err
	}

	var m VCRMock
	if err := json.Unmarshal(contents, &m); err != nil {
		return err
	}

	if m.Routes == nil {
		m.Routes = make(map[string]map[string][]HTTPResponse)
	}

	items, err := getExcludedItems()
	if err != nil {
		return err
	}

	responseItems := items
	responseItems.sessionSecrets = sessionSecretFields[res.Request.URL.Path]

	var httpResponse HTTPResponse
	cleanedContents, err := CheckResponsePayload(respContents, responseItems, mockDataSliceLimit)
	if err != nil {
		return err
	}

	if err := json.Unmarshal(cleanedContents, &httpResponse.Data); err != nil {
		return err
	}

	var body string
	if res.Request.GetBody != nil {
		bodycopy, bodyErr := res.Request.GetBody()
		if bodyErr != nil {
			return bodyErr
		}
		payload, bodyErr := io.ReadAll(bodycopy)
		if bodyErr != nil {
			return bodyErr
		}
		body = string(payload)
	}

	switch res.Request.Header.Get(contentType) {
	case applicationURLEncoded:
		vals, urlErr := url.ParseQuery(body)
		if urlErr != nil {
			return urlErr
		}

		httpResponse.BodyParams = getFilteredURLVals(vals, items)
	case textPlain:
		payload, dErr := base64.StdEncoding.DecodeString(res.Request.Header.Get(geminiPayloadHeader))
		if dErr != nil {
			return dErr
		}
		// The header carries the request's body, which is stored and compared as a JSON body is
		body = string(payload)
		fallthrough
	default:
		// Replay compares the exclusion list's names exactly, so only credential names are filtered
		httpResponse.BodyParams, err = filterJSONDocument(body, new(Exclusion), false)
		if err != nil {
			return fmt.Errorf("error filtering request body: %w", err)
		}
	}

	httpResponse.Headers = GetFilteredHeader(res, items)
	httpResponse.QueryString = getFilteredURLVals(res.Request.URL.Query(), items)

	_, ok := m.Routes[res.Request.URL.Path]
	if !ok {
		m.Routes[res.Request.URL.Path] = make(map[string][]HTTPResponse)
		m.Routes[res.Request.URL.Path][res.Request.Method] = []HTTPResponse{httpResponse}
	} else {
		mockResponses, ok := m.Routes[res.Request.URL.Path][res.Request.Method]
		if !ok {
			m.Routes[res.Request.URL.Path][res.Request.Method] = []HTTPResponse{httpResponse}
		} else {
			switch res.Request.Method { // Based off method - check add or replace
			case http.MethodGet:
				for i := range mockResponses {
					mockQuery, urlErr := url.ParseQuery(mockResponses[i].QueryString)
					if urlErr != nil {
						return urlErr
					}

					if MatchURLVals(mockQuery, res.Request.URL.Query()) {
						mockResponses = slices.Delete(mockResponses, i, i+1)
						break
					}
				}
			case http.MethodPost, http.MethodDelete, http.MethodPut, http.MethodPatch:
				for i := range mockResponses {
					cType, ok := mockResponses[i].Headers[contentType]

					jCType := strings.Join(cType, "")
					var found bool
					switch jCType {
					case applicationURLEncoded:
						respQueryVals, urlErr := url.ParseQuery(body)
						if urlErr != nil {
							return urlErr
						}

						mockRespVals, urlErr := url.ParseQuery(mockResponses[i].BodyParams)
						if urlErr != nil {
							return urlErr
						}

						if found = MatchURLVals(respQueryVals, mockRespVals); found {
							// if found will delete instance and overwrite with new
							// data
							mockResponses = slices.Delete(mockResponses, i, i+1)
						}

					case applicationJSON, textPlain:
						trimmedStoredBody := strings.TrimSpace(mockResponses[i].BodyParams)
						trimmedRequestBody := strings.TrimSpace(body)
						storedShape := getJSONBodyShape(trimmedStoredBody)
						requestShape := getJSONBodyShape(trimmedRequestBody)
						switch {
						case storedShape == jsonBodyArray && requestShape == jsonBodyArray:
							reqVals, jErr := DeriveURLValsFromJSONArray([]byte(body))
							if jErr != nil {
								return jErr
							}

							mockVals, jErr := DeriveURLValsFromJSONArray([]byte(mockResponses[i].BodyParams))
							if jErr != nil {
								return jErr
							}

							if found = slices.EqualFunc(reqVals, mockVals, MatchURLVals); found {
								// if found will delete instance and overwrite with new
								// data
								mockResponses = slices.Delete(mockResponses, i, i+1)
							}
						case storedShape == jsonBodyObject && requestShape == jsonBodyObject:
							reqVals, jErr := DeriveURLValsFromJSONMap([]byte(body))
							if jErr != nil {
								return jErr
							}

							mockVals, jErr := DeriveURLValsFromJSONMap([]byte(mockResponses[i].BodyParams))
							if jErr != nil {
								return jErr
							}

							if found = MatchURLVals(reqVals, mockVals); found {
								// if the incoming query matches an existing, we will delete the existing mock record and overwrite with new data
								mockResponses = slices.Delete(mockResponses, i, i+1)
							}
						case storedShape != requestShape:
							return fmt.Errorf("%w request=%s stored=%s", errMismatchedJSONBodyShape, requestShape, storedShape)
						default:
							return fmt.Errorf("%w request=%s stored=%s", errUnsupportedJSONBodyShape, requestShape, storedShape)
						}
					case "":
						if !ok {
							// Assume query params are used
							mockQuery, urlErr := url.ParseQuery(mockResponses[i].QueryString)
							if urlErr != nil {
								return urlErr
							}

							if found = MatchURLVals(mockQuery, res.Request.URL.Query()); found {
								// if the incoming query matches an existing, we will delete the existing mock record and overwrite with new data
								mockResponses = slices.Delete(mockResponses, i, i+1)
							}
							break
						}
						fallthrough
					default:
						return fmt.Errorf("unhandled content type %s", jCType)
					}
					if found {
						break
					}
				}

			default:
				return fmt.Errorf("unhandled request method %s", res.Request.Method)
			}

			m.Routes[res.Request.URL.Path][res.Request.Method] = append(mockResponses, httpResponse)
		}
	}

	payload, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return err
	}

	return file.Write(outputFilePath, payload)
}

type jsonBodyShape string

const (
	jsonBodyUnknown jsonBodyShape = "unknown"
	jsonBodyArray   jsonBodyShape = "array"
	jsonBodyObject  jsonBodyShape = "object"
)

func getJSONBodyShape(body string) jsonBodyShape {
	switch {
	case strings.HasPrefix(body, "["):
		return jsonBodyArray
	case strings.HasPrefix(body, "{"):
		return jsonBodyObject
	default:
		return jsonBodyUnknown
	}
}

// GetFilteredHeader returns a copy of the request's http headers with excluded
// and credential headers blanked, and credentials filtered from the JSON a
// payload header carries, for insertion into a mock test file
func GetFilteredHeader(res *http.Response, items Exclusion) http.Header {
	headers := res.Request.Header.Clone()
	for name, values := range headers {
		if len(values) == 0 {
			continue
		}
		switch {
		case isCredentialName(name) || isExcluded(name, items.Headers):
			headers[name] = []string{""}
		case isExcluded(name, payloadHeaders):
			for i := range values {
				values[i] = filterPayloadHeader(values[i])
			}
		}
	}
	return headers
}

// filterPayloadHeader returns a payload header with credentials filtered from the JSON it carries as they are from a
// JSON request body, re-encoded only when filtering rewrites that JSON, or blank when it is not base64 or its JSON cannot
// be filtered
func filterPayloadHeader(encoded string) string {
	payload, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return ""
	}
	filtered, err := filterJSONDocument(string(payload), new(Exclusion), false)
	switch {
	case err != nil:
		return ""
	case filtered == string(payload):
		return encoded
	default:
		return base64.StdEncoding.EncodeToString([]byte(filtered))
	}
}

// getFilteredURLVals filters excluded and credential url value variables for
// insertion into a mock test file
func getFilteredURLVals(vals url.Values, items Exclusion) string {
	for key := range vals {
		if isCredentialName(key) || isExcluded(key, items.Variables) {
			vals.Set(key, "")
		}
	}
	return vals.Encode()
}

// CheckResponsePayload checks to see if there are any response body variables
// that should not be there.
func CheckResponsePayload(data []byte, items Exclusion, mockDataSliceLimit int) ([]byte, error) {
	var leading json.RawMessage
	if err := decodeLeadingJSONValue(data, &leading); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrResponseBodyNotJSON, err)
	}
	intermediary, _, err := decodeJSON(leading)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrResponseBodyNotJSON, err)
	}

	// Replies are not matched on replay, so JSON held in their strings stays as sent unless filtering rewrites it
	payload, err := filterJSONValue(intermediary, &items, mockDataSliceLimit, false)
	if err != nil {
		return nil, err
	}

	return json.MarshalIndent(payload, "", " ")
}

func decodeLeadingJSONValue(data []byte, target any) error {
	reader := bytes.NewReader(data)
	decoder := json.NewDecoder(reader)
	if err := decoder.Decode(target); err != nil {
		return err
	}

	bufferedRemainder, err := io.ReadAll(decoder.Buffered())
	if err != nil {
		return fmt.Errorf("could not read buffered trailing JSON data: %w", err)
	}

	readerRemainder, err := io.ReadAll(reader)
	if err != nil {
		return fmt.Errorf("could not read trailing JSON data: %w", err)
	}

	remainder := bytes.TrimSpace(append(bufferedRemainder, readerRemainder...))
	if len(remainder) == 0 || bytes.Equal(remainder, []byte(`""`)) {
		return nil
	}

	return fmt.Errorf("%w: %q", errUnexpectedTrailingJSON, remainder)
}

// filterJSONValue recursively parses JSON data to retract the values of excluded and credential names, including in JSON
// objects and arrays held in strings. Credential strings read redactedValue and other excluded strings are blanked,
// numbers under those names read 0 and non-empty lists and objects null. Numbers within objects are returned as
// jsonNumber, and a jsonNumber given keeps its digits. For matching, it also re-encodes JSON held in its strings that
// carries a credential, as filterJSONDocument does
func filterJSONValue(data any, excluded *Exclusion, limit int, matching bool) (any, error) {
	if value, ok := data.([]any); ok {
		sData := []any{}
		for i := range value {
			switch subvalue := value[i].(type) {
			case []any, map[string]any:
				checkedData, err := filterJSONValue(subvalue, excluded, limit, matching)
				if err != nil {
					return nil, err
				}
				sData = append(sData, checkedData)
				if limit > 0 && len(sData) >= limit {
					return sData, nil
				}
			case string:
				sData = append(sData, filterJSONText(subvalue, excluded, matching))
			default:
				// Numbers, bools and nulls don't need exclusions applied
				sData = append(sData, subvalue)
			}
		}
		return sData, nil
	}

	conv, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}

	contextValue, _, err := decodeJSONObject(conv)
	if err != nil {
		return nil, err
	}

	if len(contextValue) == 0 {
		// Nil for some reason, should error out before in json.Unmarshal
		return map[string]any{}, nil
	}

	for key, val := range contextValue {
		switch value := val.(type) {
		case string:
			switch {
			case excluded.redactsField(key):
				contextValue[key] = redactedValue
			case isExcluded(key, excluded.Variables):
				contextValue[key] = "" // Zero val string
			default:
				contextValue[key] = filterJSONText(value, excluded, matching)
			}
		case jsonNumber:
			if excluded.excludesField(key) {
				contextValue[key] = jsonNumber("0") // Zero val number
			}
		case []any:
			switch {
			case len(value) == 0:
				// Empty slice found
			case excluded.excludesField(key):
				contextValue[key] = nil // Zero val slice
			default:
				contextValue[key], err = filterJSONValue(value, excluded, limit, matching)
				if err != nil {
					return nil, err
				}
			}
		case map[string]any:
			if len(value) > 0 && excluded.excludesField(key) {
				contextValue[key] = nil
				continue
			}
			contextValue[key], err = filterJSONValue(value, excluded, limit, matching)
			if err != nil {
				return nil, err
			}
		default:
			// Bools and nulls are kept
		}
	}

	return contextValue, nil
}

func isExcluded(key string, excludedVars []string) bool {
	for i := range excludedVars {
		if strings.EqualFold(key, excludedVars[i]) {
			return true
		}
	}
	return false
}

// filterJSONDocument returns a JSON object or array with the values of excluded and credential names filtered as
// filterJSONValue filters them, and any other document as it is. The document is re-encoded with its numbers as sent
// only when a value changed, when one of its objects repeats a member name, keeping the last member of that name as
// decoding does, or, for matching, when it carries a credential, so requests compare in one form whatever their
// key order
func filterJSONDocument(document string, excluded *Exclusion, matching bool) (string, error) {
	if getJSONBodyShape(strings.TrimSpace(document)) == jsonBodyUnknown {
		return document, nil
	}
	decoded, repeated, err := decodeJSON([]byte(document))
	if err != nil {
		return "", fmt.Errorf("%w: %w", errInvalidJSONDocument, err)
	}
	if !repeated && !excluded.carriesCredential(decoded) {
		return document, nil
	}
	filtered, err := filterJSONValue(decoded, excluded, 0, matching)
	if err != nil {
		return "", err
	}
	if !matching && !repeated && reflect.DeepEqual(decoded, filtered) {
		return document, nil
	}
	encoded, err := json.Marshal(filtered)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// filterJSONText returns JSON held in a string as filterJSONDocument filters it, and a string that only starts like
// JSON as it is
func filterJSONText(text string, excluded *Exclusion, matching bool) string {
	if filtered, err := filterJSONDocument(text, excluded, matching); err == nil {
		return filtered
	}
	return text
}

// jsonNumber holds a JSON number as it was sent, so filtering keeps its digits, such as those of an integer above 2^53
type jsonNumber string

// MarshalJSON returns the number as it was sent
func (n jsonNumber) MarshalJSON() ([]byte, error) {
	return []byte(n), nil
}

// decodeJSON decodes a JSON value as Unmarshal into any does, refusing what it refuses, even in a member that a later
// one of the same name replaces, and holds each number as the jsonNumber it was sent as. It also reports whether an
// object at any depth of the value repeats a member name
func decodeJSON(data []byte) (value any, repeated bool, err error) {
	if err := json.Unmarshal(data, new(any)); err != nil {
		return nil, false, err
	}
	return decodeJSONValue(data)
}

// decodeJSONValue decodes a JSON value as decodeJSON does, apart from leaving unchecked a member that a later one of the
// same name replaces
func decodeJSONValue(data []byte) (value any, repeated bool, err error) {
	// Only JSON's own whitespace, as Unmarshal refuses other spaces such as U+00A0
	data = bytes.Trim(data, " \t\r\n")
	switch getJSONBodyShape(string(data)) {
	case jsonBodyObject:
		return decodeJSONObject(data)
	case jsonBodyArray:
		var elements []json.RawMessage
		if err := json.Unmarshal(data, &elements); err != nil {
			return nil, false, err
		}
		decoded := make([]any, len(elements))
		for i := range elements {
			element, elementRepeated, err := decodeJSONValue(elements[i])
			if err != nil {
				return nil, false, err
			}
			decoded[i] = element
			repeated = repeated || elementRepeated
		}
		return decoded, repeated, nil
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, false, err
	}
	if _, ok := value.(float64); ok {
		return jsonNumber(data), false, nil
	}
	return value, false, nil
}

// decodeJSONObject decodes a JSON object as decodeJSONValue does, and JSON null as an empty object
func decodeJSONObject(data []byte) (decoded map[string]any, repeated bool, err error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, false, err
	}
	repeated = countMembers(data) > len(fields)
	decoded = make(map[string]any, len(fields))
	for name, field := range fields {
		value, fieldRepeated, err := decodeJSONValue(field)
		if err != nil {
			return nil, false, err
		}
		decoded[name] = value
		repeated = repeated || fieldRepeated
	}
	return decoded, repeated, nil
}

// countMembers returns how many members a JSON object holds, those that a later member of the same name replaces
// included, by counting the name separators outside its strings and nested objects
func countMembers(object []byte) int {
	var count, depth int
	var inString, escaped bool
	for _, c := range object {
		switch {
		case escaped:
			escaped = false
		case inString:
			switch c {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
		case c == '"':
			inString = true
		case c == '{':
			depth++
		case c == '}':
			depth--
		case c == ':' && depth == 1:
			count++
		}
	}
	return count
}

// credentialNameSuffixes are matched against the end of a name in lower case without hyphens or underscores, so
// X-BAPI-API-KEY, OK-ACCESS-PASSPHRASE, apiSecret, AccessKeyId and refresh_token all match. Token alone is left out, as
// venues also name currencies and page cursors with it
var credentialNameSuffixes = []string{"key", "keyid", "secret", "passphrase", "password", "sign", "sig", "signature", "credential", "accesstoken", "refreshtoken", "authorization"}

// credentialNames are matched as written apart from case, as client_id without its underscore would also match the
// clientId venues send for an order
var credentialNames = []string{"Authent", "btse-api", "client_id", "proof_id", "tfa", "X-Auth", "X-User"}

var nameSeparators = strings.NewReplacer("-", "", "_", "")

// isCredentialName reports whether a header, parameter or JSON field name carries a credential, a signature or a
// session secret
func isCredentialName(name string) bool {
	if isExcluded(name, credentialNames) {
		return true
	}
	normalised := strings.ToLower(nameSeparators.Replace(name))
	return slices.ContainsFunc(credentialNameSuffixes, func(suffix string) bool {
		return strings.HasSuffix(normalised, suffix)
	})
}

// redactedValue replaces the strings of JSON credential fields, so code reading a recorded key or token back still gets
// one
const redactedValue = "redacted"

// geminiPayloadHeader carries a text/plain request's JSON body, base64 encoded, in place of the body
const geminiPayloadHeader = "X-Gemini-Payload"

// payloadHeaders name the headers carrying a request's JSON, base64 encoded: Gemini's, and Bitfinex's for its v1 API
var payloadHeaders = []string{geminiPayloadHeader, "X-Bfx-Payload"}

// sessionSecretFields names, by request path, the response fields holding a session secret under a name other responses
// use for public data, such as a currency named token
var sessionSecretFields = map[string][]string{
	"/api/v2/websockets_token/":     {"token"}, // Bitstamp
	"/v2/subscribe/get_key.do":      {"data"},  // LBank
	"/api/v1/bullet-private":        {"token"}, // KuCoin
	"/0/private/GetWebSocketsToken": {"token"}, // Kraken
}

var (
	excludedList  Exclusion
	m             sync.Mutex
	set           bool
	exclusionFile = DefaultDirectory + "exclusion.json"
)

var defaultExcludedHeaders = []string{
	"Key",
	"X-Mbx-Apikey",
	"Rest-Key",
	"Apiauth-Key",
	"X-Bapi-Api-Key",
	"X-Auth",
}

var defaultExcludedVariables = []string{
	"bsb",
	"user",
	"name",
	"real_name",
	"receiver_name",
	"account_number",
	"username",
	"apiKey",
	"api_key",
}

// Exclusion defines a list of items to be excluded from the main mock output
// this attempts a catch all approach and needs to be updated per exchange basis
type Exclusion struct {
	Headers   []string `json:"headers"`
	Variables []string `json:"variables"`

	// sessionSecrets names the fields of one endpoint's responses which are redacted like credentials
	sessionSecrets []string
}

// redactsField reports whether a JSON field's value is replaced with redactedValue: a credential, apart from key alone,
// which JSON also uses for currencies and stored files, or one of the exclusion's session secrets
func (e *Exclusion) redactsField(name string) bool {
	return (isCredentialName(name) && !strings.EqualFold(name, "key")) || isExcluded(name, e.sessionSecrets)
}

// excludesField reports whether a JSON field's value is redacted or blanked
func (e *Exclusion) excludesField(name string) bool {
	return e.redactsField(name) || isExcluded(name, e.Variables)
}

// carriesCredential reports whether a decoded JSON value holds a field whose value excludesField reports, at any depth,
// including in JSON held in strings. JSON held in a string that repeats a member name counts as carrying one, as its
// decoded value keeps only the last member of each name
func (e *Exclusion) carriesCredential(value any) bool {
	switch value := value.(type) {
	case map[string]any:
		for name, field := range value {
			if e.excludesField(name) || e.carriesCredential(field) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(value, e.carriesCredential)
	case string:
		if getJSONBodyShape(strings.TrimSpace(value)) != jsonBodyUnknown {
			decoded, repeated, err := decodeJSON([]byte(value))
			return err == nil && (repeated || e.carriesCredential(decoded))
		}
	}
	return false
}

// getExcludedItems checks to see if the variable is in the exclusion list as to
// not display secure items in mock file generator output
func getExcludedItems() (Exclusion, error) {
	m.Lock()
	defer m.Unlock()
	if !set {
		f, err := os.ReadFile(exclusionFile)
		if err != nil {
			if !strings.Contains(err.Error(), "no such file or directory") {
				return excludedList, err
			}

			excludedList.Headers = defaultExcludedHeaders
			excludedList.Variables = defaultExcludedVariables

			data, mErr := json.MarshalIndent(excludedList, "", " ")
			if mErr != nil {
				return excludedList, mErr
			}

			mErr = os.WriteFile(exclusionFile, data, os.ModePerm)
			if mErr != nil {
				return excludedList, mErr
			}
		} else {
			err = json.Unmarshal(f, &excludedList)
			if err != nil {
				return excludedList, err
			}

			if len(excludedList.Headers) == 0 || len(excludedList.Variables) == 0 {
				return excludedList, errors.New("exclusion list does not have names")
			}
		}

		set = true
	}

	return excludedList, nil
}
