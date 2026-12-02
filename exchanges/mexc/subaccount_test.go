package mexc

import (
	"net/http"
	"net/url"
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
)

func TestCreateSubAccount(t *testing.T) {
	t.Parallel()
	_, err := e.CreateSubAccount(t.Context(), "", "sub-account notes")
	require.ErrorIs(t, err, errInvalidSubAccountName)

	_, err = e.CreateSubAccount(t.Context(), "Test1", "")
	require.ErrorIs(t, err, errInvalidSubAccountNote)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CreateSubAccount(t.Context(), "Test1", "sub-account notes")
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSubAccountList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetSubAccountList(t.Context(), "sam", true, 1, 10)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCreateAPIKeyForSubAccount(t *testing.T) {
	t.Parallel()
	_, err := e.CreateAPIKeyForSubAccount(t.Context(), "", "123", "SPOT_DEAL_WRITE", "")
	require.ErrorIs(t, err, errInvalidSubAccountName)
	_, err = e.CreateAPIKeyForSubAccount(t.Context(), "SubAcc2", "", "SPOT_DEAL_WRITE", "")
	require.ErrorIs(t, err, errInvalidSubAccountNote)
	_, err = e.CreateAPIKeyForSubAccount(t.Context(), "SubAcc2", "123", "", "")
	require.ErrorIs(t, err, errUnsupportedPermissionValue)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CreateAPIKeyForSubAccount(t.Context(), "SubAcc2", "123", "SPOT_DEAL_WRITE", "")
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSubAccountAPIKey(t *testing.T) {
	t.Parallel()
	// Decodes the documented sub-account API key example, whose creation time is createTime
	t.Run("create time decodes", func(t *testing.T) {
		t.Parallel()
		var keys SubAccountsAPIs
		require.NoError(t, json.Unmarshal([]byte(`{"subAccount":[{"note":"v5","apiKey":"arg13sdfgs","permissions":"SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE",`+
			`"createTime":1597026383085}]}`), &keys), "the documented example must decode")
		require.Len(t, keys.SubAccount, 1, "the key must be decoded")
		assert.Equal(t, int64(1597026383085), keys.SubAccount[0].CreateTime.Time().UnixMilli(), "CreateTime should be decoded from createTime")
	})

	_, err := e.GetSubAccountAPIKey(t.Context(), "")
	require.ErrorIs(t, err, errInvalidSubAccountName)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetSubAccountAPIKey(t.Context(), "SubAcc1")
		require.NoError(t, err, "GetSubAccountAPIKey must not error")
		assert.NotNil(t, result, "GetSubAccountAPIKey should return a result")
	})
}

