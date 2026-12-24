package okx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/types"
)

var errRowFieldMissing = errors.New("row field missing")

// noResponseRow fails to decode with an error wrapping common.ErrNoResponse, as a row type's own decoder can
type noResponseRow struct{}

// UnmarshalJSON reports a missing field as common.ErrNoResponse
func (*noResponseRow) UnmarshalJSON([]byte) error {
	return fmt.Errorf("%w: %w", common.ErrNoResponse, errRowFieldMissing)
}

// bareNoResponseRow fails to decode with common.ErrNoResponse itself, as a row type's own decoder can
type bareNoResponseRow struct{}

// UnmarshalJSON reports every row as common.ErrNoResponse
func (*bareNoResponseRow) UnmarshalJSON([]byte) error {
	return common.ErrNoResponse
}

func TestSendHTTPRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, payload, errorText                           string
		errorCode                                          int64
		err                                                error
		slice, text, list, noResult, failingRows, bareRows bool
	}{
		{name: "object", payload: `{"code":"0","data":{"instId":"BTC-USDT-SWAP"}}`},
		{name: "single item", payload: `{"code":"0","data":[{"instId":"BTC-USDT-SWAP"}]}`},
		{name: "full array", payload: `{"code":"0","data":[{"instId":"BTC-USDT-SWAP"},{"instId":"ETH-USDT-SWAP"}]}`, slice: true},
		{name: "escaped string", payload: `{"code":"0","data":"a\"b\\c\n"}`, text: true},
		{name: "single escaped string", payload: `{"code":"0","data":["a\"b\\c\n"]}`, text: true},
		{name: "empty object result", payload: `{"code":"0","data":[]}`, errorText: "got 0 items"},
		{name: "multiple object results", payload: `{"code":"0","data":[{},{}]}`, errorText: "got 2 items"},
		{name: "invalid object", payload: `{"code":"0","data":{"fundingRate":"invalid"}}`, errorText: "cannot unmarshal response data directly"},
		{name: "invalid single item", payload: `{"code":"0","data":[{"fundingRate":"invalid"}]}`, errorText: "as the first array item"},
		{name: "missing data", payload: `{"code":"0"}`, err: common.ErrNoResponse},
		{name: "null object", payload: `{"code":"0","msg":"","data":null}`, err: common.ErrNoResponse},
		{name: "null single item", payload: `{"code":"0","msg":"","data":[null]}`, err: common.ErrNoResponse},
		{name: "null list", payload: `{"code":"0","msg":"","data":null}`, list: true},
		{name: "partial success with a null list", payload: `{"code":"2","msg":"partial","data":null}`, list: true, err: errPartialSuccess},
		{name: "partial success with a null object", payload: `{"code":"2","msg":"partial","data":null}`, err: errPartialSuccess},
		{name: "partial success with a null single item", payload: `{"code":"2","msg":"partial","data":[null]}`, err: errPartialSuccess},
		{name: "partial success without data", payload: `{"code":"2","msg":"partial"}`, err: errPartialSuccess},
		{name: "partial success without list data", payload: `{"code":"2","msg":"partial"}`, list: true, err: errPartialSuccess},
		{name: "partial success with rows failing on a wrapped no response", payload: `{"code":"2","msg":"partial","data":[{"ordId":"42"}]}`, failingRows: true, err: errRowFieldMissing},
		{name: "partial success with rows failing on no response itself", payload: `{"code":"2","msg":"partial","data":[{"ordId":"42"}]}`, failingRows: true, bareRows: true, err: common.ErrNoResponse},
		{name: "no result", payload: `{"code":"0","msg":"","data":[{"instId":"BTC-USDT-SWAP"}]}`, noResult: true},
		{name: "no result without data", payload: `{"code":"0","msg":""}`, noResult: true},
		{name: "no result with a partial success", payload: `{"code":"2","msg":"partial","data":null}`, noResult: true, err: errPartialSuccess},
		{name: "API error before incompatible data", payload: `{"code":"50001","msg":"service unavailable","data":42}`, errorText: "service unavailable", errorCode: 50001},
		{name: "unknown API error", payload: `{"code":"999999","data":[]}`, errorText: "999999", errorCode: 999999},
		{name: "documented API error without a message", payload: `{"code":"51603","data":[]}`, errorText: "order does not exist", errorCode: 51603},
		{name: "invalid header", payload: `{"code":"invalid","data":[]}`, errorText: "invalid"},
		{name: "malformed JSON", payload: `{"code":"0","data":[}`, errorText: "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newMockExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, err := w.Write([]byte(tc.payload))
				assert.NoError(t, err, "response should write")
			}))
			noResponse := errors.Is(tc.err, common.ErrNoResponse)
			if tc.noResult {
				err := ex.SendHTTPRequest(t.Context(), exchange.RestSpot, getFundingRateHistoryEPL, http.MethodGet, "public/funding-rate", nil, nil, request.UnauthenticatedRequest)
				assert.ErrorIs(t, err, tc.err, "a request wanting no result should only report the reply's outcome")
				assert.Equal(t, noResponse, errors.Is(err, common.ErrNoResponse), "only a successful reply without data should report no response")
				return
			}
			if tc.failingRows {
				var err error
				if tc.bareRows {
					var result []bareNoResponseRow
					err = ex.SendHTTPRequest(t.Context(), exchange.RestSpot, getFundingRateHistoryEPL, http.MethodGet, "public/funding-rate", nil, &result, request.UnauthenticatedRequest)
				} else {
					var result []noResponseRow
					err = ex.SendHTTPRequest(t.Context(), exchange.RestSpot, getFundingRateHistoryEPL, http.MethodGet, "public/funding-rate", nil, &result, request.UnauthenticatedRequest)
				}
				require.ErrorIs(t, err, tc.err, "a row's own decoding error must be reported")
				assert.ErrorIs(t, err, common.ErrNoResponse, "a row's decoding error should keep the no response it reports")
				assert.NotErrorIs(t, err, errPartialSuccess, "rows that failed to decode should not be reported as a partial success")
				return
			}
			if tc.list {
				var result []FundingRateResponse
				err := ex.SendHTTPRequest(t.Context(), exchange.RestSpot, getFundingRateHistoryEPL, http.MethodGet, "public/funding-rate", nil, &result, request.UnauthenticatedRequest)
				assert.ErrorIs(t, err, tc.err, "a null list should report only the reply's outcome")
				assert.Equal(t, noResponse, errors.Is(err, common.ErrNoResponse), "only a successful reply without data should report no response")
				assert.Empty(t, result, "a null list should decode as an empty one")
				return
			}
			if tc.slice {
				var result []FundingRateResponse
				require.NoError(t, ex.SendHTTPRequest(t.Context(), exchange.RestSpot, getFundingRateHistoryEPL, http.MethodGet, "public/funding-rate", nil, &result, request.UnauthenticatedRequest), "array response must decode")
				require.Len(t, result, 2, "both response items must survive")
				assert.Equal(t, "ETH-USDT-SWAP", result[1].InstrumentID, "second instrument should survive")
				return
			}
			if tc.text {
				var result string
				require.NoError(t, ex.SendHTTPRequest(t.Context(), exchange.RestSpot, getFundingRateHistoryEPL, http.MethodGet, "public/funding-rate", nil, &result, request.UnauthenticatedRequest), "string response must decode")
				assert.Equal(t, "a\"b\\c\n", result, "string escapes should survive envelope extraction")
				return
			}
			var result *FundingRateResponse
			err := ex.SendHTTPRequest(t.Context(), exchange.RestSpot, getFundingRateHistoryEPL, http.MethodGet, "public/funding-rate", nil, &result, request.UnauthenticatedRequest)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "a reply without an object must report the reply's outcome")
				assert.Equal(t, noResponse, errors.Is(err, common.ErrNoResponse), "only a successful reply without data should report no response")
				assert.Nil(t, result, "a reply without an object should leave no result")
				return
			}
			if tc.errorText != "" {
				require.ErrorContains(t, err, tc.errorText, "invalid response must retain useful error context")
				if tc.errorCode != 0 {
					var respErr *ResponseError
					require.ErrorAs(t, err, &respErr, "an API error must keep OKX's error code")
					assert.Equal(t, tc.errorCode, respErr.Code, "the API error should carry OKX's error code")
				}
				return
			}
			require.NoError(t, err, "typed response must decode")
			require.NotNil(t, result, "response must be populated")
			assert.Equal(t, "BTC-USDT-SWAP", result.InstrumentID, "instrument should decode")
		})
	}

	t.Run("a partly successful authenticated request reports its failure", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			result any
			err    error
		}{
			{name: "rows which decode", result: new([]OrderActionResponse), err: errPartialSuccess},
			{name: "rows which do not decode", result: new([]noResponseRow), err: errRowFieldMissing},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newMockExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(`{"code":"2","msg":"partial","data":[{"ordId":"42"}]}`))
				}))
				err := ex.SendHTTPRequest(t.Context(), exchange.RestSpot, placeMultipleOrdersEPL, http.MethodPost, "trade/batch-orders", nil, tc.result, request.AuthenticatedRequest)
				require.ErrorIs(t, err, tc.err, "SendHTTPRequest must report what the reply holds")
				assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendHTTPRequest should report that the authenticated request failed")
			})
		}
	})

	t.Run("an authenticated request acts for the account it started with as it waits and is sent again", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var signed []string
			ex := newMockExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if signed = append(signed, r.Header.Get("OK-ACCESS-KEY")); len(signed) == 1 {
					http.Error(w, `{"code":"50011","data":[]}`, http.StatusTooManyRequests)
					return
				}
				_, err := io.WriteString(w, `{"code":"0","data":[]}`)
				assert.NoError(t, err, "writing the reply should not error")
			}))
			ex.SetCredentials(primaryAccount())
			barrier, err := request.NewRateLimitBarrierContexts(t.Context(), 2)
			require.NoError(t, err, "NewRateLimitBarrierContexts must not error")
			result := make(chan error, 1)
			go func() {
				defer request.AbortRateLimitBarrier(barrier[0])
				result <- ex.SendHTTPRequest(barrier[0], exchange.RestSpot, cancelOrderEPL, http.MethodPost, "trade/cancel-order", nil, nil, request.AuthenticatedRequest)
			}()
			synctest.Wait()
			ex.SetCredentials(secondaryAccount())
			require.NoError(t, request.WaitForRateLimitBarrier(barrier[1]), "the request must be waiting for its rate limit")
			require.NoError(t, <-result, "SendHTTPRequest must not error")
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, []string{primaryAccount().Key, primaryAccount().Key}, signed, "both attempts should act for the account the request started with")
		})
	})

	t.Run("an authenticated request without usable credentials is not sent", func(t *testing.T) {
		t.Parallel()
		ex := newNoRequestExchange(t)
		ex.SkipAuthCheck = false
		err := ex.SendHTTPRequest(t.Context(), exchange.RestSpot, cancelOrderEPL, http.MethodPost, "trade/cancel-order", nil, nil, request.AuthenticatedRequest)
		assert.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled, "SendHTTPRequest should say why it cannot use the credentials")
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendHTTPRequest should report that the authenticated request failed")
	})

	t.Run("refuses a non-finite number without sending it", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			price float64
		}{
			{"NaN", math.NaN()},
			{"positive infinity", math.Inf(1)},
			{"negative infinity", math.Inf(-1)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newNoRequestExchange(t)
				var result []OrderActionResponse
				err := ex.SendHTTPRequest(t.Context(), exchange.RestSpot, placeOrderEPL, http.MethodPost, "trade/order", &PlaceOrderRequest{InstrumentID: "BTC-USDT", Size: 1, Price: types.Number(tc.price)}, &result, request.AuthenticatedRequest)
				assert.ErrorIs(t, err, types.ErrNonFiniteNumber, "SendHTTPRequest should refuse a payload holding a non-finite number")
				spread := PlaceSpreadOrderRequest{SpreadID: spreadPair.String(), Side: "buy", OrderType: orderLimit, Size: 1, Price: tc.price}
				for _, payload := range []struct {
					name  string
					value any
				}{
					{name: "a spread order passed by value", value: spread},
					{name: "a spread order held in a map", value: map[string]PlaceSpreadOrderRequest{"order": spread}},
				} {
					t.Run(payload.name, func(t *testing.T) {
						t.Parallel()
						var spreadResult []SpreadOrderResponse
						err := ex.SendHTTPRequest(t.Context(), exchange.RestSpot, placeSpreadOrderEPL, http.MethodPost, "sprd/order", payload.value, &spreadResult, request.AuthenticatedRequest)
						assert.ErrorIs(t, err, errNonFiniteNumber, "SendHTTPRequest should refuse a spread order holding a non-finite price")
					})
				}
			})
		}
	})
}

