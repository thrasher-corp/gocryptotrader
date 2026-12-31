package mexc

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// The replies below are the venue's documented examples, as no credentials were available to record live ones. Some
// values are changed from the examples' zeros, empty strings and nulls, so that more fields' decoding is checked

func TestGetKYCStatus(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, spotHandler(t, spotRoute{method: http.MethodGet, path: "kyc/status", reply: `{"status":"1"}`}), liveReadOnly)
	result, err := ex.GetKYCStatus(t.Context())
	require.NoError(t, err, "GetKYCStatus must not error")
	if !mockTests {
		require.NotNil(t, result, "GetKYCStatus must return the status")
		assert.Contains(t, []string{"1", "2", "3", "4"}, result.Status, "the status should be one MEXC documents: unverified, primary, advanced or institutional")
		return
	}
	assert.Equal(t, &KYCStatusInfo{Status: "1"}, result, "GetKYCStatus should decode the status")
}

func TestGetUID(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, spotHandler(t, spotRoute{method: http.MethodGet, path: "uid", reply: `{"uid":"209302839"}`}), liveReadOnly)
	uid, err := ex.GetUID(t.Context())
	require.NoError(t, err, "GetUID must not error")
	if !mockTests {
		n, err := strconv.ParseUint(uid, 10, 64)
		require.NoError(t, err, "the uid must be a number")
		assert.Positive(t, n, "the uid should be positive")
		return
	}
	assert.Equal(t, "209302839", uid, "GetUID should return the uid")
}

func TestGetAPIKeyInfo(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		creds, err := ex.GetCredentials(t.Context())
		require.NoError(t, err, "GetCredentials must not error")
		info, err := ex.GetAPIKeyInfo(t.Context(), creds.Key)
		require.NoError(t, err, "GetAPIKeyInfo must not error")
		require.NotNil(t, info, "GetAPIKeyInfo must return the key's details")
		assert.True(t, creds.Key == info.AccessKey, "the details should be of the key asked about") //nolint:testifylint // assert.Equal would print the key, a credential, on failure
		// The key signed the request, so it is valid and holds the permission the endpoint requires
		assert.Equal(t, "VALID", info.Status, "the key in use should be valid")
		assert.Contains(t, strings.Split(info.Permissions, ","), "SPOT_ACCOUNT_READ", "the key should hold the permission the endpoint requires")
		assert.True(t, info.RemainingValidity == -999 || info.RemainingValidity > 0, "the key in use should be permanent or have days left")
		assert.WithinRange(t, info.CreateTime, time.Date(2018, 1, 1, 0, 0, 0, 0, time.UTC), time.Now(), "the key should be created before the call")
	})

	t.Run("missing access key is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.GetAPIKeyInfo(t.Context(), "")
		assert.ErrorIs(t, err, errAccessKeyRequired, "GetAPIKeyInfo should require an access key")
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "apiKeyInfo",
		params: url.Values{"accessKey": {"mx0vgxxxxxxxvwe9Pq"}},
		reply: `{"note":"P2P","accessKey":"mx0vgxxxxxxxvwe9Pq","createTime":"2026-08-31T02:22:18.000+00:00",` +
			`"permissions":"CONTRACT_ACCOUNT_READ,CONTRACT_DEAL_WRITE,SPOT_TRANSFER_READ,SPOT_WITHDRAW_WRITE,SPOT_WITHDRAW_READ,` +
			`SPOT_DEAL_WRITE,CONTRACT_DEAL_READ,SPOT_TRANSFER_WRITE,SPOT_ACCOUNT_WRITE,SPOT_DEAL_READ,SPOT_ACCOUNT_READ",` +
			`"remainingValidity":66,"ipWhiteList":"162.133.62.1","status":"VALID"}`,
	}), liveUnavailable)
	result, err := ex.GetAPIKeyInfo(t.Context(), "mx0vgxxxxxxxvwe9Pq")
	require.NoError(t, err, "GetAPIKeyInfo must not error")
	// Parsed as the reply's offset is, since a time's location takes part in the comparison
	createTime, err := time.Parse(time.RFC3339, "2026-08-31T02:22:18.000+00:00")
	require.NoError(t, err, "the documented creation time must parse")
	exp := &APIKeyInfo{
		Note:      "P2P",
		AccessKey: "mx0vgxxxxxxxvwe9Pq",
		Status:    "VALID",
		Permissions: "CONTRACT_ACCOUNT_READ,CONTRACT_DEAL_WRITE,SPOT_TRANSFER_READ,SPOT_WITHDRAW_WRITE,SPOT_WITHDRAW_READ," +
			"SPOT_DEAL_WRITE,CONTRACT_DEAL_READ,SPOT_TRANSFER_WRITE,SPOT_ACCOUNT_WRITE,SPOT_DEAL_READ,SPOT_ACCOUNT_READ",
		IPWhiteList:       "162.133.62.1",
		CreateTime:        createTime,
		RemainingValidity: 66,
	}
	assert.Equal(t, exp, result, "GetAPIKeyInfo should decode every field")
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
		t.Run("unreadable", func(t *testing.T) {
			t.Parallel()
			var info APIKeyInfo
			err := json.Unmarshal([]byte(`{"createTime":"yesterday"}`), &info)
			assert.ErrorIs(t, err, strconv.ErrSyntax, "an unreadable creation time should be refused")
			assert.ErrorContains(t, err, "createTime", "the refusal should name the creation time")
		})
		t.Run("incomplete timestamp", func(t *testing.T) {
			t.Parallel()
			err := json.Unmarshal([]byte(`{"createTime":"2026-09-14T18:53"}`), new(APIKeyInfo))
			var parseErr *time.ParseError
			assert.ErrorAs(t, err, &parseErr, "an incomplete timestamp should be refused")
			assert.ErrorContains(t, err, "createTime", "the refusal should name the creation time")
		})
	})

	// Decodes the remaining validity of a key that never expires, which the venue documents as -999, whether it is
	// sent as a number or as a string.
	t.Run("permanent key", func(t *testing.T) {
		t.Parallel()
		for name, raw := range map[string]string{"number": `-999`, "string": `"-999"`} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var info APIKeyInfo
				require.NoErrorf(t, json.Unmarshal([]byte(`{"accessKey":"k","status":"VALID","remainingValidity":`+raw+`}`), &info), "Unmarshal must not error for %s", raw)
				assert.Equalf(t, APIKeyInfo{AccessKey: "k", Status: "VALID", RemainingValidity: -999}, info, "a permanent key should decode with a remaining validity of -999 from %s", raw)
			})
		}
	})
}

