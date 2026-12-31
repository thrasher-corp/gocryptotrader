package mexc

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// The replies below are the venue's documented examples, as no credentials were available to record live ones. Some
// values are changed from the examples' zeros, so that more fields' decoding is checked

func TestCreateSubAccount(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		// A sub-account name can be taken once only
		name, note := "gct"+strconv.FormatInt(time.Now().UnixMilli(), 36), "created by gct integration test"
		result, err := ex.CreateSubAccount(t.Context(), name, note)
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "CreateSubAccount must not error")
		assert.Equal(t, &SubAccountCreationResponse{SubAccount: name, Note: note}, result, "the sub-account asked for should be created with its note")
	})

	for _, tc := range []struct {
		name, subAccount, note string
		err                    error
	}{
		{name: "missing name is refused", note: "sub-account notes", err: errInvalidSubAccountName},
		{name: "missing note is refused", subAccount: "Test1", err: errInvalidSubAccountNote},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).CreateSubAccount(t.Context(), tc.subAccount, tc.note)
			assert.ErrorIs(t, err, tc.err, "CreateSubAccount should refuse the request before sending it")
		})
	}

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "sub-account/virtualSubAccount",
		params: url.Values{"subAccount": {"mexc1"}, "note": {"1"}},
		reply:  `{"subAccount":"mexc1","note":"1"}`,
	}), liveUnavailable)
	result, err := ex.CreateSubAccount(t.Context(), "mexc1", "1")
	require.NoError(t, err, "CreateSubAccount must not error")
	assert.Equal(t, &SubAccountCreationResponse{SubAccount: "mexc1", Note: "1"}, result, "CreateSubAccount should decode the sub-account created")
}

func TestGetSubAccountList(t *testing.T) {
	t.Parallel()
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			subAccount  string
			isFreeze    bool
			page, limit uint64
			want        url.Values
		}{
			{
				name:       "every field",
				subAccount: "mexc666", isFreeze: true, page: 2, limit: 200,
				want: url.Values{"subAccount": {"mexc666"}, "isFreeze": {"true"}, "page": {"2"}, "limit": {"200"}},
			},
			{name: "no field", want: url.Values{}},
			{name: "a sub-account alone", subAccount: "mexc666", want: url.Values{"subAccount": {"mexc666"}}},
			{name: "frozen sub-accounts alone", isFreeze: true, want: url.Values{"isFreeze": {"true"}}},
			{name: "a page alone", page: 1, want: url.Values{"page": {"1"}}},
			{name: "a limit alone", limit: 1, want: url.Values{"limit": {"1"}}},
			{
				name: "a page and limit beyond the largest int64",
				page: math.MaxUint64, limit: 1 << 63,
				want: url.Values{"page": {"18446744073709551615"}, "limit": {"9223372036854775808"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.GetSubAccountList(t.Context(), tc.subAccount, tc.isFreeze, tc.page, tc.limit)
					return err
				}, http.MethodGet, "/api/v3/sub-account/list", tc.want)
			})
		}
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "sub-account/list",
		params: url.Values{"page": {"1"}, "limit": {"10"}},
		reply: `{"subAccounts":[{"subAccount":"mexc666","isFreeze":false,"createTime":1544433328000,"uid":"49910511"},` +
			`{"subAccount":"mexc888","isFreeze":true,"createTime":1544433328000,"uid":"91921059"}]}`,
	}), liveReadOnly)
	result, err := ex.GetSubAccountList(t.Context(), "", false, 1, 10)
	skipIfAccountCannot(t, err)
	require.NoError(t, err, "GetSubAccountList must not error")
	if !mockTests {
		require.NotNil(t, result, "GetSubAccountList must return the list")
		assert.LessOrEqual(t, len(result.SubAccounts), 10, "the venue should return at most the limit asked for")
		for _, s := range result.SubAccounts {
			assert.NotEmpty(t, s.SubAccount, "every sub-account should be named")
			_, err := strconv.ParseUint(s.UID, 10, 64)
			assert.NoErrorf(t, err, "sub-account %s should carry a numeric uid", s.SubAccount)
			assert.Falsef(t, s.CreateTime.Time().After(time.Now()), "sub-account %s should be created before the call", s.SubAccount)
		}
		return
	}
	exp := &SubAccounts{SubAccounts: []SubAccountDetail{
		{SubAccount: "mexc666", CreateTime: types.Time(time.UnixMilli(1544433328000)), UID: "49910511"},
		{SubAccount: "mexc888", IsFreeze: true, CreateTime: types.Time(time.UnixMilli(1544433328000)), UID: "91921059"},
	}}
	assert.Equal(t, exp, result, "GetSubAccountList should decode every sub-account")
}

