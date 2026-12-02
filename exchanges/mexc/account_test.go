package mexc

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestGetKYCStatus(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetKYCStatus(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetUID(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		testDocumentedEndpoint(t, &documentedEndpoint{
			method: http.MethodGet,
			path:   "/api/v3/uid",
			body:   `{"uid":"209302839"}`,
			call: func(ctx context.Context, t *testing.T, e *Exchange) {
				t.Helper()
				uid, err := e.GetUID(ctx)
				require.NoError(t, err, "GetUID must not error")
				assert.Equal(t, "209302839", uid, "GetUID should return the uid")
			},
			live: func(ctx context.Context, t *testing.T) {
				t.Helper()
				sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
				uid, err := e.GetUID(ctx)
				require.NoError(t, err, "GetUID must not error")
				assert.NotEmpty(t, uid, "GetUID should return the uid")
			},
		})
	})
}

func TestGetAPIKeyInfo(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		testDocumentedEndpoint(t, &documentedEndpoint{
			method: http.MethodGet,
			path:   "/api/v3/apiKeyInfo",
			query:  url.Values{"accessKey": {"mx0npKfh57kEEVmyLa"}},
			body: `{"note":"note2","accessKey":"mx0npKfh57kEEVmyLa","createTime":"2026-09-14T18:53:36.000+00:00",` +
				`"permissions":"CONTRACT_ACCOUNT_READ,CONTRACT_DEAL_READ,SPOT_ACCOUNT_READ,SPOT_DEAL_WRITE,SPOT_DEAL_READ",` +
				`"remainingValidity":82,"ipWhiteList":"","status":"VALID"}`,
			call: func(ctx context.Context, t *testing.T, e *Exchange) {
				t.Helper()
				info, err := e.GetAPIKeyInfo(ctx, "mx0npKfh57kEEVmyLa")
				require.NoError(t, err, "GetAPIKeyInfo must not error")
				assert.Equal(t, "mx0npKfh57kEEVmyLa", info.AccessKey, "AccessKey should be decoded from accessKey")
				assert.Equal(t, "VALID", info.Status, "Status should be decoded")
				assert.Equal(t, "CONTRACT_ACCOUNT_READ,CONTRACT_DEAL_READ,SPOT_ACCOUNT_READ,SPOT_DEAL_WRITE,SPOT_DEAL_READ", info.Permissions, "Permissions should be decoded")
				assert.Empty(t, info.IPWhiteList, "an empty IP whitelist should decode as empty")
				assert.Equal(t, 82.0, info.RemainingValidity.Float64(), "RemainingValidity should be decoded")
				assert.Equal(t, time.Date(2026, 9, 14, 18, 53, 36, 0, time.UTC), info.CreateTime.UTC(), "CreateTime should be decoded from the ISO 8601 timestamp")
			},
			live: func(ctx context.Context, t *testing.T) {
				t.Helper()
				sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
				creds, err := e.GetCredentials(ctx)
				require.NoError(t, err, "GetCredentials must not error")
				info, err := e.GetAPIKeyInfo(ctx, creds.Key)
				require.NoError(t, err, "GetAPIKeyInfo must not error")
				assert.Equal(t, creds.Key, info.AccessKey, "AccessKey should be the key asked about")
				assert.NotEmpty(t, info.Status, "Status should be decoded")
				assert.NotEmpty(t, info.Permissions, "Permissions should be decoded")
				assert.False(t, info.CreateTime.IsZero(), "CreateTime should be decoded")
			},
		})
	})

	t.Run("missing access key is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.GetAPIKeyInfo(t.Context(), "")
		assert.ErrorIs(t, err, errAccessKeyRequired, "GetAPIKeyInfo should require an access key")
	})
}