func TestSetAPIKeyInfo(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		sharedtestvalues.SkipTestIfCredentialsUnset(t, ex, canManipulateAPIEndpoints)
		creds, err := ex.GetCredentials(t.Context())
		require.NoError(t, err, "GetCredentials must not error")
		current, err := ex.GetAPIKeyInfo(t.Context(), creds.Key)
		require.NoError(t, err, "GetAPIKeyInfo must not error")
		require.NotNil(t, current, "GetAPIKeyInfo must return the key's details")
		if current.IPWhiteList == "" {
			t.Skip("the key links no IP address, and linking one would refuse its requests from any other")
		}
		// The whitelist and note just read, so the key is left as it was
		result, err := ex.SetAPIKeyInfo(t.Context(), creds.Key, strings.Split(current.IPWhiteList, ","), current.Note)
		require.NoError(t, err, "SetAPIKeyInfo must not error")
		require.NotNil(t, result, "SetAPIKeyInfo must return the key's details")
		assert.True(t, creds.Key == result.AccessKey, "the key changed should be the one asked for") //nolint:testifylint // assert.Equal would print the key, a credential, on failure
		assert.Equal(t, current.IPWhiteList, result.IPWhiteList, "the key should link the addresses sent")
		assert.Equal(t, current.Note, result.Note, "the key should keep the note sent")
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

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		twenty := make([]string, 20)
		for i := range twenty {
			twenty[i] = "10.0.0." + strconv.Itoa(i+1)
		}
		for _, tc := range []struct {
			name string
			ips  []string
			note string
			want url.Values
		}{
			{
				name: "several addresses and a note",
				ips:  []string{"1.1.1.1", "2.2.2.2"},
				note: "note2",
				want: url.Values{"apiKey": {"mx0npKfh57kEEVmyLa"}, "ipWhiteList": {"1.1.1.1,2.2.2.2"}, "note": {"note2"}},
			},
			{
				name: "no note",
				ips:  []string{"1.1.1.1"},
				want: url.Values{"apiKey": {"mx0npKfh57kEEVmyLa"}, "ipWhiteList": {"1.1.1.1"}},
			},
			{
				name: "the 20 addresses MEXC links at most",
				ips:  twenty,
				want: url.Values{"apiKey": {"mx0npKfh57kEEVmyLa"}, "ipWhiteList": {strings.Join(twenty, ",")}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.SetAPIKeyInfo(t.Context(), "mx0npKfh57kEEVmyLa", tc.ips, tc.note)
					return err
				}, http.MethodPost, "/api/v3/apiKeyInfo", tc.want)
			})
		}
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "apiKeyInfo",
		params: url.Values{"apiKey": {"mx0npKfh57kEEVmyLa"}, "ipWhiteList": {"162.133.62.1"}, "note": {"note2"}},
		reply:  `{"note":"note2","apikey":"mx0npKfh57kEEVmyLa","ipWhiteList":"162.133.62.1"}`,
	}), liveUnavailable)
	result, err := ex.SetAPIKeyInfo(t.Context(), "mx0npKfh57kEEVmyLa", []string{"162.133.62.1"}, "note2")
	require.NoError(t, err, "SetAPIKeyInfo must not error")
	exp := &APIKeyInfo{Note: "note2", AccessKey: "mx0npKfh57kEEVmyLa", IPWhiteList: "162.133.62.1"}
	assert.Equal(t, exp, result, "SetAPIKeyInfo should decode the key from apikey and every other field")
}