// subAccountLiveAPIKey creates a read-only API key for the live sub-account and checks the venue created the key asked
// for
func subAccountLiveAPIKey(t *testing.T, ex *Exchange) *SubAccountAPIDetail {
	t.Helper()
	note := "gct" + strconv.FormatInt(time.Now().UnixNano(), 36)
	before := time.Now()
	key, err := ex.CreateAPIKeyForSubAccount(t.Context(), liveSubAccount, note, "SPOT_ACCOUNT_READ", "")
	skipIfAccountCannot(t, err)
	require.NoError(t, err, "CreateAPIKeyForSubAccount must not error")
	require.NotNil(t, key, "CreateAPIKeyForSubAccount must return the key")
	// The key and its secret are credentials, so they are checked without printing them
	require.NotEmpty(t, key.APIKey, "the key created must be returned")
	assert.NotEmpty(t, key.SecretKey, "the key's secret should be returned")
	assert.Equal(t, liveSubAccount, key.SubAccount, "the key should be created for the sub-account asked for")
	assert.Equal(t, note, key.Note, "the key should carry the note asked for")
	assert.Equal(t, "SPOT_ACCOUNT_READ", key.Permissions, "the key should carry the permission asked for")
	assert.WithinRange(t, key.CreateTime.Time(), before.Add(-10*time.Second), time.Now().Add(10*time.Second), "the key should be created at the time of the call")
	return key
}

func TestCreateAPIKeyForSubAccount(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		sharedtestvalues.SkipTestIfCredentialsUnset(t, ex, canManipulateAPIEndpoints)
		skipWithoutSubAccount(t)
		key := subAccountLiveAPIKey(t, ex)
		ctx := context.WithoutCancel(t.Context())
		t.Cleanup(func() {
			_, err := ex.DeleteAPIKeySubAccount(ctx, liveSubAccount, key.APIKey)
			assert.NoError(t, err, "DeleteAPIKeySubAccount should delete the key created")
		})
	})

	for _, tc := range []struct {
		name, subAccount, note, permissions string
		err                                 error
	}{
		{name: "missing sub-account is refused", note: "123", permissions: "SPOT_DEAL_WRITE", err: errInvalidSubAccountName},
		{name: "missing note is refused", subAccount: "SubAcc2", permissions: "SPOT_DEAL_WRITE", err: errInvalidSubAccountNote},
		{name: "missing permissions are refused", subAccount: "SubAcc2", note: "123", err: errUnsupportedPermissionValue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).CreateAPIKeyForSubAccount(t.Context(), tc.subAccount, tc.note, tc.permissions, "")
			assert.ErrorIs(t, err, tc.err, "CreateAPIKeyForSubAccount should refuse the request before sending it")
		})
	}

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, ip string
			want     url.Values
		}{
			{
				name: "linked addresses",
				ip:   "1.1.1.1,2.2.2.2",
				want: url.Values{"subAccount": {"mexc1"}, "note": {"1"}, "permissions": {"SPOT_ACCOUNT_READ,SPOT_DEAL_READ"}, "ip": {"1.1.1.1,2.2.2.2"}},
			},
			{
				name: "no address",
				want: url.Values{"subAccount": {"mexc1"}, "note": {"1"}, "permissions": {"SPOT_ACCOUNT_READ,SPOT_DEAL_READ"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.CreateAPIKeyForSubAccount(t.Context(), "mexc1", "1", "SPOT_ACCOUNT_READ,SPOT_DEAL_READ", tc.ip)
					return err
				}, http.MethodPost, "/api/v3/sub-account/apiKey", tc.want)
			})
		}
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "sub-account/apiKey",
		params: url.Values{"subAccount": {"mexc1"}, "note": {"1"}, "permissions": {"SPOT_ACCOUNT_READ"}, "ip": {"135.181.193"}},
		reply: `{"subAccount":"mexc1","note":"1","apiKey":"arg13sdfgs","secretKey":"nkjwn21973ihi","permissions":"SPOT_ACCOUNT_READ",` +
			`"ip":"135.181.193","createTime":1597026383085}`,
	}), liveUnavailable)
	result, err := ex.CreateAPIKeyForSubAccount(t.Context(), "mexc1", "1", "SPOT_ACCOUNT_READ", "135.181.193")
	require.NoError(t, err, "CreateAPIKeyForSubAccount must not error")
	exp := &SubAccountAPIDetail{
		SubAccount:  "mexc1",
		Note:        "1",
		APIKey:      "arg13sdfgs",
		SecretKey:   "nkjwn21973ihi",
		Permissions: "SPOT_ACCOUNT_READ",
		IP:          "135.181.193",
		CreateTime:  types.Time(time.UnixMilli(1597026383085)),
	}
	assert.Equal(t, exp, result, "CreateAPIKeyForSubAccount should decode every field")
}