func TestAPIKeyInfoUnmarshalJSON(t *testing.T) {
	t.Parallel()
	// Decodes the key creation time in either form it is published in: an RFC 3339 timestamp with milliseconds and
	// an offset, or epoch milliseconds.
	t.Run("create time", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, raw string
			expected  time.Time
		}{
			{"rfc3339", `"2026-09-14T18:53:36.000+00:00"`, time.Date(2026, 9, 14, 18, 53, 36, 0, time.UTC)},
			{"rfc3339 with offset", `"2026-09-15T02:53:36.250+08:00"`, time.Date(2026, 9, 14, 18, 53, 36, 250e6, time.UTC)},
			{"epoch milliseconds string", `"1758043350000"`, time.UnixMilli(1758043350000).UTC()},
			{"epoch milliseconds number", `1758043350000`, time.UnixMilli(1758043350000).UTC()},
			{"absent", `null`, time.Time{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var info APIKeyInfo
				require.NoError(t, json.Unmarshal([]byte(`{"accessKey":"k","status":"VALID","createTime":`+tc.raw+`}`), &info), "Unmarshal must not error")
				assert.Truef(t, tc.expected.Equal(info.CreateTime), "CreateTime should be %v, got %v", tc.expected, info.CreateTime)
				assert.Equal(t, "k", info.AccessKey, "the other fields should still be decoded")
				assert.Equal(t, "VALID", info.Status, "the other fields should still be decoded")
			})
		}
		var info APIKeyInfo
		assert.Error(t, json.Unmarshal([]byte(`{"createTime":"yesterday"}`), &info), "an unreadable creation time should be reported")
	})

	// Decodes the remaining validity of a key that never expires, which the venue documents as -999, whether it is
	// sent as a number or as a string.
	t.Run("permanent key", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{`-999`, `"-999"`} {
			var info APIKeyInfo
			require.NoErrorf(t, json.Unmarshal([]byte(`{"accessKey":"k","status":"VALID","remainingValidity":`+raw+`}`), &info), "Unmarshal must not error for %s", raw)
			assert.Equalf(t, -999.0, info.RemainingValidity.Float64(), "a permanent key's remaining validity should decode as -999 from %s", raw)
		}
	})
}

func TestSetAPIKeyInfo(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		testDocumentedEndpoint(t, &documentedEndpoint{
			method: http.MethodPost,
			path:   "/api/v3/apiKeyInfo",
			query:  url.Values{"apiKey": {"mx0npKfh57kEEVmyLa"}, "ipWhiteList": {"1.1.1.1,2.2.2.2"}, "note": {"note2"}},
			body:   `{"note":"note2","apikey":"mx0npKfh57kEEVmyLa","ipWhiteList":"1.1.1.1,2.2.2.2"}`,
			call: func(ctx context.Context, t *testing.T, e *Exchange) {
				t.Helper()
				info, err := e.SetAPIKeyInfo(ctx, "mx0npKfh57kEEVmyLa", []string{"1.1.1.1", "2.2.2.2"}, "note2")
				require.NoError(t, err, "SetAPIKeyInfo must not error")
				assert.Equal(t, "1.1.1.1,2.2.2.2", info.IPWhiteList, "IPWhiteList should be decoded")
				assert.Equal(t, "mx0npKfh57kEEVmyLa", info.AccessKey, "AccessKey should be decoded from apikey")
			},
		})
	})

	t.Run("missing parameters are refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.SetAPIKeyInfo(t.Context(), "", []string{"1.1.1.1"}, "")
		assert.ErrorIs(t, err, errAPIKeyMissing, "SetAPIKeyInfo should require an API key")
		_, err = e.SetAPIKeyInfo(t.Context(), "k", nil, "")
		assert.ErrorIs(t, err, errIPWhiteListRequired, "SetAPIKeyInfo should require an IP address")
		_, err = e.SetAPIKeyInfo(t.Context(), "k", make([]string, 21), "")
		assert.ErrorIs(t, err, errTooManyIPAddresses, "SetAPIKeyInfo should refuse more than 20 IP addresses")
	})
}