func TestResponseErrorError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  *ResponseError
		exp  string
	}{
		{"message", &ResponseError{Code: 51603, Message: "Order does not exist"}, "error code: `51603`; message: \"Order does not exist\""},
		{"documented code without a message", &ResponseError{Code: 51603}, "order does not exist"},
		{"undocumented code without a message", &ResponseError{Code: 999999}, "error code: `999999`"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.err.Error(), "Error should report the code and message")
		})
	}
}

func TestResponseErrorUnwrap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  *ResponseError
		exp  error
	}{
		{"message", &ResponseError{Code: 51603, Message: "Order does not exist"}, ErrorCodes["51603"]},
		{"documented code without a message", &ResponseError{Code: 51603}, ErrorCodes["51603"]},
		{"undocumented code", &ResponseError{Code: 999999}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, tc.err.Unwrap(), tc.exp, "Unwrap should return the code's documented error")
		})
	}
}

func TestUnmarshalResponseData(t *testing.T) {
	t.Parallel()
	type item struct {
		InstrumentID string `json:"instId"`
		Count        uint64 `json:"count"`
	}
	intoPointer := func(data json.RawMessage) (any, error) {
		var result *item
		err := unmarshalResponseData(data, &result)
		return result, err
	}
	intoSlice := func(data json.RawMessage) (any, error) {
		var result []item
		err := unmarshalResponseData(data, &result)
		return result, err
	}
	intoString := func(data json.RawMessage) (any, error) {
		var result string
		err := unmarshalResponseData(data, &result)
		return result, err
	}
	intoPopulatedSlice := func(data json.RawMessage) (any, error) {
		result := []item{{InstrumentID: "BTC-USDT"}}
		err := unmarshalResponseData(data, &result)
		return result, err
	}
	intoPointerSlice := func(data json.RawMessage) (any, error) {
		var result []*item
		err := unmarshalResponseData(data, &result)
		return result, err
	}
	intoBytes := func(data json.RawMessage) (any, error) {
		var result []byte
		err := unmarshalResponseData(data, &result)
		return result, err
	}
	intoRawMessage := func(data json.RawMessage) (any, error) {
		var result json.RawMessage
		err := unmarshalResponseData(data, &result)
		return result, err
	}
	intoNilSlicePointer := func(data json.RawMessage) (any, error) {
		return nil, unmarshalResponseData(data, (*[]item)(nil))
	}
	intoNilObjectPointer := func(data json.RawMessage) (any, error) {
		return nil, unmarshalResponseData(data, (**item)(nil))
	}
	intoNothing := func(data json.RawMessage) (any, error) {
		return nil, unmarshalResponseData(data, nil)
	}
	for _, tc := range []struct {
		name   string
		data   string
		decode func(json.RawMessage) (any, error)
		exp    any
		err    string
		errIs  error
		// decodeTarget is the typed nil result whose own decoding error the row expects
		decodeTarget any
	}{
		{name: "object", data: `{"instId":"BTC-USDT","count":2}`, decode: intoPointer, exp: &item{InstrumentID: "BTC-USDT", Count: 2}},
		{name: "single item array", data: `[{"instId":"BTC-USDT","count":2}]`, decode: intoPointer, exp: &item{InstrumentID: "BTC-USDT", Count: 2}},
		{name: "null", data: `null`, decode: intoPointer, exp: (*item)(nil), errIs: common.ErrNoResponse},
		{name: "null padded with whitespace", data: " \n null \t", decode: intoPointer, exp: (*item)(nil), errIs: common.ErrNoResponse},
		{name: "null single item", data: `[null]`, decode: intoPointer, exp: (*item)(nil), errIs: common.ErrNoResponse},
		{name: "null into a string", data: `null`, decode: intoString, exp: "", errIs: common.ErrNoResponse},
		{name: "null into a slice", data: `null`, decode: intoSlice, exp: []item(nil)},
		{name: "null into a populated slice", data: `null`, decode: intoPopulatedSlice, exp: []item(nil)},
		{name: "null into a slice of pointers", data: `null`, decode: intoPointerSlice, exp: []*item(nil)},
		{name: "null row in a slice", data: `[null]`, decode: intoPointerSlice, exp: []*item{nil}},
		{name: "null into bytes", data: `null`, decode: intoBytes, exp: []byte(nil), errIs: common.ErrNoResponse},
		{name: "null into a raw message", data: `null`, decode: intoRawMessage, exp: json.RawMessage(nil), errIs: common.ErrNoResponse},
		{name: "null into a nil slice pointer", data: `null`, decode: intoNilSlicePointer, errIs: common.ErrNoResponse},
		{name: "object into a nil object pointer", data: `{"instId":"BTC-USDT"}`, decode: intoNilObjectPointer, decodeTarget: (**item)(nil)},
		{name: "full array into a nil slice pointer", data: `[{"instId":"BTC-USDT"},{"instId":"ETH-USDT"}]`, decode: intoNilSlicePointer, decodeTarget: (*[]item)(nil)},
		{name: "no result", data: `[{"instId":"BTC-USDT"}]`, decode: intoNothing},
		{name: "no result without data", decode: intoNothing},
		{name: "missing data into a slice", decode: intoSlice, exp: []item(nil), errIs: common.ErrNoResponse},
		{name: "full array", data: `[{"instId":"BTC-USDT"},{"instId":"ETH-USDT"}]`, decode: intoSlice, exp: []item{{InstrumentID: "BTC-USDT"}, {InstrumentID: "ETH-USDT"}}},
		{name: "empty array into a slice", data: `[]`, decode: intoSlice, exp: []item{}},
		{name: "string", data: `"a\"b"`, decode: intoString, exp: `a"b`},
		{name: "single string array", data: `["a\"b"]`, decode: intoString, exp: `a"b`},
		{name: "empty array into a single item", data: `[]`, decode: intoPointer, err: "or as a single-item array (got 0 items)"},
		{name: "several items into a single item", data: `[{},{}]`, decode: intoPointer, err: "or as a single-item array (got 2 items)"},
		{name: "undecodable object", data: `{"count":"x"}`, decode: intoPointer, err: "or as an array"},
		{name: "undecodable single item", data: `[{"count":"x"}]`, decode: intoPointer, err: "or as the first array item"},
		{name: "number into a single item", data: `42`, decode: intoPointer, err: "or as an array"},
		{name: "missing data", decode: intoPointer, exp: (*item)(nil), errIs: common.ErrNoResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := tc.decode(json.RawMessage(tc.data))
			if tc.decodeTarget != nil {
				decodeErr := json.Unmarshal([]byte(tc.data), tc.decodeTarget)
				require.Error(t, decodeErr, "the data must not decode into a typed nil result")
				assert.ErrorContains(t, err, decodeErr.Error(), "unmarshalResponseData should report the decoder's error for a typed nil result")
				return
			}
			if tc.errIs != nil {
				require.ErrorIs(t, err, tc.errIs, "unmarshalResponseData must report a reply without data")
				assert.Equal(t, tc.exp, result, "unmarshalResponseData should leave the result without data")
				return
			}
			if tc.err != "" {
				require.ErrorContains(t, err, "cannot unmarshal response data directly", "unmarshalResponseData must report the direct decoding failure")
				assert.ErrorContains(t, err, tc.err, "unmarshalResponseData should report why the array fallback failed")
				return
			}
			require.NoError(t, err, "unmarshalResponseData must not error")
			assert.Equal(t, tc.exp, result, "unmarshalResponseData should decode the data")
		})
	}
}