func TestGetSubAccountAPIKey(t *testing.T) {
	t.Parallel()
	// Decodes the documented sub-account API key example, whose creation time is createTime
	t.Run("create time decodes", func(t *testing.T) {
		t.Parallel()
		var keys SubAccountsAPIs
		require.NoError(t, json.Unmarshal([]byte(`{"subAccount":[{"note":"v5","apiKey":"arg13sdfgs","permissions":"SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE",`+
			`"createTime":1597026383085}]}`), &keys), "the documented example must decode")
		exp := SubAccountsAPIs{SubAccount: []*SubAccountAPIDetail{{
			Note:        "v5",
			APIKey:      "arg13sdfgs",
			Permissions: "SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE",
			CreateTime:  types.Time(time.UnixMilli(1597026383085)),
		}}}
		assert.Equal(t, exp, keys, "the key should be decoded with its creation time from createTime")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		skipWithoutSubAccount(t)
		result, err := ex.GetSubAccountAPIKey(t.Context(), liveSubAccount)
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "GetSubAccountAPIKey must not error")
		require.NotNil(t, result, "GetSubAccountAPIKey must return the keys")
		for _, key := range result.SubAccount {
			require.NotNil(t, key, "every key must be returned")
			assert.NotEmpty(t, key.APIKey, "every key should carry its public key")
			for permission := range strings.SplitSeq(key.Permissions, ",") {
				assert.Regexp(t, `^(SPOT|CONTRACT)_[A-Z]+_(READ|WRITE)$`, permission, "every permission should be of the documented form")
			}
			assert.False(t, key.CreateTime.Time().After(time.Now()), "every key should be created before the call")
		}
	})

	_, err := e.GetSubAccountAPIKey(t.Context(), "")
	require.ErrorIs(t, err, errInvalidSubAccountName, "GetSubAccountAPIKey must refuse a request naming no sub-account")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "sub-account/apiKey",
		params: url.Values{"subAccount": {"mexc1"}},
		reply: `{"subAccount":[{"note":"v5","apiKey":"arg13sdfgs","permissions":"SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE",` +
			`"ip":"1.1.1.1,2.2.2.2","createTime":1597026383085},{"note":"v5.1","apiKey":"arg13sdfgs12","permissions":` +
			`"SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE","ip":"1.1.1.1,2.2.2.2","createTime":1597026383085}]}`,
	}), liveUnavailable)
	result, err := ex.GetSubAccountAPIKey(t.Context(), "mexc1")
	require.NoError(t, err, "GetSubAccountAPIKey must not error")
	exp := &SubAccountsAPIs{SubAccount: []*SubAccountAPIDetail{
		{
			Note:        "v5",
			APIKey:      "arg13sdfgs",
			Permissions: "SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE",
			IP:          "1.1.1.1,2.2.2.2",
			CreateTime:  types.Time(time.UnixMilli(1597026383085)),
		},
		{
			Note:        "v5.1",
			APIKey:      "arg13sdfgs12",
			Permissions: "SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE",
			IP:          "1.1.1.1,2.2.2.2",
			CreateTime:  types.Time(time.UnixMilli(1597026383085)),
		},
	}}
	assert.Equal(t, exp, result, "GetSubAccountAPIKey should decode every key")
}