func TestUseAPIDefaultSymbols(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "selfSymbols",
		reply:  `{"code":200,"data":["GENE1USDT","SNTUSDT","SQUAWKUSDT","HEGICUSDT","GUMUSDT"],"msg":null}`,
	}), liveReadOnly)
	result, err := ex.UseAPIDefaultSymbols(t.Context())
	require.NoError(t, err, "UseAPIDefaultSymbols must not error")
	if !mockTests {
		require.NotEmpty(t, result, "UseAPIDefaultSymbols must return the symbols the API trades")
		marketDataAssertSymbolNames(t, result)
		return
	}
	assert.Equal(t, []string{"GENE1USDT", "SNTUSDT", "SQUAWKUSDT", "HEGICUSDT", "GUMUSDT"}, result, "UseAPIDefaultSymbols should decode every symbol")
}

func TestGetAccountInformation(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "account",
		reply: `{"makerCommission":null,"takerCommission":null,"buyerCommission":null,"sellerCommission":null,"canTrade":true,` +
			`"canWithdraw":true,"canDeposit":true,"updateTime":1669109672280,"accountType":"SPOT","balances":[{"asset":"NBNTEST",` +
			`"free":"1111078","locked":"33","available":"1"},{"asset":"MAIN","free":"1020000","locked":"0","available":"102000"}],` +
			`"permissions":["SPOT"]}`,
	}), liveReadOnly)
	result, err := ex.GetAccountInformation(t.Context())
	require.NoError(t, err, "GetAccountInformation must not error")
	if !mockTests {
		require.NotNil(t, result, "GetAccountInformation must return the account")
		assert.Equal(t, "SPOT", result.AccountType, "the account should be the spot account")
		assert.Contains(t, result.Permissions, "SPOT", "the account should hold the spot permission")
		assert.False(t, result.UpdateTime.Time().After(time.Now()), "the account should be updated before the call")
		for _, balance := range result.Balances {
			assert.False(t, balance.Asset.IsEmpty(), "every balance should name its asset")
			assert.GreaterOrEqualf(t, balance.Free.Float64(), 0.0, "the free %s balance should not be negative", balance.Asset)
			assert.GreaterOrEqualf(t, balance.Locked.Float64(), 0.0, "the locked %s balance should not be negative", balance.Asset)
		}
		return
	}
	exp := &AccountDetail{
		CanTrade:    true,
		CanWithdraw: true,
		CanDeposit:  true,
		UpdateTime:  types.Time(time.UnixMilli(1669109672280)),
		AccountType: "SPOT",
		Permissions: []string{"SPOT"},
		Balances: []AccountBalanceInfo{
			{Asset: currency.NewCode("NBNTEST"), Free: 1111078, Locked: 33, Available: 1},
			{Asset: currency.NewCode("MAIN"), Free: 1020000, Available: 102000},
		},
	}
	assert.Equal(t, exp, result, "GetAccountInformation should decode every field")
}

