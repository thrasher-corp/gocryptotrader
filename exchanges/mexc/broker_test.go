package mexc

import (
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestCreateBrokerSubAccount(t *testing.T) {
	t.Parallel()
	// Sends subAccount and note in the JSON body, as the broker docs require for virtualSubAccount.
	t.Run("request body", func(t *testing.T) {
		t.Parallel()
		var body []byte
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ = io.ReadAll(r.Body)
			_, _ = w.Write([]byte(`{}`))
		}))
		_, err := e.CreateBrokerSubAccount(t.Context(), &BrokerSubAccountCreationParams{SubAccount: "sub1", Note: "note1"})
		require.NoError(t, err, "CreateBrokerSubAccount must not error")
		assert.JSONEq(t, `{"subAccount":"sub1","note":"note1"}`, string(body), "the body should carry subAccount and note")
	})

	_, err := e.CreateBrokerSubAccount(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "a nil request must be rejected")
	_, err = e.CreateBrokerSubAccount(t.Context(), &BrokerSubAccountCreationParams{Note: "note"})
	require.ErrorIs(t, err, errInvalidSubAccountName, "a missing sub-account name must be rejected")
	_, err = e.CreateBrokerSubAccount(t.Context(), &BrokerSubAccountCreationParams{SubAccount: "sub1"})
	require.ErrorIs(t, err, errInvalidSubAccountNote, "a missing note must be rejected")

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		result, err := e.CreateBrokerSubAccount(t.Context(), &BrokerSubAccountCreationParams{SubAccount: "sub1", Note: "created by gct integration test"})
		require.NoError(t, err, "CreateBrokerSubAccount must not error")
		assert.NotNil(t, result, "CreateBrokerSubAccount should return a result")
	})
}