func TestDeleteAPIKeySubAccount(t *testing.T) {
	t.Parallel()
	// Pins the apiKey parameter: without it the request deletes by sub-account name alone, which is not what the
	// caller asked for.
	t.Run("API key is sent", func(t *testing.T) {
		t.Parallel()
		testSentRequest(t, `{"subAccount":"SubAcc1"}`, func(ex *Exchange) error {
			_, err := ex.DeleteAPIKeySubAccount(t.Context(), "SubAcc1", "the-key")
			return err
		}, http.MethodDelete, "/api/v3/sub-account/apiKey", url.Values{"subAccount": {"SubAcc1"}, "apiKey": {"the-key"}})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		sharedtestvalues.SkipTestIfCredentialsUnset(t, ex, canManipulateAPIEndpoints)
		skipWithoutSubAccount(t)
		key := subAccountLiveAPIKey(t, ex)
		result, err := ex.DeleteAPIKeySubAccount(t.Context(), liveSubAccount, key.APIKey)
		require.NoError(t, err, "DeleteAPIKeySubAccount must not error")
		assert.Equal(t, liveSubAccount, result, "the key should be deleted from the sub-account asked for")
		keys, err := ex.GetSubAccountAPIKey(t.Context(), liveSubAccount)
		require.NoError(t, err, "GetSubAccountAPIKey must not error")
		require.NotNil(t, keys, "GetSubAccountAPIKey must return the keys")
		assert.False(t, slices.ContainsFunc(keys.SubAccount, func(k *SubAccountAPIDetail) bool { return k != nil && k.APIKey == key.APIKey }),
			"the key deleted should no longer be listed")
	})

	_, err := e.DeleteAPIKeySubAccount(t.Context(), "", "key")
	require.ErrorIs(t, err, errInvalidSubAccountName, "DeleteAPIKeySubAccount must refuse a request naming no sub-account")
	_, err = e.DeleteAPIKeySubAccount(t.Context(), "SubAcc1", "")
	require.ErrorIs(t, err, errAPIKeyMissing, "DeleteAPIKeySubAccount must refuse a request naming no key")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodDelete,
		path:   "sub-account/apiKey",
		params: url.Values{"subAccount": {"subAccount1"}, "apiKey": {"arg13sdfgs"}},
		reply:  `{"subAccount":"subAccount1"}`,
	}), liveUnavailable)
	result, err := ex.DeleteAPIKeySubAccount(t.Context(), "subAccount1", "arg13sdfgs")
	require.NoError(t, err, "DeleteAPIKeySubAccount must not error")
	assert.Equal(t, "subAccount1", result, "DeleteAPIKeySubAccount should return the sub-account the key was deleted from")
}