func TestEnableMXDeduct(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		status, err := ex.GetMXDeductStatus(t.Context())
		require.NoError(t, err, "GetMXDeductStatus must not error")
		require.NotNil(t, status, "GetMXDeductStatus must return the setting")
		// The setting just read, so the account is left as it was
		before := time.Now()
		result, err := ex.EnableMXDeduct(t.Context(), status.Data.MXDeductEnable)
		require.NoError(t, err, "EnableMXDeduct must not error")
		require.NotNil(t, result, "EnableMXDeduct must return the setting")
		assert.Equal(t, status.Data.MXDeductEnable, result.Data.MXDeductEnable, "the setting should be the one sent")
		assert.Zero(t, result.Code, "the venue should answer code 0")
		assert.Equal(t, "success", result.Message, "the venue should answer success")
		assert.WithinRange(t, result.Timestamp.Time(), before.Add(-10*time.Second), time.Now().Add(10*time.Second), "the reply should be stamped at the time of the call")
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			enable bool
			want   string
		}{
			{name: "enable", enable: true, want: "true"},
			{name: "disable", enable: false, want: "false"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.EnableMXDeduct(t.Context(), tc.enable)
					return err
				}, http.MethodPost, "/api/v3/mxDeduct/enable", url.Values{"mxDeductEnable": {tc.want}})
			})
		}
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "mxDeduct/enable",
		params: url.Values{"mxDeductEnable": {"true"}},
		reply:  `{"data":{"mxDeductEnable":true},"code":0,"msg":"success","timestamp":1669109672280}`,
	}), liveUnavailable)
	result, err := ex.EnableMXDeduct(t.Context(), true)
	require.NoError(t, err, "EnableMXDeduct must not error")
	exp := &MXDeductResponse{Data: MXDeductStatus{MXDeductEnable: true}, Message: "success", Timestamp: types.Time(time.UnixMilli(1669109672280))}
	assert.Equal(t, exp, result, "EnableMXDeduct should decode every field")
}

func TestGetMXDeductStatus(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "mxDeduct/enable",
		reply:  `{"data":{"mxDeductEnable":true},"code":0,"msg":"success","timestamp":1669109672717}`,
	}), liveReadOnly)
	before := time.Now()
	result, err := ex.GetMXDeductStatus(t.Context())
	require.NoError(t, err, "GetMXDeductStatus must not error")
	if !mockTests {
		require.NotNil(t, result, "GetMXDeductStatus must return the setting")
		assert.Zero(t, result.Code, "the venue should answer code 0")
		assert.Equal(t, "success", result.Message, "the venue should answer success")
		assert.WithinRange(t, result.Timestamp.Time(), before.Add(-10*time.Second), time.Now().Add(10*time.Second), "the reply should be stamped at the time of the call")
		return
	}
	exp := &MXDeductResponse{Data: MXDeductStatus{MXDeductEnable: true}, Message: "success", Timestamp: types.Time(time.UnixMilli(1669109672717))}
	assert.Equal(t, exp, result, "GetMXDeductStatus should decode every field")
}

func TestGetSymbolTradingFee(t *testing.T) {
	t.Parallel()
	t.Run("empty pair is refused", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetSymbolTradingFee(t.Context(), currency.EMPTYPAIR)
		assert.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetSymbolTradingFee should require a symbol")
	})

	// The maker commission keeps the example's exponent form
	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "tradeFee",
		params: url.Values{"symbol": {"BTCUSDT"}},
		reply: `{"data":{"makerCommission":2E-4,"takerCommission":0.000500000000000000,"rpiMakerCommission":0.0001},"code":0,` +
			`"msg":"success","timestamp":1781149594924}`,
	}), liveReadOnly)
	before := time.Now()
	result, err := ex.GetSymbolTradingFee(t.Context(), spotTradablePair)
	require.NoError(t, err, "GetSymbolTradingFee must not error")
	if !mockTests {
		require.NotNil(t, result, "GetSymbolTradingFee must return the commission")
		assert.Zero(t, result.Code, "the venue should answer code 0")
		assert.Equal(t, "success", result.Message, "the venue should answer success")
		assert.WithinRange(t, result.Timestamp.Time(), before.Add(-10*time.Second), time.Now().Add(10*time.Second), "the reply should be stamped at the time of the call")
		assert.GreaterOrEqual(t, result.Data.TakerCommission, 0.0, "the taker commission should not be negative")
		assert.Less(t, result.Data.TakerCommission, 0.01, "the taker commission should be a plausible rate")
		assert.InDelta(t, 0.0, result.Data.MakerCommission, 0.01, "the maker commission, a rebate where negative, should be a plausible rate")
		return
	}
	exp := &SymbolCommissionFee{
		Data:      CommissionRate{MakerCommission: 0.0002, TakerCommission: 0.0005, RetailPriceImprovementMakerCommission: 0.0001},
		Message:   "success",
		Timestamp: types.Time(time.UnixMilli(1781149594924)),
	}
	assert.Equal(t, exp, result, "GetSymbolTradingFee should decode every field")
}