func TestGetBrokerAccountSubAccountList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetBrokerAccountSubAccountList(t.Context(), "my-subaccount-name", 10, 100)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSubAccountStatus(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubAccountStatus(t.Context(), "")
	require.ErrorIs(t, err, errInvalidSubAccountName)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetSubAccountStatus(t.Context(), "my-subaccount-name")
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCreateBrokerSubAccountAPIKey(t *testing.T) {
	t.Parallel()
	_, err := e.CreateBrokerSubAccountAPIKey(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	arg := &BrokerSubAccountAPIKeyParams{
		IP: []string{"127.0.0.1"},
	}
	_, err = e.CreateBrokerSubAccountAPIKey(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidSubAccountName)

	arg.SubAccount = "my-subaccount-name"
	_, err = e.CreateBrokerSubAccountAPIKey(t.Context(), arg)
	require.ErrorIs(t, err, errUnsupportedPermissionValue)

	arg.Permissions = []string{"SPOT_ACCOUNT_READ", "SPOT_ACCOUNT_WRITE"}
	_, err = e.CreateBrokerSubAccountAPIKey(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidSubAccountNote)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateAPIEndpoints)
	result, err := e.CreateBrokerSubAccountAPIKey(t.Context(), &BrokerSubAccountAPIKeyParams{
		SubAccount:  "my-subaccount-name",
		Permissions: []string{"SPOT_ACCOUNT_READ", "SPOT_ACCOUNT_WRITE"},
		Note:        "note-here",
	})
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetBrokerSubAccountAPIKey(t *testing.T) {
	t.Parallel()
	_, err := e.GetBrokerSubAccountAPIKey(t.Context(), "")
	require.ErrorIs(t, err, errInvalidSubAccountName)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetBrokerSubAccountAPIKey(t.Context(), "my-subaccount-name")
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestStringListMarshalJSON(t *testing.T) {
	t.Parallel()
	data := &struct {
		Data StringList `json:"data"`
	}{
		Data: []string{"SPOT_ACCOUNT_READ", "SPOT_ACCOUNT_WRITE"},
	}
	result, err := json.Marshal(data)
	require.NoError(t, err)
	assert.NotNil(t, result)
	assert.JSONEq(t, `{"data":"SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE"}`, string(result))
}

func TestDeleteBrokerAPIKeySubAccount(t *testing.T) {
	t.Parallel()
	_, err := e.DeleteBrokerAPIKeySubAccount(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.DeleteBrokerAPIKeySubAccount(t.Context(), &BrokerSubAccountAPIKeyDeletionParams{APIKey: "api-key-here"})
	require.ErrorIs(t, err, errInvalidSubAccountName)
	_, err = e.DeleteBrokerAPIKeySubAccount(t.Context(), &BrokerSubAccountAPIKeyDeletionParams{SubAccount: "sub-account-detail-here"})
	require.ErrorIs(t, err, errAPIKeyMissing)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateAPIEndpoints)
	result, err := e.DeleteBrokerAPIKeySubAccount(t.Context(), &BrokerSubAccountAPIKeyDeletionParams{})
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGenerateBrokerSubAccountDepositAddress(t *testing.T) {
	t.Parallel()
	// Sends coin and network in the JSON body, as the broker docs require for deposit/subAddress.
	t.Run("request body", func(t *testing.T) {
		t.Parallel()
		var body []byte
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ = io.ReadAll(r.Body)
			_, _ = w.Write([]byte(`{}`))
		}))
		_, err := e.GenerateBrokerSubAccountDepositAddress(t.Context(), &BrokerSubAccountDepositAddressCreationParams{Coin: currency.USDT, Network: "TRC20"})
		require.NoError(t, err, "GenerateBrokerSubAccountDepositAddress must not error")
		assert.JSONEq(t, `{"coin":"USDT","network":"TRC20"}`, string(body), "the body should carry coin and network")
	})

	_, err := e.GenerateBrokerSubAccountDepositAddress(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.GenerateBrokerSubAccountDepositAddress(t.Context(), &BrokerSubAccountDepositAddressCreationParams{Network: "ERC20"})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.GenerateBrokerSubAccountDepositAddress(t.Context(), &BrokerSubAccountDepositAddressCreationParams{Coin: currency.ETH})
	require.ErrorIs(t, err, errNetworkNameRequired)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		result, err := e.GenerateBrokerSubAccountDepositAddress(t.Context(), &BrokerSubAccountDepositAddressCreationParams{Coin: currency.ETH, Network: "ERC20"})
		require.NoError(t, err, "GenerateBrokerSubAccountDepositAddress must not error")
		assert.NotNil(t, result, "GenerateBrokerSubAccountDepositAddress should return a result")
	})
}