func TestSubAccountUniversalTransfer(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.SubAccountUniversalTransfer(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "SubAccountUniversalTransfer should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *SubAccountUniversalTransferRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &SubAccountUniversalTransferRequest{ClientTransactionID: "c0ffee42", FromAccount: "sub1", ToAccount: "sub2", FromAccountType: asset.Spot, ToAccountType: asset.Futures, Currency: currency.USDT, Amount: 0.12345678},
				want: url.Values{"clientTranId": {"c0ffee42"}, "fromAccount": {"sub1"}, "toAccount": {"sub2"}, "fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "asset": {"USDT"}, "amount": {"0.12345678"}},
			},
			{
				name: "the required fields",
				req:  &SubAccountUniversalTransferRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, Currency: currency.USDT, Amount: 0.12345678},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "asset": {"USDT"}, "amount": {"0.12345678"}},
			},
			{
				name: "a source account alone",
				req:  &SubAccountUniversalTransferRequest{FromAccount: "sub1", FromAccountType: asset.Spot, ToAccountType: asset.Futures, Currency: currency.USDT, Amount: 0.12345678},
				want: url.Values{"fromAccount": {"sub1"}, "fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "asset": {"USDT"}, "amount": {"0.12345678"}},
			},
			{
				name: "a destination account alone",
				req:  &SubAccountUniversalTransferRequest{ToAccount: "sub2", FromAccountType: asset.Spot, ToAccountType: asset.Futures, Currency: currency.USDT, Amount: 0.12345678},
				want: url.Values{"toAccount": {"sub2"}, "fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "asset": {"USDT"}, "amount": {"0.12345678"}},
			},
			{
				name: "a client transaction ID alone",
				req:  &SubAccountUniversalTransferRequest{ClientTransactionID: "c0ffee42", FromAccountType: asset.Spot, ToAccountType: asset.Futures, Currency: currency.USDT, Amount: 0.12345678},
				want: url.Values{"clientTranId": {"c0ffee42"}, "fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "asset": {"USDT"}, "amount": {"0.12345678"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.SubAccountUniversalTransfer(t.Context(), tc.req)
					return err
				}, http.MethodPost, "/api/v3/capital/sub-account/universalTransfer", tc.want)
			})
		}
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipWithoutSubAccount(t)
		const amount = 1.0
		account, err := ex.GetAccountInformation(t.Context())
		require.NoError(t, err, "GetAccountInformation must not error")
		require.NotNil(t, account, "GetAccountInformation must return the account")
		if i := slices.IndexFunc(account.Balances, func(b AccountBalanceInfo) bool { return b.Asset.Equal(currency.USDT) }); i == -1 || account.Balances[i].Free.Float64() < amount {
			t.Skip("the master account holds too little USDT to move to its sub-account and back")
		}
		// Moved to the sub-account and back, so both balances are left as they were
		to, err := ex.SubAccountUniversalTransfer(t.Context(), &SubAccountUniversalTransferRequest{ToAccount: liveSubAccount, FromAccountType: asset.Spot, ToAccountType: asset.Spot, Currency: currency.USDT, Amount: amount})
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "SubAccountUniversalTransfer must move the funds to the sub-account")
		require.NotNil(t, to, "SubAccountUniversalTransfer must return the transfer")
		back, err := ex.SubAccountUniversalTransfer(t.Context(), &SubAccountUniversalTransferRequest{FromAccount: liveSubAccount, FromAccountType: asset.Spot, ToAccountType: asset.Spot, Currency: currency.USDT, Amount: amount})
		require.NoError(t, err, "SubAccountUniversalTransfer must move the funds back")
		require.NotNil(t, back, "SubAccountUniversalTransfer must return the transfer")
		assert.NotEmpty(t, to.TransferID, "the transfer to the sub-account should be given an ID")
		assert.NotEmpty(t, back.TransferID, "the transfer back should be given an ID")
		assert.NotEqual(t, to.TransferID, back.TransferID, "each transfer should be given its own ID")
	})

	for _, tc := range []struct {
		name string
		req  *SubAccountUniversalTransferRequest
		err  error
	}{
		{
			name: "no source account type",
			req:  &SubAccountUniversalTransferRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", ToAccountType: asset.Spot, Currency: currency.USDT, Amount: 1234},
			err:  asset.ErrNotSupported,
		},
		{
			name: "no destination account type",
			req:  &SubAccountUniversalTransferRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, Currency: currency.USDT, Amount: 1234},
			err:  asset.ErrNotSupported,
		},
		{
			name: "an options destination",
			req:  &SubAccountUniversalTransferRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, ToAccountType: asset.Options, Currency: currency.USDT, Amount: 1234},
			err:  asset.ErrNotSupported,
		},
		{
			name: "no currency",
			req:  &SubAccountUniversalTransferRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, ToAccountType: asset.Spot, Amount: 1234},
			err:  currency.ErrCurrencyCodeEmpty,
		},
		{
			name: "no amount",
			req:  &SubAccountUniversalTransferRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, ToAccountType: asset.Spot, Currency: currency.USDT},
			err:  limits.ErrAmountBelowMin,
		},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).SubAccountUniversalTransfer(t.Context(), tc.req)
			assert.ErrorIs(t, err, tc.err, "SubAccountUniversalTransfer should refuse the request before sending it")
		})
	}

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "capital/sub-account/universalTransfer",
		params: url.Values{
			"fromAccount":     {"master@test.com"},
			"toAccount":       {"subaccount1@test.com"},
			"fromAccountType": {"SPOT"},
			"toAccountType":   {"FUTURES"},
			"asset":           {"USDT"},
			"amount":          {"1.82938475"},
		},
		reply: `{"tranId":11945860693}`,
	}), liveUnavailable)
	result, err := ex.SubAccountUniversalTransfer(t.Context(), &SubAccountUniversalTransferRequest{
		FromAccount:     "master@test.com",
		ToAccount:       "subaccount1@test.com",
		FromAccountType: asset.Spot,
		ToAccountType:   asset.Futures,
		Currency:        currency.USDT,
		Amount:          1.82938475,
	})
	require.NoError(t, err, "SubAccountUniversalTransfer must not error")
	assert.Equal(t, &AssetTransferResponse{TransferID: "11945860693"}, result, "SubAccountUniversalTransfer should return the transfer ID")
}