func TestNoResponse(t *testing.T) {
	t.Parallel()
	type item struct{}
	for _, tc := range []struct {
		name   string
		data   string
		result any
		exp    bool
	}{
		{name: "no result", data: `null`},
		{name: "no result without data"},
		{name: "missing data", result: new(*item), exp: true},
		{name: "blank data", data: " \n\t", result: new(*item), exp: true},
		{name: "null object", data: `null`, result: new(*item), exp: true},
		{name: "null padded with whitespace", data: " null \n", result: new(*item), exp: true},
		{name: "null list", data: `null`, result: new([]item)},
		{name: "null into a typed nil list pointer", data: `null`, result: (*[]item)(nil), exp: true},
		{name: "object into a typed nil object pointer", data: `{}`, result: (**item)(nil)},
		{name: "missing data into a list", result: new([]item), exp: true},
		{name: "object", data: `{}`, result: new(*item)},
		{name: "empty list", data: `[]`, result: new([]item)},
		{name: "null row", data: `[null]`, result: new(*item)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, noResponse(json.RawMessage(tc.data), tc.result), "noResponse should report whether the data holds a response for the result")
		})
	}
}

func TestIsList(t *testing.T) {
	t.Parallel()
	type item struct{}
	type items []item
	for _, tc := range []struct {
		name   string
		result any
		exp    bool
	}{
		{name: "nil"},
		{name: "typed nil list pointer", result: (*[]item)(nil)},
		{name: "list", result: new([]item), exp: true},
		{name: "list of pointers", result: new([]*item), exp: true},
		{name: "list of strings", result: new([]string), exp: true},
		{name: "list value", result: []item{}},
		{name: "object pointer", result: new(*item)},
		{name: "pointer to a list pointer", result: new(*[]item)},
		{name: "bytes", result: new([]byte)},
		{name: "raw message", result: new(json.RawMessage)},
		{name: "named list", result: new(items)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, isList(tc.result), "isList should report whether a null decodes into the result as an empty list")
		})
	}
}

