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

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/file"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

// defaultDataSliceLimit the mock slice data size limit to a default of 5
const defaultDataSliceLimit = 5

var (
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

		httpResponse.BodyParams = GetFilteredURLVals(vals, items)
	case textPlain:
		payload := res.Request.Header.Get("X-Gemini-Payload")
		j, dErr := base64.StdEncoding.DecodeString(payload)
		if dErr != nil {
			return dErr
		}

		httpResponse.BodyParams = string(j)

	default:
		// Replay compares the exclusion list's names exactly, so only credential names are filtered
		httpResponse.BodyParams, err = filterJSONDocument(body, new(Exclusion))
		if err != nil {
			return fmt.Errorf("error filtering request body: %w", err)
		}
	}

	httpResponse.Headers = GetFilteredHeader(res, items)
	httpResponse.QueryString = GetFilteredURLVals(res.Request.URL.Query(), items)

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
// and credential headers blanked for insertion into a mock test file
func GetFilteredHeader(res *http.Response, items Exclusion) http.Header {
	headers := res.Request.Header.Clone()
	for name, values := range headers {
		if len(values) > 0 && (isCredentialName(name) || IsExcluded(name, items.Headers)) {
			headers[name] = []string{""}
		}
	}
	return headers
}

// GetFilteredURLVals filters excluded and credential url value variables for
// insertion into a mock test file
func GetFilteredURLVals(vals url.Values, items Exclusion) string {
	for key := range vals {
		if isCredentialName(key) || IsExcluded(key, items.Variables) {
			vals.Set(key, "")
		}
	}
	return vals.Encode()
}

// CheckResponsePayload checks to see if there are any response body variables
// that should not be there.
func CheckResponsePayload(data []byte, items Exclusion, mockDataSliceLimit int) ([]byte, error) {
	var intermediary any
	if err := decodeLeadingJSONValue(data, &intermediary); err != nil {
		return nil, err
	}

	payload, err := CheckJSON(intermediary, &items, mockDataSliceLimit)
	if err != nil {
		return nil, err
	}

	return json.MarshalIndent(payload, "", " ")
}

// Reflection consts
const (
	Float64 = "float64"
	Slice   = "slice"
	String  = "string"
	Bool    = "bool"
	Invalid = "invalid"
)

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

// CheckJSON recursively parses json data to retract the values of excluded and
// credential names, including in JSON objects and arrays held in string fields.
// Credential strings read redactedValue and other excluded strings are blanked
func CheckJSON(data any, excluded *Exclusion, limit int) (any, error) {
	if value, ok := data.([]any); ok {
		sData := []any{}
		for i := range value {
			switch subvalue := value[i].(type) {
			case []any, map[string]any:
				checkedData, err := CheckJSON(subvalue, excluded, limit)
				if err != nil {
					return nil, err
				}
				sData = append(sData, checkedData)
				if limit > 0 && len(sData) >= limit {
					return sData, nil
				}
			default:
				// Primitive value doesn't need exclusions applied, e.g. float64 or string
				sData = append(sData, subvalue)
			}
		}
		return sData, nil
	}

	conv, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}

	var contextValue map[string]any
	if err := json.Unmarshal(conv, &contextValue); err != nil {
		return nil, err
	}

	if len(contextValue) == 0 {
		// Nil for some reason, should error out before in json.Unmarshal
		return map[string]any{}, nil
	}

	for key, val := range contextValue {
		switch reflect.ValueOf(val).Kind().String() {
		case String:
			switch {
			case excluded.redactsField(key):
				contextValue[key] = redactedValue
			case IsExcluded(key, excluded.Variables):
				contextValue[key] = "" // Zero val string
			default:
				// A string that only starts like JSON is kept as it is
				if text, ok := val.(string); ok {
					if filtered, err := filterJSONDocument(text, excluded); err == nil {
						contextValue[key] = filtered
					}
				}
			}
		case Float64:
			if excluded.excludesField(key) {
				contextValue[key] = 0.0 // Zero val float
			}
		case Slice:
			slice, ok := val.([]any)
			if !ok {
				return nil, common.GetTypeAssertError("[]any", val)
			}
			switch {
			case len(slice) == 0:
				// Empty slice found
				contextValue[key] = slice
			case excluded.excludesField(key):
				contextValue[key] = nil // Zero val slice
			default:
				contextValue[key], err = CheckJSON(slice, excluded, limit)
				if err != nil {
					return nil, err
				}
			}
		case Bool, Invalid: // Skip these bad boys for now
		default:
			// Recursively check map data
			contextValue[key], err = CheckJSON(val, excluded, limit)
			if err != nil {
				return nil, err
			}
		}
	}

	return contextValue, nil
}

// IsExcluded cross references the key with the excluded variables
func IsExcluded(key string, excludedVars []string) bool {
	for i := range excludedVars {
		if strings.EqualFold(key, excludedVars[i]) {
			return true
		}
	}
	return false
}

// filterJSONDocument returns a JSON object or array with the values of excluded and credential names filtered by
// CheckJSON, re-encoded only when a value changed, and any other document as it is
func filterJSONDocument(document string, excluded *Exclusion) (string, error) {
	if getJSONBodyShape(strings.TrimSpace(document)) == jsonBodyUnknown {
		return document, nil
	}
	var decoded any
	if err := json.Unmarshal([]byte(document), &decoded); err != nil {
		return "", fmt.Errorf("%w: %w", errInvalidJSONDocument, err)
	}
	filtered, err := CheckJSON(decoded, excluded, 0)
	if err != nil {
		return "", err
	}
	if reflect.DeepEqual(decoded, filtered) {
		return document, nil
	}
	encoded, err := json.Marshal(filtered)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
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
	if IsExcluded(name, credentialNames) {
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
	return (isCredentialName(name) && !strings.EqualFold(name, "key")) || IsExcluded(name, e.sessionSecrets)
}

// excludesField reports whether a JSON field's value is redacted or blanked
func (e *Exclusion) excludesField(name string) bool {
	return e.redactsField(name) || IsExcluded(name, e.Variables)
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