func TestGetBrokerSubAccountDepositAddress(t *testing.T) {
	t.Parallel()
	_, err := e.GetBrokerSubAccountDepositAddress(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetBrokerSubAccountDepositAddress(t.Context(), currency.BTC)
	skipIfAccountCannot(t, err)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSubAccountDepositHistory(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetSubAccountDepositHistory(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetSubAccountDepositHistory should refuse a nil request")
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *SubAccountDepositHistoryRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &SubAccountDepositHistoryRequest{Coin: currency.USDT, Status: "5", StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Limit: 50, Page: 2},
				want: url.Values{"coin": {"USDT"}, "status": {"5"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "limit": {"50"}, "page": {"2"}},
			},
			{
				name: "every field but the window",
				req:  &SubAccountDepositHistoryRequest{Coin: currency.USDT, Status: "5", Limit: 50, Page: 2},
				want: url.Values{"coin": {"USDT"}, "status": {"5"}, "limit": {"50"}, "page": {"2"}},
			},
			{
				name: "a start without an end",
				req:  &SubAccountDepositHistoryRequest{StartTime: requestFieldsStart},
				want: url.Values{"startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &SubAccountDepositHistoryRequest{EndTime: requestFieldsEnd},
				want: url.Values{"endTime": {"1793577600456"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetSubAccountDepositHistory(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/broker/capital/deposit/subHisrec", tc.want)
			})
		}
	})

	startTime, endTime := recentWindow()
	_, err := e.GetSubAccountDepositHistory(t.Context(), &SubAccountDepositHistoryRequest{Coin: currency.ETH, Status: "1", StartTime: endTime, EndTime: startTime, Page: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetSubAccountDepositHistory(t.Context(), &SubAccountDepositHistoryRequest{Coin: currency.ETH, Status: "1", StartTime: startTime, EndTime: endTime, Limit: 1, Page: 10})
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "GetSubAccountDepositHistory must not error")
		assert.NotNil(t, result, "GetSubAccountDepositHistory should return a result")
	})
}

func TestGetAllRecentSubAccountDepositHistory(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetAllRecentSubAccountDepositHistory(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetAllRecentSubAccountDepositHistory should refuse a nil request")
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *SubAccountDepositHistoryRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &SubAccountDepositHistoryRequest{Coin: currency.USDT, Status: "5", StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Limit: 50, Page: 2},
				want: url.Values{"coin": {"USDT"}, "status": {"5"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "limit": {"50"}, "page": {"2"}},
			},
			{
				name: "every field but the window",
				req:  &SubAccountDepositHistoryRequest{Coin: currency.USDT, Status: "5", Limit: 50, Page: 2},
				want: url.Values{"coin": {"USDT"}, "status": {"5"}, "limit": {"50"}, "page": {"2"}},
			},
			{
				name: "a start without an end",
				req:  &SubAccountDepositHistoryRequest{StartTime: requestFieldsStart},
				want: url.Values{"startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &SubAccountDepositHistoryRequest{EndTime: requestFieldsEnd},
				want: url.Values{"endTime": {"1793577600456"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetAllRecentSubAccountDepositHistory(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/broker/capital/deposit/subHisrec/getall", tc.want)
			})
		}
	})

	// Decodes the all-sub-accounts deposit history example MEXC documents, which names the sub-account and carries
	// the deposit's time and memo.
	t.Run("documented example decodes", func(t *testing.T) {
		t.Parallel()
		var d BrokerSubAccountDepositDetail
		require.NoError(t, json.Unmarshal([]byte(`{"subAccount":"2896a8a258b84b7fb27eb7f076dcd91c","amount":"4.990000000000000000000000000000","coin":"USDT-BSC","network":"BNB Smart Chain(BEP20)","status":5,"address":"0x08b65ab99e2576d5bf30f6553f55661af47329ce","txId":"0x8ac3ecac6e53201037dd6394697132ae2f9eef176274e4e7f87ac3005a72921a:68","unlockConfirm":"61","confirmTimes":"136","insertTime":1779361732000,"netWork":"BSC","memo":""}`), &d), "Unmarshal must not error")
		assert.Equal(t, "2896a8a258b84b7fb27eb7f076dcd91c", d.SubAccount, "SubAccount should name the sub-account the deposit went to")
		assert.Equal(t, int64(1779361732000), d.InsertTime.Time().UnixMilli(), "InsertTime should carry the deposit's time")
		assert.Empty(t, d.Memo, "Memo should carry the memo")
		assert.Equal(t, 4.99, d.Amount.Float64(), "Amount should be decoded")
		assert.Equal(t, "BNB Smart Chain(BEP20)", d.Network, "Network should carry the network's display name")
		assert.Equal(t, "BSC", d.NetWork, "NetWork should carry the network's identifier")
	})

	startTime, endTime := recentWindow()
	_, err := e.GetAllRecentSubAccountDepositHistory(t.Context(), &SubAccountDepositHistoryRequest{Coin: currency.ETH, Status: "1", StartTime: endTime, EndTime: startTime, Limit: 1, Page: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAllRecentSubAccountDepositHistory(t.Context(), &SubAccountDepositHistoryRequest{Coin: currency.ETH, Status: "1", StartTime: startTime, EndTime: endTime, Limit: 1, Page: 10})
		require.NoError(t, err, "GetAllRecentSubAccountDepositHistory must not error")
		assert.NotNil(t, result, "GetAllRecentSubAccountDepositHistory should return a result")
	})
}

func TestGetSubAccountDepositList(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.getSubAccountDepositList(t.Context(), nil, "broker/capital/deposit/subHisrec")
		assert.ErrorIs(t, err, common.ErrNilPointer, "getSubAccountDepositList should refuse a nil request")
	})
	t.Run("start after end is refused", func(t *testing.T) {
		t.Parallel()
		startTime, endTime := recentWindow()
		_, err := e.getSubAccountDepositList(t.Context(), &SubAccountDepositHistoryRequest{StartTime: endTime, EndTime: startTime}, "broker/capital/deposit/subHisrec")
		assert.ErrorIs(t, err, common.ErrStartAfterEnd, "getSubAccountDepositList should refuse a start after the end")
	})
	for _, path := range []string{"broker/capital/deposit/subHisrec", "broker/capital/deposit/subHisrec/getall"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			startTime := time.UnixMilli(1779361732000)
			testSentRequest(t, `[]`, func(ex *Exchange) error {
				_, err := ex.getSubAccountDepositList(t.Context(), &SubAccountDepositHistoryRequest{Coin: currency.USDT, Status: "5", StartTime: startTime, EndTime: startTime.Add(time.Hour), Limit: 50, Page: 2}, path)
				return err
			}, http.MethodGet, "/api/v3/"+path, url.Values{"coin": {"USDT"}, "status": {"5"}, "startTime": {"1779361732000"}, "endTime": {"1779365332000"}, "limit": {"50"}, "page": {"2"}})
		})
	}
}