func TestUseAPIDefaultSymbols(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.UseAPIDefaultSymbols(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAccountInformation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAccountInformation(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestEnableMXDeduct(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.EnableMXDeduct(t.Context(), true)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMXDeductStatus(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetMXDeductStatus(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSymbolTradingFee(t *testing.T) {
	t.Parallel()
	_, err := e.GetSymbolTradingFee(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetSymbolTradingFee(t.Context(), spotTradablePair)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCreateSelfTradePreventionGroup(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		testDocumentedEndpoint(t, &documentedEndpoint{
			method: http.MethodPost,
			path:   "/api/v3/strategy/group",
			query:  url.Values{"tradeGroupName": {"tradeGroupOne"}},
			body:   `{"data":{"tradeGroupName":"tradeGroupOne","tradeGroupId":91,"createTime":1758043350000,"updateTime":1758043350000},"code":200,"msg":"success","timestamp":1758043350233}`,
			call: func(ctx context.Context, t *testing.T, e *Exchange) {
				t.Helper()
				group, err := e.CreateSelfTradePreventionGroup(ctx, "tradeGroupOne")
				require.NoError(t, err, "CreateSelfTradePreventionGroup must not error")
				assert.Equal(t, int64(91), group.TradeGroupID.Int64(), "TradeGroupID should be decoded")
			},
		})
	})

	t.Run("missing name is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.CreateSelfTradePreventionGroup(t.Context(), "")
		assert.ErrorIs(t, err, errSelfTradePreventionGroupNameRequired, "CreateSelfTradePreventionGroup should require a name")
	})
}

func TestGetSelfTradePreventionGroup(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		testDocumentedEndpoint(t, &documentedEndpoint{
			method: http.MethodGet,
			path:   "/api/v3/strategy/group",
			query:  url.Values{"tradeGroupName": {"tradeGroupOne"}},
			body:   `{"data":[{"tradeGroupName":"tradeGroupOne","tradeGroupId":"91","tradeGroupUid":"1,2","createTime":1758043350000,"updateTime":1758043350000}],"code":200,"msg":"success","timestamp":1758044090972}`,
			call: func(ctx context.Context, t *testing.T, e *Exchange) {
				t.Helper()
				groups, err := e.GetSelfTradePreventionGroup(ctx, "tradeGroupOne")
				require.NoError(t, err, "GetSelfTradePreventionGroup must not error")
				require.Len(t, groups, 1, "the group must be decoded")
				assert.Equal(t, int64(91), groups[0].TradeGroupID.Int64(), "a quoted TradeGroupID should be decoded")
				assert.Equal(t, "1,2", groups[0].TradeGroupUID, "TradeGroupUID should be decoded")
			},
		})
	})

	t.Run("missing name is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.GetSelfTradePreventionGroup(t.Context(), "")
		assert.ErrorIs(t, err, errSelfTradePreventionGroupNameRequired, "GetSelfTradePreventionGroup should require a name")
	})
}

func TestDeleteSelfTradePreventionGroup(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		testDocumentedEndpoint(t, &documentedEndpoint{
			method: http.MethodDelete,
			path:   "/api/v3/strategy/group",
			query:  url.Values{"tradeGroupId": {"91"}},
			body:   `{"data":true,"code":200,"msg":"success","timestamp":1758044399749}`,
			call: func(ctx context.Context, t *testing.T, e *Exchange) {
				t.Helper()
				deleted, err := e.DeleteSelfTradePreventionGroup(ctx, "91")
				require.NoError(t, err, "DeleteSelfTradePreventionGroup must not error")
				assert.True(t, deleted, "DeleteSelfTradePreventionGroup should report the deletion")
			},
		})
	})

	t.Run("missing group ID is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.DeleteSelfTradePreventionGroup(t.Context(), "")
		assert.ErrorIs(t, err, errSelfTradePreventionGroupIDRequired, "DeleteSelfTradePreventionGroup should require a group id")
	})
}

func TestAddSelfTradePreventionGroupUIDs(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		testDocumentedEndpoint(t, &documentedEndpoint{
			method: http.MethodPost,
			path:   "/api/v3/strategy/group/uid",
			query:  url.Values{"tradeGroupId": {"92"}, "uid": {"49910594,49910595"}},
			body:   `{"data":{"tradeGroupName":"1","tradeGroupId":92,"tradeGroupUid":"49910594,49910595","createTime":1758044671000,"updateTime":1758044777000},"code":200,"msg":"success","timestamp":1758044777023}`,
			call: func(ctx context.Context, t *testing.T, e *Exchange) {
				t.Helper()
				group, err := e.AddSelfTradePreventionGroupUIDs(ctx, "92", []string{"49910594", "49910595"})
				require.NoError(t, err, "AddSelfTradePreventionGroupUIDs must not error")
				assert.Equal(t, "49910594,49910595", group.TradeGroupUID, "TradeGroupUID should be decoded")
			},
		})
	})

	t.Run("missing group ID is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.AddSelfTradePreventionGroupUIDs(t.Context(), "", []string{"1"})
		assert.ErrorIs(t, err, errSelfTradePreventionGroupIDRequired, "AddSelfTradePreventionGroupUIDs should require a group id")
	})
}

func TestDeleteSelfTradePreventionGroupUIDs(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		testDocumentedEndpoint(t, &documentedEndpoint{
			method: http.MethodDelete,
			path:   "/api/v3/strategy/group/uid",
			query:  url.Values{"tradeGroupId": {"92"}, "uid": {"49910594"}},
			body:   `{"data":true,"code":200,"msg":"success","timestamp":1758045403352}`,
			call: func(ctx context.Context, t *testing.T, e *Exchange) {
				t.Helper()
				deleted, err := e.DeleteSelfTradePreventionGroupUIDs(ctx, "92", []string{"49910594"})
				require.NoError(t, err, "DeleteSelfTradePreventionGroupUIDs must not error")
				assert.True(t, deleted, "DeleteSelfTradePreventionGroupUIDs should report the removal")
			},
		})
	})

	t.Run("missing UID is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.DeleteSelfTradePreventionGroupUIDs(t.Context(), "1", nil)
		assert.ErrorIs(t, err, errUIDRequired, "DeleteSelfTradePreventionGroupUIDs should require a uid")
	})
}