func TestSetTimeWindowParams(t *testing.T) {
	t.Parallel()
	start, end, ahead := time.UnixMilli(1795392000000), time.UnixMilli(1795402800000), time.Now().Add(time.Hour)
	for _, tc := range []struct {
		name       string
		start, end time.Time
		accepted   []error
		exp        url.Values
		err        error
		errText    string
	}{
		{name: "no bounds"},
		{name: "start", start: start, exp: url.Values{"before": {"1795392000000"}}},
		{name: "end", end: end, exp: url.Values{"after": {"1795402800000"}}},
		{name: "both bounds", start: start, end: end, exp: url.Values{"before": {"1795392000000"}, "after": {"1795402800000"}}},
		{name: "a start within a millisecond", start: start.Add(-time.Nanosecond), end: end, exp: url.Values{"before": {"1795391999999"}, "after": {"1795402800000"}}},
		{name: "a start at the Unix epoch alone", start: time.Unix(0, 0), exp: url.Values{"before": {"0"}}},
		{name: "an end at the Unix epoch alone", end: time.Unix(0, 0), exp: url.Values{"after": {"0"}}},
		{name: "a start at the Unix epoch beside an end", start: time.Unix(0, 0), end: end, err: common.ErrDateUnset, errText: "before 1970-01-01T00:00:00Z, after 2026-11-23T03:00:00Z"},
		{name: "an end at the Unix epoch beside a start", start: start, end: time.Unix(0, 0), err: common.ErrDateUnset, errText: "before 2026-11-23T00:00:00Z, after 1970-01-01T00:00:00Z"},
		{name: "start after end", start: end, end: start, err: common.ErrStartAfterEnd, errText: "before 2026-11-23T03:00:00Z, after 2026-11-23T00:00:00Z"},
		{name: "start a nanosecond after end", start: start.Add(time.Nanosecond), end: start, err: common.ErrStartAfterEnd, errText: "before 2026-11-23T00:00:00.000000001Z, after 2026-11-23T00:00:00Z"},
		{name: "start equal to end", start: start, end: start, err: common.ErrStartEqualsEnd, errText: "before 2026-11-23T00:00:00Z, after 2026-11-23T00:00:00Z"},
		{name: "start equal to end, accepted", start: start, end: start, accepted: []error{common.ErrStartEqualsEnd}, exp: url.Values{"before": {"1795392000000"}, "after": {"1795392000000"}}},
		{
			name: "start in the future", start: ahead, end: ahead.Add(time.Hour), err: common.ErrStartAfterTimeNow,
			errText: "before " + ahead.UTC().Format(time.RFC3339Nano) + ", after " + ahead.Add(time.Hour).UTC().Format(time.RFC3339Nano),
		},
		{
			name: "start in the future, accepted", start: ahead, end: ahead.Add(time.Hour), accepted: []error{common.ErrStartAfterTimeNow},
			exp: url.Values{"before": {strconv.FormatInt(ahead.UnixMilli(), 10)}, "after": {strconv.FormatInt(ahead.Add(time.Hour).UnixMilli(), 10)}},
		},
		{name: "start after end beside another accepted error", start: end, end: start, accepted: []error{common.ErrStartEqualsEnd}, err: common.ErrStartAfterEnd, errText: "before 2026-11-23T03:00:00Z, after 2026-11-23T00:00:00Z"},
		{name: "start before 1970", start: time.UnixMilli(-1).UTC(), end: end, err: common.ErrTimeBeforeUnixEpoch, errText: "before: time before the Unix epoch: 1969-12-31 23:59:59.999 +0000 UTC"},
		{name: "end before 1970", end: time.UnixMilli(-1).UTC(), err: common.ErrTimeBeforeUnixEpoch, errText: "after: time before the Unix epoch: 1969-12-31 23:59:59.999 +0000 UTC"},
		{name: "end past the last millisecond", start: start, end: time.UnixMilli(math.MaxInt64).Add(time.Millisecond).UTC(), err: common.ErrTimeTooLate, errText: "after: time later than a request param can hold: 292278994-08-17 07:12:55.808 +0000 UTC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{"instId": {"BTC-USDT"}}
			err := setTimeWindowParams(params, "before", tc.start, "after", tc.end, tc.accepted...)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "setTimeWindowParams must refuse the window")
				assert.ErrorContains(t, err, tc.errText, "setTimeWindowParams should name the bounds it refuses")
				return
			}
			require.NoError(t, err, "setTimeWindowParams must not error")
			exp := url.Values{"instId": {"BTC-USDT"}}
			maps.Copy(exp, tc.exp)
			assert.Equal(t, exp, params, "setTimeWindowParams should add each set bound in milliseconds and keep the other parameters")
		})
	}
}