func TestGetSubAccountUniversalTransferHistory(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetSubAccountUniversalTransferHistory(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetSubAccountUniversalTransferHistory should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *SubAccountUniversalTransferHistoryRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &SubAccountUniversalTransferHistoryRequest{ClientTransactionID: "c0ffee42", FromAccount: "sub1", ToAccount: "sub2", FromAccountType: asset.Spot, ToAccountType: asset.Futures, StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Page: 2, Limit: 20},
				want: url.Values{"clientTranId": {"c0ffee42"}, "fromAccount": {"sub1"}, "toAccount": {"sub2"}, "fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "page": {"2"}, "limit": {"20"}},
			},
			{
				name: "a client transaction ID",
				req:  &SubAccountUniversalTransferHistoryRequest{ClientTransactionID: "c0ffee42", FromAccountType: asset.Spot, ToAccountType: asset.Futures},
				want: url.Values{"clientTranId": {"c0ffee42"}, "fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}},
			},
			{
				name: "every field but the window",
				req:  &SubAccountUniversalTransferHistoryRequest{FromAccount: "sub1", ToAccount: "sub2", FromAccountType: asset.Spot, ToAccountType: asset.Futures, Page: 2, Limit: 20},
				want: url.Values{"fromAccount": {"sub1"}, "toAccount": {"sub2"}, "fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "page": {"2"}, "limit": {"20"}},
			},
			{
				name: "a start without an end",
				req:  &SubAccountUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, StartTime: requestFieldsStart},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &SubAccountUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, EndTime: requestFieldsEnd},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "endTime": {"1793577600456"}},
			},
			{
				name: "a source account and a page",
				req:  &SubAccountUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, FromAccount: "sub1", Page: 1},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "fromAccount": {"sub1"}, "page": {"1"}},
			},
			{
				name: "a destination account and a limit",
				req:  &SubAccountUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, ToAccount: "sub2", Limit: 1},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "toAccount": {"sub2"}, "limit": {"1"}},
			},
			{
				name: "a page and limit beyond the largest int64",
				req:  &SubAccountUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, Page: math.MaxUint64, Limit: 1 << 63},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "page": {"18446744073709551615"}, "limit": {"9223372036854775808"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.GetSubAccountUniversalTransferHistory(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/capital/sub-account/universalTransfer", tc.want)
			})
		}
	})
	t.Run("start after end is refused", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetSubAccountUniversalTransferHistory(t.Context(), &SubAccountUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, StartTime: requestFieldsEnd, EndTime: requestFieldsStart})
		assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetSubAccountUniversalTransferHistory should refuse a start after the end")
	})
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetSubAccountUniversalTransferHistory(ctx, &SubAccountUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, StartTime: start, EndTime: end})
		return err
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		skipWithoutSubAccount(t)
		end := time.Now()
		start := end.Add(-7 * 24 * time.Hour)
		result, err := ex.GetSubAccountUniversalTransferHistory(t.Context(), &SubAccountUniversalTransferHistoryRequest{ToAccount: liveSubAccount, FromAccountType: asset.Spot, ToAccountType: asset.Spot, StartTime: start, EndTime: end})
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "GetSubAccountUniversalTransferHistory must not error")
		require.NotNil(t, result, "GetSubAccountUniversalTransferHistory must return a result")
		if result.TransactionID == "" {
			t.Skip("the master account made no transfer to the sub-account in the window")
		}
		assert.Equal(t, liveSubAccount, result.ToAccount, "the transfer should be to the sub-account asked for")
		assert.Equal(t, "SPOT", result.FromAccountType, "the transfer should be from the account type asked for")
		assert.Equal(t, "SPOT", result.ToAccountType, "the transfer should be to the account type asked for")
		assert.Positive(t, result.Amount.Float64(), "the transfer should move a positive amount")
		assert.WithinRange(t, result.Timestamp.Time(), start, end, "the transfer should be inside the window asked for")
	})

	for _, tc := range []struct {
		name string
		req  *SubAccountUniversalTransferHistoryRequest
	}{
		{
			name: "no source account type",
			req:  &SubAccountUniversalTransferHistoryRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", ToAccountType: asset.Spot, StartTime: time.Now().Add(-time.Hour * 50), EndTime: time.Now().Add(-time.Hour * 20), Page: 10, Limit: 20},
		},
		{
			name: "no destination account type",
			req:  &SubAccountUniversalTransferHistoryRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, StartTime: time.Now().Add(-time.Hour * 50), EndTime: time.Now().Add(-time.Hour * 20), Page: 10, Limit: 20},
		},
		{
			name: "an options destination",
			req:  &SubAccountUniversalTransferHistoryRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, ToAccountType: asset.Options, StartTime: time.Now().Add(-time.Hour * 50), EndTime: time.Now().Add(-time.Hour * 20), Page: 10, Limit: 20},
		},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).GetSubAccountUniversalTransferHistory(t.Context(), tc.req)
			assert.ErrorIs(t, err, asset.ErrNotSupported, "GetSubAccountUniversalTransferHistory should refuse an account type MEXC cannot transfer between")
		})
	}

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "capital/sub-account/universalTransfer",
		params: url.Values{"fromAccount": {"master@test.com"}, "toAccount": {"subaccount1@test.com"}, "fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}},
		reply: `{"tranId":"11945860693","fromAccount":"master@test.com","toAccount":"subaccount1@test.com","clientTranId":"test",` +
			`"asset":"BTC","amount":"0.1","fromAccountType":"SPOT","toAccountType":"FUTURE","fromSymbol":"SPOT","toSymbol":"FUTURE",` +
			`"status":"SUCCESS","timestamp":1544433325000}`,
	}), liveUnavailable)
	result, err := ex.GetSubAccountUniversalTransferHistory(t.Context(), &SubAccountUniversalTransferHistoryRequest{
		FromAccount:     "master@test.com",
		ToAccount:       "subaccount1@test.com",
		FromAccountType: asset.Spot,
		ToAccountType:   asset.Futures,
	})
	require.NoError(t, err, "GetSubAccountUniversalTransferHistory must not error")
	exp := &UniversalTransferHistoryData{
		TransactionID:       "11945860693",
		ClientTransactionID: "test",
		Asset:               currency.BTC,
		Amount:              0.1,
		FromAccountType:     "SPOT",
		ToAccountType:       "FUTURE",
		FromSymbol:          "SPOT",
		ToSymbol:            "FUTURE",
		Status:              "SUCCESS",
		Timestamp:           types.Time(time.UnixMilli(1544433325000)),
		FromAccount:         "master@test.com",
		ToAccount:           "subaccount1@test.com",
	}
	assert.Equal(t, exp, result, "GetSubAccountUniversalTransferHistory should decode every field")
}