func TestGetBrokerUniversalTransferHistory(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetBrokerUniversalTransferHistory(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetBrokerUniversalTransferHistory should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *BrokerUniversalTransferHistoryRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, FromAccount: "sub1", ToAccount: "sub2", StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Page: 2, Limit: 20},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "fromAccount": {"sub1"}, "toAccount": {"sub2"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "page": {"2"}, "limit": {"20"}},
			},
			{
				name: "every field but the window",
				req:  &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, FromAccount: "sub1", ToAccount: "sub2", Page: 2, Limit: 20},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "fromAccount": {"sub1"}, "toAccount": {"sub2"}, "page": {"2"}, "limit": {"20"}},
			},
			{
				name: "a start without an end",
				req:  &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, StartTime: requestFieldsStart},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, EndTime: requestFieldsEnd},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "endTime": {"1793577600456"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.GetBrokerUniversalTransferHistory(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/broker/sub-account/universalTransfer", tc.want)
			})
		}
	})

	startTime, endTime := recentWindow()
	for _, tc := range []struct {
		name string
		req  *BrokerUniversalTransferHistoryRequest
		err  error
	}{
		{
			name: "a request without account types is refused",
			req:  &BrokerUniversalTransferHistoryRequest{FromAccount: "test1@thrasher.io", ToAccount: "test2@thrasher.io", Limit: 10},
			err:  asset.ErrInvalidAsset,
		},
		{
			name: "a request without a source account type is refused",
			req:  &BrokerUniversalTransferHistoryRequest{ToAccountType: asset.Spot, FromAccount: "test1@thrasher.io", ToAccount: "test2@thrasher.io", Limit: 10},
			err:  asset.ErrInvalidAsset,
		},
		{
			name: "a request without a destination account type is refused",
			req:  &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Futures, FromAccount: "test1@thrasher.io", ToAccount: "test2@thrasher.io", StartTime: startTime, EndTime: endTime, Limit: 10},
			err:  asset.ErrInvalidAsset,
		},
		{
			name: "a start after the end is refused",
			req:  &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Futures, ToAccountType: asset.Spot, FromAccount: "test1@thrasher.io", ToAccount: "test2@thrasher.io", StartTime: endTime, EndTime: startTime, Page: 1, Limit: 100},
			err:  common.ErrStartAfterEnd,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).GetBrokerUniversalTransferHistory(t.Context(), tc.req)
			assert.ErrorIs(t, err, tc.err, "GetBrokerUniversalTransferHistory should refuse the request before sending it")
		})
	}

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetBrokerUniversalTransferHistory(t.Context(), &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, FromAccount: "test1@thrasher.io", ToAccount: "test2@thrasher.io", StartTime: startTime, EndTime: endTime, Page: 1, Limit: 10})
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "GetBrokerUniversalTransferHistory must not error")
		assert.NotNil(t, result, "GetBrokerUniversalTransferHistory should return a result")
	})
}