var nonFiniteNumbers = []float64{math.NaN(), math.Inf(1), math.Inf(-1)}

func TestCheckFinite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		number float64
		err    string
	}{
		{name: "zero"},
		{name: "a negative number", number: -30.5},
		{name: "the largest number", number: math.MaxFloat64},
		{name: "NaN", number: math.NaN(), err: "request number is not finite: Price is NaN"},
		{name: "positive infinity", number: math.Inf(1), err: "request number is not finite: Price is +Inf"},
		{name: "negative infinity", number: math.Inf(-1), err: "request number is not finite: Price is -Inf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkFinite("Price", tc.number)
			if tc.err == "" {
				assert.NoError(t, err, "checkFinite should accept a finite number")
				return
			}
			require.ErrorIs(t, err, errNonFiniteNumber, "checkFinite must refuse a number which is not finite")
			assert.EqualError(t, err, tc.err, "checkFinite should name the field and its number")
		})
	}
}

func TestFormatDecimal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		number float64
		exp    string
		err    string
	}{
		{name: "zero", exp: "0"},
		{name: "negative zero", number: math.Copysign(0, -1), exp: "-0"},
		{name: "a negative number", number: -30.5, exp: "-30.5"},
		{name: "a number below 1e-6", number: 0.000000000217, exp: "0.000000000217"},
		{name: "a number above 1e21", number: 2e21, exp: "2000000000000000000000"},
		{name: "NaN", number: math.NaN(), err: "request number is not finite: px is NaN"},
		{name: "positive infinity", number: math.Inf(1), err: "request number is not finite: px is +Inf"},
		{name: "negative infinity", number: math.Inf(-1), err: "request number is not finite: px is -Inf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := formatDecimal("px", tc.number)
			if tc.err != "" {
				require.ErrorIs(t, err, errNonFiniteNumber, "formatDecimal must refuse a non-finite number")
				assert.EqualError(t, err, tc.err, "formatDecimal should name the field and the number it refuses")
				assert.Empty(t, got, "formatDecimal should return no text for a number it refuses")
				return
			}
			require.NoError(t, err, "formatDecimal must not error")
			assert.Equal(t, tc.exp, got, "formatDecimal should return the number as a plain decimal")
		})
	}
}

func TestSetDecimalParam(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		number float64
		exp    url.Values
		err    string
	}{
		{name: "zero"},
		{name: "negative zero", number: math.Copysign(0, -1)},
		{name: "a positive number", number: 70000.5, exp: url.Values{"px": {"70000.5"}}},
		{name: "a negative number", number: -1, exp: url.Values{"px": {"-1"}}},
		{name: "a number below 1e-6", number: 0.000000000217, exp: url.Values{"px": {"0.000000000217"}}},
		{name: "NaN", number: math.NaN(), err: "request number is not finite: px is NaN"},
		{name: "positive infinity", number: math.Inf(1), err: "request number is not finite: px is +Inf"},
		{name: "negative infinity", number: math.Inf(-1), err: "request number is not finite: px is -Inf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, exp := url.Values{"instId": {"BTC-USDT"}}, url.Values{"instId": {"BTC-USDT"}}
			err := setDecimalParam(params, "px", tc.number)
			if tc.err != "" {
				require.ErrorIs(t, err, errNonFiniteNumber, "setDecimalParam must refuse a non-finite number")
				assert.EqualError(t, err, tc.err, "setDecimalParam should name the parameter and the number it refuses")
			} else {
				require.NoError(t, err, "setDecimalParam must not error")
				maps.Copy(exp, tc.exp)
			}
			assert.Equal(t, exp, params, "setDecimalParam should add a set number and keep the other parameters")
		})
	}
}

func TestGetStatusError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		statusCode    uint64
		statusMessage string
		err           string
	}{
		{name: "success", statusMessage: "Order placed"},
		{name: "success without a message"},
		{name: "failure", statusCode: 51008, statusMessage: "Order failed. Insufficient USDT balance in account.", err: "status code: `51008` status message: \"Order failed. Insufficient USDT balance in account.\""},
		{name: "failure without a message", statusCode: 1, err: "status code: `1` status message: \"\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := getStatusError(tc.statusCode, tc.statusMessage)
			if tc.err == "" {
				assert.NoError(t, err, "getStatusError should report no error for a zero status code")
				return
			}
			assert.EqualError(t, err, tc.err, "getStatusError should report the status code and message")
		})
	}
}

// Please supply your own keys here to do authenticated endpoint testing
const (
	canManipulateRealOrders = false
	useTestNet              = false
)

// Please supply your own credentials here to do authenticated endpoint testing
var apiCredentials = &accounts.Credentials{
	Key:      "",
	Secret:   "",
	ClientID: "", // passphrase
}

var e *Exchange

var mainPair = currency.NewPairWithDelimiter("BTC", "USDT", "-") // Is used for spot, margin symbols and underlying contracts

var optionsPair = currency.NewPairWithDelimiter("BTC", "USD", "-")

var futuresPair = currency.NewPairWithDelimiter("BTC", "USD", "-") // OKX lists no delivery futures for BTC-USDT

