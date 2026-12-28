package deribit

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestAPIErrorError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  *APIError
		exp  string
	}{
		{name: "without details", err: &APIError{Code: 11094, Message: "internal_server_error"}, exp: "code 11094: internal_server_error"},
		{name: "with details", err: &APIError{Code: -32602, Message: "Invalid params", Data: json.RawMessage(`{"reason":"invalid index","param":"index_name"}`)}, exp: `code -32602: Invalid params {"reason":"invalid index","param":"index_name"}`},
		{name: "null details", err: &APIError{Code: 10028, Message: "too_many_requests", Data: json.RawMessage(`null`)}, exp: "code 10028: too_many_requests"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.err.Error(), "Error should return the code and message, and any details")
		})
	}
}

func TestOrderPriceUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input string
		exp   OrderPrice
	}{
		{input: `85000.5`, exp: OrderPrice{Value: 85000.5}},
		{input: `"85000.5"`, exp: OrderPrice{Value: 85000.5}},
		{input: `"market_price"`, exp: OrderPrice{Market: true}},
		{input: `null`, exp: OrderPrice{Value: 1, Market: true}},
	} {
		t.Run(subtestName(tc.input), func(t *testing.T) {
			t.Parallel()
			price := OrderPrice{Value: 1, Market: true}
			require.NoErrorf(t, json.Unmarshal([]byte(tc.input), &price), "Unmarshal must not error for %s", tc.input)
			assert.Equalf(t, tc.exp, price, "UnmarshalJSON should replace the price held before with %s, or keep it for null", tc.input)
		})
	}
	for _, input := range []string{`"limit"`, `true`, `{}`} {
		t.Run(subtestName(input), func(t *testing.T) {
			t.Parallel()
			var price OrderPrice
			assert.ErrorIsf(t, json.Unmarshal([]byte(input), &price), errInvalidOrderPrice, "UnmarshalJSON should reject %s", input)
		})
	}
	t.Run("a string cut short", func(t *testing.T) {
		t.Parallel()
		var price OrderPrice
		assert.ErrorIs(t, price.UnmarshalJSON([]byte(`"85000`)), errInvalidOrderPrice, "UnmarshalJSON should reject a string cut short")
	})
}

func TestObscuredUserIDUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input string
		exp   ObscuredUserID
	}{
		{input: `"***009"`, exp: "***009"},
		{input: `57874`, exp: "57874"},
		{input: `null`, exp: "***001"},
	} {
		t.Run(subtestName(tc.input), func(t *testing.T) {
			t.Parallel()
			userID := ObscuredUserID("***001")
			require.NoErrorf(t, json.Unmarshal([]byte(tc.input), &userID), "Unmarshal must not error for %s", tc.input)
			assert.Equalf(t, tc.exp, userID, "UnmarshalJSON should replace the user ID held before with %s, or keep it for null", tc.input)
		})
	}
	for _, input := range []string{`-1`, `1.5`, `true`, `{}`} {
		t.Run(subtestName(input), func(t *testing.T) {
			t.Parallel()
			var userID ObscuredUserID
			assert.ErrorIsf(t, json.Unmarshal([]byte(input), &userID), errInvalidObscuredUserID, "UnmarshalJSON should reject %s", input)
		})
	}
	t.Run("a string cut short", func(t *testing.T) {
		t.Parallel()
		var userID ObscuredUserID
		assert.ErrorIs(t, userID.UnmarshalJSON([]byte(`"***009`)), errInvalidObscuredUserID, "UnmarshalJSON should reject a string cut short")
	})
}

func TestTradeAllocationObscuredUserID(t *testing.T) {
	t.Parallel()
	var allocations []TradeAllocation
	require.NoError(t, json.Unmarshal([]byte(`[{"user_id":"***009","amount":10000,"client_info":{"client_id":1,"client_link_id":2,"name":"Client"}},{"user_id":57874,"amount":5000,"fee":0.0001}]`), &allocations), "Unmarshal must not error")
	exp := []TradeAllocation{
		{UserID: "***009", Amount: 10000, ClientInfo: &TradeAllocationClientInfo{ClientID: 1, ClientLinkID: 2, Name: "Client"}},
		{UserID: "57874", Amount: 5000, Fee: 0.0001},
	}
	assert.Equal(t, exp, allocations, "Unmarshal should decode a broker's obscured user ID and a plain user ID")
}

func TestUnmarshalTuple(t *testing.T) { //nolint:tparallel // Its wrong-length tuples decode serially into the targets decoded before them
	t.Parallel()
	var timestamp types.Time
	var price float64
	require.NoError(t, unmarshalTuple([]byte(`[1573228800000,8751.7138636]`), &timestamp, &price), "unmarshalTuple must not error")
	assert.Equal(t, marketDataMilli(1573228800000), timestamp, "unmarshalTuple should decode the first element into the first target")
	assert.Equal(t, 8751.7138636, price, "unmarshalTuple should decode the second element into the second target")

	for _, null := range []string{"null", " null "} {
		t.Run(subtestName(null), func(t *testing.T) {
			require.NoErrorf(t, unmarshalTuple([]byte(null), &timestamp, &price), "unmarshalTuple must not error for %q", null)
			assert.Equalf(t, marketDataMilli(1573228800000), timestamp, "unmarshalTuple should leave the first target unchanged for %q", null)
			assert.Equalf(t, 8751.7138636, price, "unmarshalTuple should leave the second target unchanged for %q", null)
		})
	}

	// The cases decode in order into the targets the tuples above filled, so a decoder that keeps what they held fails
	for _, input := range []string{`[1573228800000]`, `[1573228800000,8751.7138636,1]`} {
		t.Run(subtestName(input), func(t *testing.T) {
			assert.ErrorIsf(t, unmarshalTuple([]byte(input), &timestamp, &price), errInvalidTuple, "unmarshalTuple should reject %s", input)
		})
	}
	assert.ErrorIs(t, unmarshalTuple([]byte(`{}`), &timestamp, &price), errInvalidTuple, "unmarshalTuple should reject an object")
	assert.ErrorIs(t, unmarshalTuple([]byte(`[1573228800000,"price"]`), &timestamp, &price), errInvalidTuple, "unmarshalTuple should reject an element its target cannot hold")
}