// accountLiveTradeGroup creates a self-trade prevention group of a made-up name for a live case, checks the venue
// created the group asked for, and deletes the group once the test ends
func accountLiveTradeGroup(t *testing.T, ex *Exchange) *SelfTradePreventionGroup {
	t.Helper()
	name := "gct" + strconv.FormatInt(time.Now().UnixNano(), 36)
	before := time.Now()
	group, err := ex.CreateSelfTradePreventionGroup(t.Context(), name)
	skipIfAccountCannot(t, err)
	require.NoError(t, err, "CreateSelfTradePreventionGroup must not error")
	require.NotNil(t, group, "CreateSelfTradePreventionGroup must return the group")
	require.Positive(t, group.TradeGroupID.Int64(), "the group created must be given an ID")
	ctx := context.WithoutCancel(t.Context())
	t.Cleanup(func() {
		_, err := ex.DeleteSelfTradePreventionGroup(ctx, group.TradeGroupID.String())
		assert.NoError(t, err, "DeleteSelfTradePreventionGroup should delete the group created")
	})
	assert.Equal(t, name, group.TradeGroupName, "the group should carry the name asked for")
	assert.WithinRange(t, group.CreateTime.Time(), before.Add(-10*time.Second), time.Now().Add(10*time.Second), "the group should be created at the time of the call")
	return group
}

func TestCreateSelfTradePreventionGroup(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		accountLiveTradeGroup(t, liveExchange(t, liveManipulatesOrders))
	})

	t.Run("missing name is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.CreateSelfTradePreventionGroup(t.Context(), "")
		assert.ErrorIs(t, err, errSelfTradePreventionGroupNameRequired, "CreateSelfTradePreventionGroup should require a name")
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "strategy/group",
		params: url.Values{"tradeGroupName": {"tradeGroupOne"}},
		reply: `{"data":{"tradeGroupName":"tradeGroupOne","tradeGroupId":91,"createTime":1758043350000,"updateTime":1758043350000},` +
			`"code":200,"msg":"success","timestamp":1758043350233}`,
	}), liveUnavailable)
	result, err := ex.CreateSelfTradePreventionGroup(t.Context(), "tradeGroupOne")
	require.NoError(t, err, "CreateSelfTradePreventionGroup must not error")
	exp := &SelfTradePreventionGroup{
		TradeGroupName: "tradeGroupOne",
		TradeGroupID:   91,
		CreateTime:     types.Time(time.UnixMilli(1758043350000)),
		UpdateTime:     types.Time(time.UnixMilli(1758043350000)),
	}
	assert.Equal(t, exp, result, "CreateSelfTradePreventionGroup should decode every field")
}