var perpetualSwapPair = currency.NewPairWithDelimiter("BTC", "USDT-SWAP", "-")

var spreadPair = currency.NewPairWithDelimiter("BTC", "USDT_BTC-USDT-SWAP", currency.DashDelimiter)

// contextGenerate sends an optional value to allow test requests
// named this way, so it shows up in auto-complete and reminds you to use it
func contextGenerate() context.Context {
	return context.WithValue(context.Background(), testNetVal, useTestNet)
}

// skipIfRecordingOrCredentialsUnset applies SkipLiveTestIfCredentialsUnset's checks to ex and skips the test while ex
// is recording. Use it as the test's guard: the mock README adds recording lines before a test's guard, so a recording
// check placed above the guard could run before them
func skipIfRecordingOrCredentialsUnset(t *testing.T, ex *Exchange, canManipulateOrders ...bool) {
	t.Helper()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateOrders...)
	if ex.HTTPRecording {
		t.Skip("the recorded replies are checked in mock mode")
	}
}

const listingSettlePeriod = time.Minute

func nextListedExpiry(instruments []InstrumentResponse, now time.Time) time.Time {
	pendingExpiries := make(map[string]bool)
	settled := now.Add(-listingSettlePeriod)
	for i := range instruments {
		if listTime := instruments[i].ListTime.Time(); !strings.EqualFold(instruments[i].State, instrumentStateLive) || listTime.IsZero() || listTime.After(settled) {
			pendingExpiries[instruments[i].ExpiryTime.Time().UTC().Format(expiryDateLayout)] = true
		}
	}
	today := now.UTC().Truncate(24 * time.Hour)
	for i := range instruments {
		expTime := instruments[i].ExpiryTime.Time()
		if !expTime.UTC().Truncate(24*time.Hour).After(today) || pendingExpiries[expTime.UTC().Format(expiryDateLayout)] {
			continue
		}
		return expTime
	}
	return time.Time{}
}

func TestNextListedExpiry(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.October, 5, 23, 56, 0, 0, time.UTC)
	nextDay := time.Date(2026, time.October, 6, 8, 0, 0, 0, time.UTC)
	later := nextDay.AddDate(0, 0, 1)
	listed := now.Add(-time.Hour)
	option := func(expiry time.Time, state string, listTime time.Time) InstrumentResponse {
		return InstrumentResponse{ExpiryTime: types.Time(expiry), State: state, ListTime: types.Time(listTime)}
	}
	for _, tc := range []struct {
		name        string
		instruments []InstrumentResponse
		expected    time.Time
	}{
		{"nearest expiry", []InstrumentResponse{option(nextDay, "live", listed), option(later, "live", listed)}, nextDay},
		{"preopen strike", []InstrumentResponse{option(nextDay, "live", listed), option(nextDay, "preopen", now.Add(5*time.Minute)), option(later, "live", listed)}, later},
		{"strike listing later", []InstrumentResponse{option(nextDay, "live", listed), option(nextDay, "live", now.Add(time.Minute)), option(later, "live", listed)}, later},
		{"strike without listing time", []InstrumentResponse{option(nextDay, "live", listed), option(nextDay, "live", time.Time{}), option(later, "live", listed)}, later},
		{"strike listed now", []InstrumentResponse{option(nextDay, "live", listed), option(nextDay, "live", now), option(later, "live", listed)}, later},
		{"strike listed seconds ago", []InstrumentResponse{option(nextDay, "live", listed), option(nextDay, "live", now.Add(-8*time.Second)), option(later, "live", listed)}, later},
		{"strike listed one settle period ago", []InstrumentResponse{option(nextDay, "live", listed), option(nextDay, "live", now.Add(-listingSettlePeriod)), option(later, "live", listed)}, nextDay},
		{"strike listed just under one settle period ago", []InstrumentResponse{option(nextDay, "live", listed), option(nextDay, "live", now.Add(-listingSettlePeriod+time.Millisecond)), option(later, "live", listed)}, later},
		{"preopen strike past its listing time", []InstrumentResponse{option(nextDay, "live", listed), option(nextDay, "preopen", listed), option(later, "live", listed)}, later},
		{"preopen strike in another time zone", []InstrumentResponse{option(nextDay, "live", listed), option(nextDay.In(time.FixedZone("UTC-12", -12*60*60)), "preopen", now.Add(5*time.Minute)), option(later, "live", listed)}, later},
		{"state in upper case", []InstrumentResponse{option(nextDay, "LIVE", listed), option(later, "live", listed)}, nextDay},
		{"expiry later today", []InstrumentResponse{option(now.Add(3*time.Minute), "live", listed), option(nextDay, "live", listed)}, nextDay},
		{"expired", []InstrumentResponse{option(now.Add(-time.Minute), "live", listed), option(nextDay, "live", listed)}, nextDay},
		{"no listed expiry", []InstrumentResponse{option(nextDay, "preopen", now.Add(5*time.Minute))}, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, nextListedExpiry(tc.instruments, now), "nextListedExpiry should return the expected expiry")
		})
	}
}

func (e *Exchange) instrumentFamilyFromInstID(instrumentType, instID string) (string, error) {
	e.instrumentsInfoMapLock.Lock()
	defer e.instrumentsInfoMapLock.Unlock()
	if instrumentType != "" {
		insts, okay := e.instrumentsInfoMap[instrumentType]
		if !okay {
			return "", errInvalidInstrumentType
		}
		for a := range insts {
			if insts[a].InstrumentID.String() == instID {
				return insts[a].InstrumentFamily, nil
			}
		}
	} else {
		for _, insts := range e.instrumentsInfoMap {
			for a := range insts {
				if insts[a].InstrumentID.String() == instID {
					return insts[a].InstrumentFamily, nil
				}
			}
		}
	}
	return "", fmt.Errorf("instrument family not found for instrument %s", instID)
}