func TestGetSubAccountAsset(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		skipWithoutSubAccount(t)
		result, err := ex.GetSubAccountAsset(t.Context(), liveSubAccount, asset.Spot)
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "GetSubAccountAsset must not error")
		require.NotNil(t, result, "GetSubAccountAsset must return the balances")
		for _, balance := range result.Balances {
			assert.False(t, balance.Asset.IsEmpty(), "every balance should name its asset")
			assert.GreaterOrEqualf(t, balance.Free.Float64(), 0.0, "the free %s balance should not be negative", balance.Asset)
			assert.GreaterOrEqualf(t, balance.Locked.Float64(), 0.0, "the locked %s balance should not be negative", balance.Asset)
		}
	})

	_, err := e.GetSubAccountAsset(t.Context(), "", asset.Spot)
	require.ErrorIs(t, err, errInvalidSubAccountName, "GetSubAccountAsset must refuse a request naming no sub-account")
	_, err = e.GetSubAccountAsset(t.Context(), "thesubaccount@test.com", asset.Empty)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetSubAccountAsset must refuse a request naming no account type")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "sub-account/asset",
		params: url.Values{"subAccount": {"mexc1"}, "accountType": {"SPOT"}},
		reply:  `{"balances":[{"asset":"MX","free":"3","locked":"0"},{"asset":"BTC","free":"0.0003","locked":"0.0001"}]}`,
	}), liveUnavailable)
	result, err := ex.GetSubAccountAsset(t.Context(), "mexc1", asset.Spot)
	require.NoError(t, err, "GetSubAccountAsset must not error")
	exp := &SubAccountAssetBalances{Balances: []AccountBalanceInfo{
		{Asset: currency.MX, Free: 3},
		{Asset: currency.BTC, Free: 0.0003, Locked: 0.0001},
	}}
	assert.Equal(t, exp, result, "GetSubAccountAsset should decode every balance")
}

func TestAssetTransferResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	// Reads the sub-account transfer id in both forms MEXC documents, the field table's string and the example's
	// bare number, and refuses anything else rather than inventing an id
	t.Run("transfer ID decodes", func(t *testing.T) {
		t.Parallel()
		for body, want := range map[string]string{
			`{"tranId":11945860693}`:                       "11945860693",
			`{"tranId":9007199254740993}`:                  "9007199254740993",
			`{"tranId":"11945860693"}`:                     "11945860693",
			`{"tranId":"c45d800a47ba4cbc876a5cd29388319"}`: "c45d800a47ba4cbc876a5cd29388319",
			`{"tranId":null}`:                              "",
			`{}`:                                           "",
		} {
			t.Run(body, func(t *testing.T) {
				t.Parallel()
				var resp AssetTransferResponse
				require.NoErrorf(t, json.Unmarshal([]byte(body), &resp), "Unmarshal must not error for %s", body)
				assert.Equalf(t, AssetTransferResponse{TransferID: want}, resp, "TransferID should be decoded from %s", body)
			})
		}
	})

	t.Run("other values are refused", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{`{"tranId":true}`, `{"tranId":1.5}`, `{"tranId":-1}`, `{"tranId":{}}`} {
			t.Run(body, func(t *testing.T) {
				t.Parallel()
				resp := AssetTransferResponse{TransferID: "stale"}
				assert.Errorf(t, json.Unmarshal([]byte(body), &resp), "Unmarshal should reject %s", body)
				assert.Emptyf(t, resp.TransferID, "no transfer ID should be kept from %s", body)
			})
		}
	})

	t.Run("a string ID through SubAccountUniversalTransfer", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, spotRoute{
			method: http.MethodPost,
			path:   "capital/sub-account/universalTransfer",
			params: url.Values{"toAccount": {"sub1"}, "fromAccountType": {"SPOT"}, "toAccountType": {"SPOT"}, "asset": {"USDT"}, "amount": {"1"}},
			reply:  `{"tranId":"c45d800a47ba4cbc876a5cd29388319"}`,
		}), liveUnavailable)
		resp, err := ex.SubAccountUniversalTransfer(t.Context(), &SubAccountUniversalTransferRequest{ToAccount: "sub1", FromAccountType: asset.Spot, ToAccountType: asset.Spot, Currency: currency.USDT, Amount: 1})
		require.NoError(t, err, "SubAccountUniversalTransfer must not error on a string transfer id")
		assert.Equal(t, &AssetTransferResponse{TransferID: "c45d800a47ba4cbc876a5cd29388319"}, resp, "TransferID should be the id the venue sent")
	})
}