func TestGetSelfTradePreventionGroup(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		// No endpoint lists the account's groups, so the case reads back one it creates
		created := accountLiveTradeGroup(t, ex)
		result, err := ex.GetSelfTradePreventionGroup(t.Context(), created.TradeGroupName)
		require.NoError(t, err, "GetSelfTradePreventionGroup must not error")
		require.Len(t, result, 1, "the group created must be found by its name")
		require.NotNil(t, result[0], "the group must be returned")
		assert.Equal(t, created.TradeGroupName, result[0].TradeGroupName, "the group should carry the name asked for")
		assert.Equal(t, created.TradeGroupID, result[0].TradeGroupID, "the group should carry the ID it was created with")
		assert.Equal(t, created.CreateTime, result[0].CreateTime, "the group should carry the time it was created")
	})

	t.Run("missing name is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.GetSelfTradePreventionGroup(t.Context(), "")
		assert.ErrorIs(t, err, errSelfTradePreventionGroupNameRequired, "GetSelfTradePreventionGroup should require a name")
	})

	t.Run("the field table's quoted ID and uids", func(t *testing.T) {
		t.Parallel()
		// The field table documents tradeGroupId as a string and lists tradeGroupUid, which the example leaves out
		ex := testExchangeFor(t, spotHandler(t, spotRoute{
			method: http.MethodGet,
			path:   "strategy/group",
			params: url.Values{"tradeGroupName": {"tradeGroupOne"}},
			reply: `{"data":[{"tradeGroupName":"tradeGroupOne","tradeGroupId":"91","tradeGroupUid":"1,2","createTime":1758043350000,` +
				`"updateTime":1758043350000}],"code":200,"msg":"success","timestamp":1758044090972}`,
		}), liveUnavailable)
		result, err := ex.GetSelfTradePreventionGroup(t.Context(), "tradeGroupOne")
		require.NoError(t, err, "GetSelfTradePreventionGroup must not error")
		exp := []*SelfTradePreventionGroup{{
			TradeGroupName: "tradeGroupOne",
			TradeGroupID:   91,
			TradeGroupUID:  "1,2",
			CreateTime:     types.Time(time.UnixMilli(1758043350000)),
			UpdateTime:     types.Time(time.UnixMilli(1758043350000)),
		}}
		assert.Equal(t, exp, result, "GetSelfTradePreventionGroup should decode a quoted group ID and the group's uids")
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "strategy/group",
		params: url.Values{"tradeGroupName": {"tradeGroupNameOne"}},
		reply: `{"data":[{"tradeGroupName":"tradeGroupNameOne","tradeGroupId":91,"createTime":1758043350000,` +
			`"updateTime":1758043350000}],"code":200,"msg":"success","timestamp":1758044090972}`,
	}), liveUnavailable)
	result, err := ex.GetSelfTradePreventionGroup(t.Context(), "tradeGroupNameOne")
	require.NoError(t, err, "GetSelfTradePreventionGroup must not error")
	exp := []*SelfTradePreventionGroup{{
		TradeGroupName: "tradeGroupNameOne",
		TradeGroupID:   91,
		CreateTime:     types.Time(time.UnixMilli(1758043350000)),
		UpdateTime:     types.Time(time.UnixMilli(1758043350000)),
	}}
	assert.Equal(t, exp, result, "GetSelfTradePreventionGroup should decode every field")
}

func TestDeleteSelfTradePreventionGroup(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		group, err := ex.CreateSelfTradePreventionGroup(t.Context(), "gct"+strconv.FormatInt(time.Now().UnixNano(), 36))
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "CreateSelfTradePreventionGroup must not error")
		require.NotNil(t, group, "CreateSelfTradePreventionGroup must return the group")
		require.Positive(t, group.TradeGroupID.Int64(), "the group created must be given an ID")
		deleted, err := ex.DeleteSelfTradePreventionGroup(t.Context(), group.TradeGroupID.String())
		require.NoError(t, err, "DeleteSelfTradePreventionGroup must not error")
		assert.True(t, deleted, "DeleteSelfTradePreventionGroup should report the group deleted")
	})

	t.Run("missing group ID is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.DeleteSelfTradePreventionGroup(t.Context(), "")
		assert.ErrorIs(t, err, errSelfTradePreventionGroupIDRequired, "DeleteSelfTradePreventionGroup should require a group id")
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodDelete,
		path:   "strategy/group",
		params: url.Values{"tradeGroupId": {"91"}},
		reply:  `{"data":true,"code":200,"msg":"success","timestamp":1758044399749}`,
	}), liveUnavailable)
	deleted, err := ex.DeleteSelfTradePreventionGroup(t.Context(), "91")
	require.NoError(t, err, "DeleteSelfTradePreventionGroup must not error")
	assert.True(t, deleted, "DeleteSelfTradePreventionGroup should report the deletion")
}