// writeOKXData writes a successful OKX JSON response carrying data.
func writeOKXData(tb testing.TB, w http.ResponseWriter, data any) {
	tb.Helper()
	encoded, err := json.Marshal(map[string]any{"code": "0", "msg": "", "data": data})
	if err != nil {
		tb.Errorf("marshalling mock response should not error: %v", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(encoded)
}

// mockRequestLimit caps the requests one mock exchange answers. A pager whose
// stop regresses asks for the same page forever, so past the cap the mock fails
// the request and the test fails instead of hanging until go test's timeout.
// The busiest mock, which TestCancelAllOrders' filter subtests share, answers
// 121.
const mockRequestLimit = 200

// limitMockRequests serves the first mockRequestLimit requests with h and fails
// the rest.
func limitMockRequests(tb testing.TB, h http.Handler) http.Handler {
	tb.Helper()
	var served atomic.Int64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if served.Add(1) > mockRequestLimit {
			tb.Errorf("mock exchange received more than %d requests, the last for %s", mockRequestLimit, r.URL)
			http.Error(w, "mock request limit exceeded", http.StatusBadRequest)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func TestLimitMockRequests(t *testing.T) {
	t.Parallel()
	served := 0
	recorder := &testutils.FailureRecorder{TB: t}
	handler := limitMockRequests(recorder, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served++
		w.WriteHeader(http.StatusNoContent)
	}))
	serve := func() int {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/funding", http.NoBody))
		return response.Code
	}
	for range mockRequestLimit {
		assert.Equal(t, http.StatusNoContent, serve(), "a request within the limit should reach the handler")
	}
	assert.Empty(t, recorder.Failures, "requests within the limit should not fail the test")
	assert.Equal(t, http.StatusBadRequest, serve(), "a request past the limit should be refused")
	assert.Equal(t, mockRequestLimit, served, "a request past the limit should not reach the handler")
	assert.Len(t, recorder.Failures, 1, "a request past the limit should fail the test")
}

// newMockExchange returns an exchange whose REST endpoints all point at a test
// server running h.
func newMockExchange(tb testing.TB, h http.Handler) *Exchange {
	tb.Helper()
	e := new(Exchange)
	require.NoError(tb, testexch.Setup(e), "Test instance Setup must not error")
	require.NoError(tb, e.DisableRateLimiter(), "the limiter must disable: the mock answers at once, so the rate limiters every test in the package shares would only hold its requests back behind other tests")
	srv := httptest.NewTestServer(tb, limitMockRequests(tb, h))
	b := e.GetBase()
	b.SkipAuthCheck = true
	require.NoError(tb, e.SetHTTPClient(srv.Client()), "SetHTTPClient must not error")
	for k := range b.API.Endpoints.GetURLMap() {
		require.NoErrorf(tb, b.API.Endpoints.SetRunningURL(k, srv.URL+"/"), "Setup must point endpoint %s at the mock server", k)
	}
	return e
}

// newNoRequestExchange returns an exchange whose mock server fails the test on any request, for requests refused before
// they are sent
func newNoRequestExchange(t *testing.T) *Exchange {
	t.Helper()
	return newMockExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Failf(t, "unexpected request", "a refused request should not reach %s", r.URL.Path)
		http.NotFound(w, r)
	}))
}

// expectRequest serves requests with h and fails the test should none arrive, as h's checks would then not have run
func expectRequest(tb testing.TB, h http.HandlerFunc) http.HandlerFunc {
	tb.Helper()
	var arrived atomic.Bool
	tb.Cleanup(func() { assert.True(tb, arrived.Load(), "the mock exchange should receive a request") })
	return func(w http.ResponseWriter, r *http.Request) {
		arrived.Store(true)
		h(w, r)
	}
}

// pinRequest returns a handler which checks each request's method, path, query and JSON body, and that a POST is signed, as
// all of OKX's are but the grid bot's minimum investment, and answers it with data
func pinRequest(tb testing.TB, method, path, query, body string, data any) http.HandlerFunc {
	tb.Helper()
	wantQuery, err := url.ParseQuery(query)
	require.NoError(tb, err, "the expected query must parse")
	return func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(tb, method, r.Method, "request method should match")
		assert.Equal(tb, path, r.URL.Path, "request path should match")
		assert.Equal(tb, wantQuery, r.URL.Query(), "request query should match")
		if method == http.MethodPost {
			assert.NotEmpty(tb, r.Header.Get("OK-ACCESS-SIGN"), "request should be signed")
		}
		gotBody, err := io.ReadAll(r.Body)
		if assert.NoError(tb, err, "reading the request body should not error") {
			if body == "" {
				assert.Empty(tb, gotBody, "request body should be empty")
			} else {
				assert.JSONEq(tb, body, string(gotBody), "request body should match")
			}
		}
		writeOKXData(tb, w, data)
	}
}

func TestPinRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		change  func(*http.Request)
		failure string
	}{
		{name: "accepts the request it pins"},
		{name: "fails another method", change: func(r *http.Request) { r.Method = http.MethodPut }, failure: "request method should match"},
		{name: "fails another path", change: func(r *http.Request) { r.URL.Path = "/trade/orders" }, failure: "request path should match"},
		{name: "fails another query", change: func(r *http.Request) { r.URL.RawQuery = "tag=b" }, failure: "request query should match"},
		{name: "fails another body", change: func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader(`{"sz":"2"}`)) }, failure: "request body should match"},
		{name: "fails an unsigned POST", change: func(r *http.Request) { r.Header.Del("OK-ACCESS-SIGN") }, failure: "request should be signed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorder := &testutils.FailureRecorder{TB: t}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/trade/order?tag=a", strings.NewReader(`{"sz":"1"}`))
			r.Header.Set("OK-ACCESS-SIGN", "signature")
			if tc.change != nil {
				tc.change(r)
			}
			response := httptest.NewRecorder()
			pinRequest(recorder, http.MethodPost, "/trade/order", "tag=a", `{"sz":"1"}`, "reply")(response, r)
			assert.JSONEq(t, `{"code":"0","msg":"","data":"reply"}`, response.Body.String(), "pinRequest should answer with the data given")
			if tc.failure == "" {
				assert.Empty(t, recorder.Failures, "pinRequest should not fail the request it pins")
				return
			}
			require.Len(t, recorder.Failures, 1, "pinRequest must fail the one part which differs")
			assert.Contains(t, recorder.Failures[0], tc.failure, "pinRequest should name the part which differs")
		})
	}

	t.Run("fails a body where none is pinned, but not an unsigned GET", func(t *testing.T) {
		t.Parallel()
		recorder := &testutils.FailureRecorder{TB: t}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/market/ticker", strings.NewReader("{}"))
		pinRequest(recorder, http.MethodGet, "/market/ticker", "", "", nil)(httptest.NewRecorder(), r)
		require.Len(t, recorder.Failures, 1, "pinRequest must fail the body alone")
		assert.Contains(t, recorder.Failures[0], "request body should be empty", "pinRequest should name the body")
	})
}