func TestDeleteAPIKeySubAccount(t *testing.T) {
	t.Parallel()
	// Pins the apiKey parameter: without it the request deletes by sub-account name alone, which is not what the
	// caller asked for.
	t.Run("API key is sent", func(t *testing.T) {
		t.Parallel()
		var got url.Values
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.URL.Query()
			_, _ = w.Write([]byte(`{"subAccount":"SubAcc1"}`))
		}))
		_, err := ex.DeleteAPIKeySubAccount(t.Context(), "SubAcc1", "the-key")
		require.NoError(t, err, "DeleteAPIKeySubAccount must not error")
		assert.Equal(t, "the-key", got.Get("apiKey"), "the request should carry the apiKey being deleted")
		assert.Equal(t, "SubAcc1", got.Get("subAccount"), "the request should carry the sub-account name")
	})

	_, err := e.DeleteAPIKeySubAccount(t.Context(), "", "key")
	require.ErrorIs(t, err, errInvalidSubAccountName)
	_, err = e.DeleteAPIKeySubAccount(t.Context(), "SubAcc1", "")
	require.ErrorIs(t, err, errAPIKeyMissing)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		result, err := e.DeleteAPIKeySubAccount(t.Context(), "SubAcc1", "apikey")
		require.NoError(t, err, "DeleteAPIKeySubAccount must not error")
		assert.NotEmpty(t, result, "DeleteAPIKeySubAccount should return the sub-account")
	})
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
				req:  &SubAccountUniversalTransferRequest{FromAccount: "sub1", ToAccount: "sub2", FromAccountType: asset.Spot, ToAccountType: asset.Futures, Currency: currency.USDT, Amount: 0.12345678},
				want: url.Values{"fromAccount": {"sub1"}, "toAccount": {"sub2"}, "fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "asset": {"USDT"}, "amount": {"0.12345678"}},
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

	_, err := e.SubAccountUniversalTransfer(t.Context(), &SubAccountUniversalTransferRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", ToAccountType: asset.Spot, Currency: currency.USDT, Amount: 1234.})
	require.ErrorIs(t, err, asset.ErrNotSupported)
	_, err = e.SubAccountUniversalTransfer(t.Context(), &SubAccountUniversalTransferRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, Currency: currency.USDT, Amount: 1234.})
	require.ErrorIs(t, err, asset.ErrNotSupported)
	_, err = e.SubAccountUniversalTransfer(t.Context(), &SubAccountUniversalTransferRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, ToAccountType: asset.Options, Currency: currency.USDT, Amount: 1234.})
	require.ErrorIs(t, err, asset.ErrNotSupported)
	_, err = e.SubAccountUniversalTransfer(t.Context(), &SubAccountUniversalTransferRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, ToAccountType: asset.Spot, Amount: 1234.})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.SubAccountUniversalTransfer(t.Context(), &SubAccountUniversalTransferRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, ToAccountType: asset.Spot, Currency: currency.USDT})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		result, err := e.SubAccountUniversalTransfer(t.Context(), &SubAccountUniversalTransferRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, ToAccountType: asset.Spot, Currency: currency.USDT, Amount: 1234.})
		require.NoError(t, err, "SubAccountUniversalTransfer must not error")
		assert.NotNil(t, result, "SubAccountUniversalTransfer should return a result")
	})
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
				req:  &SubAccountUniversalTransferHistoryRequest{FromAccount: "sub1", ToAccount: "sub2", FromAccountType: asset.Spot, ToAccountType: asset.Futures, StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Page: 2, Limit: 20},
				want: url.Values{"fromAccount": {"sub1"}, "toAccount": {"sub2"}, "fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "page": {"2"}, "limit": {"20"}},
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

	_, err := e.GetSubAccountUniversalTransferHistory(t.Context(), &SubAccountUniversalTransferHistoryRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", ToAccountType: asset.Spot, StartTime: time.Now().Add(-time.Hour * 50), EndTime: time.Now().Add(-time.Hour * 20), Page: 10, Limit: 20})
	require.ErrorIs(t, err, asset.ErrNotSupported)
	_, err = e.GetSubAccountUniversalTransferHistory(t.Context(), &SubAccountUniversalTransferHistoryRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, StartTime: time.Now().Add(-time.Hour * 50), EndTime: time.Now().Add(-time.Hour * 20), Page: 10, Limit: 20})
	require.ErrorIs(t, err, asset.ErrNotSupported)
	_, err = e.GetSubAccountUniversalTransferHistory(t.Context(), &SubAccountUniversalTransferHistoryRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, ToAccountType: asset.Options, StartTime: time.Now().Add(-time.Hour * 50), EndTime: time.Now().Add(-time.Hour * 20), Page: 10, Limit: 20})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetSubAccountUniversalTransferHistory(t.Context(), &SubAccountUniversalTransferHistoryRequest{FromAccount: "master@test.com", ToAccount: "subaccount@test.com", FromAccountType: asset.Spot, ToAccountType: asset.Spot, StartTime: time.Now().Add(-time.Hour * 50), EndTime: time.Now().Add(-time.Hour * 20), Page: 10, Limit: 20})
		require.NoError(t, err, "GetSubAccountUniversalTransferHistory must not error")
		assert.NotNil(t, result, "GetSubAccountUniversalTransferHistory should return a result")
	})
}

func TestGetSubAccountAsset(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubAccountAsset(t.Context(), "", asset.Spot)
	require.ErrorIs(t, err, errInvalidSubAccountName)
	_, err = e.GetSubAccountAsset(t.Context(), "thesubaccount@test.com", asset.Empty)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetSubAccountAsset(t.Context(), "thesubaccount@test.com", asset.Spot)
	skipIfAccountCannot(t, err)
	require.NoError(t, err)
	assert.NotNil(t, result)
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
			var resp AssetTransferResponse
			require.NoErrorf(t, json.Unmarshal([]byte(body), &resp), "Unmarshal must not error for %s", body)
			assert.Equalf(t, want, resp.TransferID, "TransferID should be decoded from %s", body)
		}
		for _, body := range []string{`{"tranId":true}`, `{"tranId":1.5}`, `{"tranId":-1}`, `{"tranId":{}}`} {
			var resp AssetTransferResponse
			assert.Errorf(t, json.Unmarshal([]byte(body), &resp), "Unmarshal should reject %s", body)
		}
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"tranId":"c45d800a47ba4cbc876a5cd29388319"}`))
		}))
		resp, err := ex.SubAccountUniversalTransfer(t.Context(), &SubAccountUniversalTransferRequest{ToAccount: "sub1", FromAccountType: asset.Spot, ToAccountType: asset.Spot, Currency: currency.USDT, Amount: 1})
		require.NoError(t, err, "SubAccountUniversalTransfer must not error on a string transfer id")
		assert.Equal(t, "c45d800a47ba4cbc876a5cd29388319", resp.TransferID, "TransferID should be the id the venue sent")
	})
}