func TestAddSelfTradePreventionGroupUIDs(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		group := accountLiveTradeGroup(t, ex)
		uid, err := ex.GetUID(t.Context())
		require.NoError(t, err, "GetUID must not error")
		result, err := ex.AddSelfTradePreventionGroupUIDs(t.Context(), group.TradeGroupID.String(), []string{uid})
		require.NoError(t, err, "AddSelfTradePreventionGroupUIDs must not error")
		require.NotNil(t, result, "AddSelfTradePreventionGroupUIDs must return the group")
		assert.Equal(t, group.TradeGroupID, result.TradeGroupID, "the uid should be added to the group asked for")
		assert.Equal(t, uid, result.TradeGroupUID, "the group should list the uid just added")
	})

	t.Run("missing group ID is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.AddSelfTradePreventionGroupUIDs(t.Context(), "", []string{"1"})
		assert.ErrorIs(t, err, errSelfTradePreventionGroupIDRequired, "AddSelfTradePreventionGroupUIDs should require a group id")
	})

	t.Run("several uids are sent comma-separated", func(t *testing.T) {
		t.Parallel()
		testSentRequest(t, `{}`, func(ex *Exchange) error {
			_, err := ex.AddSelfTradePreventionGroupUIDs(t.Context(), "92", []string{"49910594", "49910595"})
			return err
		}, http.MethodPost, "/api/v3/strategy/group/uid", url.Values{"tradeGroupId": {"92"}, "uid": {"49910594,49910595"}})
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "strategy/group/uid",
		params: url.Values{"tradeGroupId": {"92"}, "uid": {"49910594"}},
		reply: `{"data":{"tradeGroupName":"1","tradeGroupId":92,"tradeGroupUid":"49910594","createTime":1758044671000,` +
			`"updateTime":1758044777000},"code":200,"msg":"success","timestamp":1758044777023}`,
	}), liveUnavailable)
	result, err := ex.AddSelfTradePreventionGroupUIDs(t.Context(), "92", []string{"49910594"})
	require.NoError(t, err, "AddSelfTradePreventionGroupUIDs must not error")
	exp := &SelfTradePreventionGroup{
		TradeGroupName: "1",
		TradeGroupID:   92,
		TradeGroupUID:  "49910594",
		CreateTime:     types.Time(time.UnixMilli(1758044671000)),
		UpdateTime:     types.Time(time.UnixMilli(1758044777000)),
	}
	assert.Equal(t, exp, result, "AddSelfTradePreventionGroupUIDs should decode every field")
}

func TestDeleteSelfTradePreventionGroupUIDs(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		group := accountLiveTradeGroup(t, ex)
		groupID := group.TradeGroupID.String()
		uid, err := ex.GetUID(t.Context())
		require.NoError(t, err, "GetUID must not error")
		_, err = ex.AddSelfTradePreventionGroupUIDs(t.Context(), groupID, []string{uid})
		require.NoError(t, err, "AddSelfTradePreventionGroupUIDs must not error")
		removed, err := ex.DeleteSelfTradePreventionGroupUIDs(t.Context(), groupID, []string{uid})
		require.NoError(t, err, "DeleteSelfTradePreventionGroupUIDs must not error")
		assert.True(t, removed, "DeleteSelfTradePreventionGroupUIDs should report the removal")
		result, err := ex.GetSelfTradePreventionGroup(t.Context(), group.TradeGroupName)
		require.NoError(t, err, "GetSelfTradePreventionGroup must not error")
		require.Len(t, result, 1, "the group must still be found by its name")
		require.NotNil(t, result[0], "the group must be returned")
		assert.NotContains(t, strings.Split(result[0].TradeGroupUID, ","), uid, "the uid removed should no longer be in the group")
	})

	t.Run("missing UID is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		_, err := e.DeleteSelfTradePreventionGroupUIDs(t.Context(), "1", nil)
		assert.ErrorIs(t, err, errUIDRequired, "DeleteSelfTradePreventionGroupUIDs should require a uid")
	})

	t.Run("several uids are sent comma-separated", func(t *testing.T) {
		t.Parallel()
		testSentRequest(t, `{}`, func(ex *Exchange) error {
			_, err := ex.DeleteSelfTradePreventionGroupUIDs(t.Context(), "92", []string{"49910594", "49910595"})
			return err
		}, http.MethodDelete, "/api/v3/strategy/group/uid", url.Values{"tradeGroupId": {"92"}, "uid": {"49910594,49910595"}})
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodDelete,
		path:   "strategy/group/uid",
		params: url.Values{"tradeGroupId": {"92"}, "uid": {"49910594"}},
		reply:  `{"data":true,"code":200,"msg":"success","timestamp":1758045403352}`,
	}), liveUnavailable)
	removed, err := ex.DeleteSelfTradePreventionGroupUIDs(t.Context(), "92", []string{"49910594"})
	require.NoError(t, err, "DeleteSelfTradePreventionGroupUIDs must not error")
	assert.True(t, removed, "DeleteSelfTradePreventionGroupUIDs should report the removal")
}