// newPinExchange returns an exchange whose mock server checks each request with pinRequest. chargeDocumentedLimit
// checks the limit the request draws on.
func newPinExchange(tb testing.TB, method, path, query, body string, data any) *Exchange {
	tb.Helper()
	ex := newMockExchange(tb, expectRequest(tb, pinRequest(tb, method, path, query, body, data)))
	chargeDocumentedLimit(tb, ex, method+" /api/v5"+path)
	return ex
}

func TestNewPinExchange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		symbol   string
		failures int
	}{
		{name: "accepts the request it pins", symbol: "BTC-USDT"},
		{name: "fails another request", symbol: "ETH-USDT", failures: 1},
		{name: "fails when no request arrives to draw on its limit", failures: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorder := new(testutils.FailureRecorder)
			t.Run("request", func(t *testing.T) {
				recorder.TB = t
				var wg sync.WaitGroup
				wg.Go(func() { // a goroutine of its own, as FailureRecorder asks for a helper which uses require
					ex := newPinExchange(recorder, http.MethodGet, "/market/block-ticker", "instId=BTC-USDT", "", []map[string]string{{"instId": "BTC-USDT"}})
					if tc.symbol != "" {
						_, err := ex.GetBlockTicker(t.Context(), tc.symbol)
						assert.NoError(t, err, "GetBlockTicker should not error")
					}
				})
				wg.Wait()
			})
			assert.Lenf(t, recorder.Failures, tc.failures, "newPinExchange should report %d failures", tc.failures)
		})
	}
}

// newRequestPinExchange returns a newPinExchange for a POST to path carrying the JSON body want
func newRequestPinExchange(t *testing.T, path, want string, data any) *Exchange {
	t.Helper()
	return newPinExchange(t, http.MethodPost, path, "", want, data)
}

// newQueryPinExchange returns a newPinExchange for a GET to path carrying the query want
func newQueryPinExchange(t *testing.T, path string, want url.Values, data any) *Exchange {
	t.Helper()
	return newPinExchange(t, http.MethodGet, path, want.Encode(), "", data)
}

// newEntryCountExchange returns a mock exchange which asserts that each request it receives carries count entries in
// the array under the body's key, and answers with data
func newEntryCountExchange(t *testing.T, key string, count int, data any) *Exchange {
	t.Helper()
	return newMockExchange(t, expectRequest(t, func(w http.ResponseWriter, r *http.Request) {
		var sent map[string]json.RawMessage
		if assert.NoError(t, json.NewDecoder(r.Body).Decode(&sent), "the request body should decode") {
			var entries []json.RawMessage
			if assert.NoErrorf(t, json.Unmarshal(sent[key], &entries), "the request body's %s should be an array", key) {
				assert.Lenf(t, entries, count, "the request should carry every entry under %s", key)
			}
		}
		writeOKXData(t, w, data)
	}))
}

// tradingBotAlgoIDData is a reply row carrying only an algo ID, enough for any trading bot response to decode
var tradingBotAlgoIDData = []map[string]string{{"algoId": "1"}}

// newMockWebsocketExchange returns an exchange whose authenticated websocket is
// available to the wrapper, its order connections logged in with the
// exchange's own credentials, with every REST endpoint pointed at the same test
// server and mainPair's instrument code cached. rest answers REST requests, and
// wsReply returns the code and data of OKX's reply to each websocket operation
// other than a login, which the mock accepts.
func newMockWebsocketExchange(t *testing.T, rest http.HandlerFunc, wsReply func(op string, args json.RawMessage) (code string, data any)) *Exchange {
	t.Helper()
	limitedRest := limitMockRequests(t, rest)
	patient := testexch.MockWebsocketInstance[patientExchange](t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" {
			limitedRest.ServeHTTP(w, r)
			return
		}
		mockws.WsMockUpgrader(t, w, r, func(_ testing.TB, msg []byte, c *gws.Conn) error {
			if string(msg) == "ping" {
				return nil
			}
			var req struct {
				ID        string          `json:"id"`
				Operation string          `json:"op"`
				Arguments json.RawMessage `json:"args"`
			}
			if err := json.Unmarshal(msg, &req); err != nil {
				return err
			}
			switch req.Operation {
			case operationLogin:
				return c.WriteMessage(gws.TextMessage, []byte(`{"event":"login","code":"0","msg":"","connId":"mock"}`))
			case operationSubscribe, operationUnsubscribe:
				var args []json.RawMessage
				if err := json.Unmarshal(req.Arguments, &args); err != nil {
					return err
				}
				for _, arg := range args {
					ack, err := json.Marshal(map[string]any{"id": req.ID, "event": req.Operation, "arg": arg, "connId": "mock"})
					if err != nil {
						return err
					}
					if err := c.WriteMessage(gws.TextMessage, ack); err != nil {
						return err
					}
				}
				return nil
			}
			code, data := wsReply(req.Operation, req.Arguments)
			reply, err := json.Marshal(map[string]any{"id": req.ID, "op": req.Operation, "code": code, "msg": "", "data": data})
			if err != nil {
				return err
			}
			return c.WriteMessage(gws.TextMessage, reply)
		})
	}))
	e := &patient.Exchange
	mockURL, err := e.API.Endpoints.GetURL(exchange.RestSpot)
	require.NoError(t, err, "GetURL must not error for RestSpot")
	for k := range e.API.Endpoints.GetURLMap() {
		require.NoErrorf(t, e.API.Endpoints.SetRunningURL(k, mockURL+"/"), "SetRunningURL must not error for %s", k)
	}
	e.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.True(t, e.Websocket.CanUseAuthenticatedWebsocketForWrapper(), "the mock websocket must be available to the wrapper")
	e.instrumentIDCodeMap = map[string]uint64{mainPair.String(): 12345}
	require.NoError(t, e.DisableRateLimiter(), "DisableRateLimiter must not error")
	loginMockWebsocket(t, e)
	return e
}

// loginMockWebsocket logs a mock websocket exchange's private and business connections in with its own credentials,
// as OKX acts for the account a connection logged in as
func loginMockWebsocket(t *testing.T, e *Exchange) {
	t.Helper()
	for _, connection := range []string{privateConnection, businessLoginConnection} {
		conn, err := e.Websocket.GetConnection(connection)
		require.NoErrorf(t, err, "the %s connection must be available", connection)
		require.NoErrorf(t, e.wsAuthenticateConnection(t.Context(), conn), "the %s connection must log in", connection)
	}
}
