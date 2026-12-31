package mexc

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// The replies below are the venue's documented broker examples, as no broker account was available to record live
// ones. Some fields the examples leave empty or out are filled, so that more fields' decoding is checked

func TestCreateBrokerSubAccount(t *testing.T) {
	t.Parallel()
	testRequestNames(t, &BrokerSubAccountCreationRequest{SubAccount: "1", Note: "2", Password: "3"}, `{"subAccount":"1","note":"2","password":"3"}`)
	// Sends subAccount and note in the JSON body, as the broker docs require for virtualSubAccount.
	t.Run("request body", func(t *testing.T) {
		t.Parallel()
		var body []byte
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ = io.ReadAll(r.Body)
			_, _ = w.Write([]byte(`{}`))
		}))
		_, err := e.CreateBrokerSubAccount(t.Context(), &BrokerSubAccountCreationRequest{SubAccount: "sub1", Note: "note1"})
		require.NoError(t, err, "CreateBrokerSubAccount must not error")
		assert.JSONEq(t, `{"subAccount":"sub1","note":"note1"}`, string(body), "the body should carry subAccount and note")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		// A sub-account name can be taken once only
		subAccount, note := "gct"+strconv.FormatInt(time.Now().UnixMilli(), 36), "created by gct integration test"
		before := time.Now()
		result, err := ex.CreateBrokerSubAccount(t.Context(), &BrokerSubAccountCreationRequest{SubAccount: subAccount, Note: note})
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "CreateBrokerSubAccount must not error")
		require.NotNil(t, result, "CreateBrokerSubAccount must return a result")
		assert.Equal(t, "0", result.Code, "the venue should answer code 0")
		require.Len(t, result.Data, 1, "the sub-account created must be returned")
		assert.Equal(t, subAccount, result.Data[0].SubAccount, "the sub-account asked for should be created")
		assert.Equal(t, note, result.Data[0].Note, "the note asked for should be kept")
		assert.WithinRange(t, result.Data[0].Timestamp.Time(), before.Add(-10*time.Second), time.Now().Add(10*time.Second), "the sub-account should be created at the time of the call")
	})

	_, err := e.CreateBrokerSubAccount(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "a nil request must be rejected")
	_, err = e.CreateBrokerSubAccount(t.Context(), &BrokerSubAccountCreationRequest{Note: "note"})
	require.ErrorIs(t, err, errInvalidSubAccountName, "a missing sub-account name must be rejected")
	_, err = e.CreateBrokerSubAccount(t.Context(), &BrokerSubAccountCreationRequest{SubAccount: "sub1"})
	require.ErrorIs(t, err, errInvalidSubAccountNote, "a missing note must be rejected")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "broker/sub-account/virtualSubAccount",
		body:   `{"subAccount":"mexc1","note":"1"}`,
		reply:  `{"code":"0","message":"","data":[{"subAccount":"mexc1","note":"1","timestamp":"1597026383085"}]}`,
	}), liveUnavailable)
	result, err := ex.CreateBrokerSubAccount(t.Context(), &BrokerSubAccountCreationRequest{SubAccount: "mexc1", Note: "1"})
	require.NoError(t, err, "CreateBrokerSubAccount must not error")
	exp := &BrokerSubAccounts{
		Code: "0",
		Data: []BrokerSubAccount{{SubAccount: "mexc1", Note: "1", Timestamp: types.Time(time.UnixMilli(1597026383085))}},
	}
	assert.Equal(t, exp, result, "CreateBrokerSubAccount should decode the sub-account created")
}

func TestGetBrokerAccountSubAccountList(t *testing.T) {
	t.Parallel()
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			subAccount  string
			page, limit uint64
			want        url.Values
		}{
			{name: "every field", subAccount: "my-subaccount-name", page: 10, limit: 100, want: url.Values{"subAccount": {"my-subaccount-name"}, "page": {"10"}, "limit": {"100"}}},
			{name: "no field", want: url.Values{}},
			{name: "a sub-account alone", subAccount: "my-subaccount-name", want: url.Values{"subAccount": {"my-subaccount-name"}}},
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
					_, err := ex.GetBrokerAccountSubAccountList(t.Context(), tc.subAccount, tc.page, tc.limit)
					return err
				}, http.MethodGet, "/api/v3/broker/sub-account/list", tc.want)
			})
		}
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "broker/sub-account/list",
		params: url.Values{"page": {"1"}, "limit": {"10"}},
		reply: `{"code":"0","message":"","data":[{"subAccount":"mexc1","note":"1","timestamp":"1597026383085"},` +
			`{"subAccount":"mexc2","note":"2","timestamp":"1597026383787"}]}`,
	}), liveReadOnly)
	result, err := ex.GetBrokerAccountSubAccountList(t.Context(), "", 1, 10)
	skipIfAccountCannot(t, err)
	require.NoError(t, err, "GetBrokerAccountSubAccountList must not error")
	if !mockTests {
		require.NotNil(t, result, "GetBrokerAccountSubAccountList must return a result")
		assert.Equal(t, "0", result.Code, "the venue should answer code 0")
		assert.LessOrEqual(t, len(result.Data), 10, "the venue should return at most the limit asked for")
		for _, s := range result.Data {
			assert.NotEmpty(t, s.SubAccount, "every sub-account should be named")
			assert.WithinRange(t, s.Timestamp.Time(), rebateMEXCOpened, time.Now(), "every sub-account should be created after MEXC opened and before the call")
		}
		return
	}
	exp := &BrokerSubAccounts{
		Code: "0",
		Data: []BrokerSubAccount{
			{SubAccount: "mexc1", Note: "1", Timestamp: types.Time(time.UnixMilli(1597026383085))},
			{SubAccount: "mexc2", Note: "2", Timestamp: types.Time(time.UnixMilli(1597026383787))},
		},
	}
	assert.Equal(t, exp, result, "GetBrokerAccountSubAccountList should decode every sub-account")
}

func TestGetSubAccountStatus(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		subAccount := liveBrokerSubAccount(t, ex)
		result, err := ex.GetSubAccountStatus(t.Context(), subAccount)
		require.NoError(t, err, "GetSubAccountStatus must not error")
		require.NotNil(t, result, "GetSubAccountStatus must return a result")
		assert.Contains(t, []string{"1", "2"}, result.Status, "the status should be one MEXC documents, 1 normal or 2 frozen")
	})

	_, err := e.GetSubAccountStatus(t.Context(), "")
	require.ErrorIs(t, err, errInvalidSubAccountName, "GetSubAccountStatus must refuse a request naming no sub-account")

	// The documented example carries a trailing comma, so the reply is built from the field table
	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "broker/sub-account/status",
		params: url.Values{"subAccount": {"mexc1"}},
		reply:  `{"status":"1"}`,
	}), liveUnavailable)
	result, err := ex.GetSubAccountStatus(t.Context(), "mexc1")
	require.NoError(t, err, "GetSubAccountStatus must not error")
	assert.Equal(t, &BrokerSubAccountStatus{Status: "1"}, result, "GetSubAccountStatus should decode the status")
}

func TestCreateBrokerSubAccountAPIKey(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		sharedtestvalues.SkipTestIfCredentialsUnset(t, ex, canManipulateAPIEndpoints)
		subAccount := liveBrokerSubAccount(t, ex)
		ctx := context.WithoutCancel(t.Context())
		before := time.Now()
		result, err := ex.CreateBrokerSubAccountAPIKey(t.Context(), &BrokerSubAccountAPIKeyCreationRequest{
			SubAccount:  subAccount,
			Permissions: []string{"SPOT_ACCOUNT_READ", "SPOT_ACCOUNT_WRITE"},
			Note:        "note-here",
		})
		require.NoError(t, err, "CreateBrokerSubAccountAPIKey must not error")
		require.NotNil(t, result, "CreateBrokerSubAccountAPIKey must return the key")
		t.Cleanup(func() {
			_, err := ex.DeleteBrokerAPIKeySubAccount(ctx, &BrokerSubAccountAPIKeyDeletionRequest{SubAccount: subAccount, APIKey: result.APIKey})
			assert.NoError(t, err, "DeleteBrokerAPIKeySubAccount should delete the key created")
		})
		assert.Equal(t, subAccount, result.SubAccount, "the key should be created for the sub-account asked for")
		assert.Equal(t, "SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE", result.Permissions, "the key should carry the permissions asked for")
		assert.Equal(t, "note-here", result.Note, "the key should carry the note asked for")
		assert.NotEmpty(t, result.APIKey, "the key should be returned")
		assert.NotEmpty(t, result.SecretKey, "the key's secret should be returned")
		assert.WithinRange(t, result.CreateTime.Time(), before.Add(-10*time.Second), time.Now().Add(10*time.Second), "the key should be created at the time of the call")
	})

	_, err := e.CreateBrokerSubAccountAPIKey(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CreateBrokerSubAccountAPIKey must refuse a nil request")
	arg := &BrokerSubAccountAPIKeyCreationRequest{
		IP: []string{"127.0.0.1"},
	}
	_, err = e.CreateBrokerSubAccountAPIKey(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidSubAccountName, "CreateBrokerSubAccountAPIKey must refuse a request naming no sub-account")

	arg.SubAccount = "my-subaccount-name"
	_, err = e.CreateBrokerSubAccountAPIKey(t.Context(), arg)
	require.ErrorIs(t, err, errUnsupportedPermissionValue, "CreateBrokerSubAccountAPIKey must refuse a request without permissions")

	arg.Permissions = []string{"SPOT_ACCOUNT_READ", "SPOT_ACCOUNT_WRITE"}
	_, err = e.CreateBrokerSubAccountAPIKey(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidSubAccountNote, "CreateBrokerSubAccountAPIKey must refuse a request without a note")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "broker/sub-account/apiKey",
		body:   `{"subAccount":"4Eb8rPPhpsAL","permissions":"SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE","ip":"1.1.1.1,2.2.2.2","note":"note2"}`,
		reply: `{"subAccount":"4Eb8rPPhpsAL","permissions":"SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE","note":"note2",` +
			`"apiKey":"mx0npKfh57kEEVmyLa","secretKey":"51f38875ebe0475dad6236783a95cc19","ip":"1.1.1.1,2.2.2.2","createTime":1646291300120}`,
	}), liveUnavailable)
	result, err := ex.CreateBrokerSubAccountAPIKey(t.Context(), &BrokerSubAccountAPIKeyCreationRequest{
		SubAccount:  "4Eb8rPPhpsAL",
		Permissions: []string{"SPOT_ACCOUNT_READ", "SPOT_ACCOUNT_WRITE"},
		IP:          []string{"1.1.1.1", "2.2.2.2"},
		Note:        "note2",
	})
	require.NoError(t, err, "CreateBrokerSubAccountAPIKey must not error")
	exp := &BrokerSubAccountAPIKey{
		SubAccount:  "4Eb8rPPhpsAL",
		Permissions: "SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE",
		Note:        "note2",
		APIKey:      "mx0npKfh57kEEVmyLa",
		SecretKey:   "51f38875ebe0475dad6236783a95cc19",
		CreateTime:  types.Time(time.UnixMilli(1646291300120)),
		IP:          "1.1.1.1,2.2.2.2",
	}
	assert.Equal(t, exp, result, "CreateBrokerSubAccountAPIKey should decode every field")
}

func TestGetBrokerSubAccountAPIKey(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		subAccount := liveBrokerSubAccount(t, ex)
		result, err := ex.GetBrokerSubAccountAPIKey(t.Context(), subAccount)
		require.NoError(t, err, "GetBrokerSubAccountAPIKey must not error")
		require.NotNil(t, result, "GetBrokerSubAccountAPIKey must return a result")
		for _, key := range result.SubAccount {
			require.NotNil(t, key, "a key must not be null")
			assert.NotEmpty(t, key.APIKey, "every key should be returned")
			assert.NotEmpty(t, key.Permissions, "every key should carry its permissions")
			assert.WithinRange(t, key.CreateTime.Time(), rebateMEXCOpened, time.Now(), "every key should be created after MEXC opened and before the call")
			if key.IP == "" {
				continue
			}
			for ip := range strings.SplitSeq(key.IP, ",") {
				_, err := netip.ParseAddr(strings.TrimSpace(ip))
				assert.NoErrorf(t, err, "the key's linked address %q should be an IP address", ip)
			}
		}
	})

	_, err := e.GetBrokerSubAccountAPIKey(t.Context(), "")
	require.ErrorIs(t, err, errInvalidSubAccountName, "GetBrokerSubAccountAPIKey must refuse a request naming no sub-account")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "broker/sub-account/apiKey",
		params: url.Values{"subAccount": {"mexc1"}},
		reply: `{"subAccount":[{"note":"v5","apiKey":"arg13sdfgs","permissions":"SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE",` +
			`"ip":"1.1.1.1,2.2.2.2","creatTime":1597026383085},{"note":"v5.1","apiKey":"arg13sdfgs","permissions":"read_only",` +
			`"ip":"1.1.1.1,2.2.2.2","creatTime":1597026383085}]}`,
	}), liveUnavailable)
	result, err := ex.GetBrokerSubAccountAPIKey(t.Context(), "mexc1")
	require.NoError(t, err, "GetBrokerSubAccountAPIKey must not error")
	exp := &BrokerSubAccountAPIKeys{SubAccount: []*BrokerSubAccountAPIKey{
		{
			Note:        "v5",
			APIKey:      "arg13sdfgs",
			Permissions: "SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE",
			IP:          "1.1.1.1,2.2.2.2",
			CreateTime:  types.Time(time.UnixMilli(1597026383085)),
		},
		{
			Note:        "v5.1",
			APIKey:      "arg13sdfgs",
			Permissions: "read_only",
			IP:          "1.1.1.1,2.2.2.2",
			CreateTime:  types.Time(time.UnixMilli(1597026383085)),
		},
	}}
	assert.Equal(t, exp, result, "GetBrokerSubAccountAPIKey should decode every field of the documented example")
}

func TestBrokerSubAccountAPIKeyUnmarshalJSON(t *testing.T) {
	t.Parallel()
	created := types.Time(time.UnixMilli(1646291300120))
	for _, tc := range []struct {
		name string
		data string
		exp  BrokerSubAccountAPIKey
	}{
		{name: "createTime", data: `{"apiKey":"key","createTime":1646291300120}`, exp: BrokerSubAccountAPIKey{APIKey: "key", CreateTime: created}},
		{name: "creatTime", data: `{"apiKey":"key","creatTime":1646291300120}`, exp: BrokerSubAccountAPIKey{APIKey: "key", CreateTime: created}},
		{name: "createTime ahead of creatTime", data: `{"createTime":1646291300120,"creatTime":1597026383085}`, exp: BrokerSubAccountAPIKey{CreateTime: created}},
		{name: "no creation time", data: `{"apiKey":"key","note":"v5"}`, exp: BrokerSubAccountAPIKey{APIKey: "key", Note: "v5"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key := BrokerSubAccountAPIKey{SubAccount: "held", CreateTime: types.Time(time.UnixMilli(1))}
			require.NoError(t, json.Unmarshal([]byte(tc.data), &key), "Unmarshal must not error")
			assert.Equal(t, tc.exp, key, "the key should hold the decoded fields only")
		})
	}
	t.Run("a malformed creatTime", func(t *testing.T) {
		t.Parallel()
		var key BrokerSubAccountAPIKey
		assert.Error(t, json.Unmarshal([]byte(`{"creatTime":"yesterday"}`), &key), "Unmarshal should refuse a creatTime that is no time")
	})
}

func TestStringListMarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		list StringList
		exp  string
	}{
		{name: "two permissions", list: StringList{"SPOT_ACCOUNT_READ", "SPOT_ACCOUNT_WRITE"}, exp: `{"data":"SPOT_ACCOUNT_READ,SPOT_ACCOUNT_WRITE"}`},
		{name: "one permission", list: StringList{"SPOT_ACCOUNT_READ"}, exp: `{"data":"SPOT_ACCOUNT_READ"}`},
		{name: "an empty list", list: StringList{}, exp: `{"data":""}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := json.Marshal(&struct {
				Data StringList `json:"data"`
			}{Data: tc.list})
			require.NoError(t, err, "Marshal must not error")
			assert.JSONEq(t, tc.exp, string(result), "the list should marshal as one comma-separated string")
		})
	}
}

func TestDeleteBrokerAPIKeySubAccount(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		sharedtestvalues.SkipTestIfCredentialsUnset(t, ex, canManipulateAPIEndpoints)
		subAccount := liveBrokerSubAccount(t, ex)
		key, err := ex.CreateBrokerSubAccountAPIKey(t.Context(), &BrokerSubAccountAPIKeyCreationRequest{
			SubAccount:  subAccount,
			Permissions: []string{"SPOT_ACCOUNT_READ"},
			Note:        "deleted by gct integration test",
		})
		require.NoError(t, err, "CreateBrokerSubAccountAPIKey must create a key to delete")
		require.NotNil(t, key, "CreateBrokerSubAccountAPIKey must return the key to delete")
		result, err := ex.DeleteBrokerAPIKeySubAccount(t.Context(), &BrokerSubAccountAPIKeyDeletionRequest{SubAccount: subAccount, APIKey: key.APIKey})
		require.NoError(t, err, "DeleteBrokerAPIKeySubAccount must not error")
		assert.Equal(t, subAccount, result, "the sub-account whose key was deleted should be returned")
	})

	unsent := newUnsentTestExchange(t)
	_, err := unsent.DeleteBrokerAPIKeySubAccount(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "DeleteBrokerAPIKeySubAccount must refuse a nil request before sending it")
	_, err = unsent.DeleteBrokerAPIKeySubAccount(t.Context(), &BrokerSubAccountAPIKeyDeletionRequest{})
	require.ErrorIs(t, err, errInvalidSubAccountName, "DeleteBrokerAPIKeySubAccount must refuse an empty request before sending it")
	_, err = unsent.DeleteBrokerAPIKeySubAccount(t.Context(), &BrokerSubAccountAPIKeyDeletionRequest{APIKey: "api-key-here"})
	require.ErrorIs(t, err, errInvalidSubAccountName, "DeleteBrokerAPIKeySubAccount must refuse a request naming no sub-account before sending it")
	_, err = unsent.DeleteBrokerAPIKeySubAccount(t.Context(), &BrokerSubAccountAPIKeyDeletionRequest{SubAccount: "sub-account-detail-here"})
	require.ErrorIs(t, err, errAPIKeyMissing, "DeleteBrokerAPIKeySubAccount must refuse a request naming no API key before sending it")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodDelete,
		path:   "broker/sub-account/apiKey",
		body:   `{"subAccount":"mexc1","apiKey":"arg13sdfgs"}`,
		reply:  `{"subAccount":"mexc1"}`,
	}), liveUnavailable)
	result, err := ex.DeleteBrokerAPIKeySubAccount(t.Context(), &BrokerSubAccountAPIKeyDeletionRequest{SubAccount: "mexc1", APIKey: "arg13sdfgs"})
	require.NoError(t, err, "DeleteBrokerAPIKeySubAccount must not error")
	assert.Equal(t, "mexc1", result, "DeleteBrokerAPIKeySubAccount should return the sub-account the reply names")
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
		_, err := e.GenerateBrokerSubAccountDepositAddress(t.Context(), &BrokerSubAccountDepositAddressCreationRequest{Coin: currency.USDT, Network: "TRC20"})
		require.NoError(t, err, "GenerateBrokerSubAccountDepositAddress must not error")
		assert.JSONEq(t, `{"coin":"USDT","network":"TRC20"}`, string(body), "the body should carry coin and network")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		result, err := ex.GenerateBrokerSubAccountDepositAddress(t.Context(), &BrokerSubAccountDepositAddressCreationRequest{Coin: currency.ETH, Network: "ERC20"})
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "GenerateBrokerSubAccountDepositAddress must not error")
		require.NotNil(t, result, "GenerateBrokerSubAccountDepositAddress must return the address")
		assert.True(t, result.Coin.Equal(currency.ETH), "the address should be for the coin asked for")
		assert.NotEmpty(t, result.Network, "the address should name its network")
		assert.Regexp(t, `^0x[0-9A-Fa-f]{40}$`, result.Address, "an ERC20 deposit address should be an Ethereum address")
	})

	_, err := e.GenerateBrokerSubAccountDepositAddress(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GenerateBrokerSubAccountDepositAddress must refuse a nil request")
	_, err = e.GenerateBrokerSubAccountDepositAddress(t.Context(), &BrokerSubAccountDepositAddressCreationRequest{Network: "ERC20"})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GenerateBrokerSubAccountDepositAddress must refuse a request naming no coin")
	_, err = e.GenerateBrokerSubAccountDepositAddress(t.Context(), &BrokerSubAccountDepositAddressCreationRequest{Coin: currency.ETH})
	require.ErrorIs(t, err, errNetworkNameRequired, "GenerateBrokerSubAccountDepositAddress must refuse a request naming no network")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "broker/capital/deposit/subAddress",
		body:   `{"coin":"USDT","network":"ERC-20"}`,
		reply:  `{"address":"TDunhSa7jkTNuKrusUTU1MUHtqXoBPKETV","coin":"USDT","network":"ERC-20","memo":""}`,
	}), liveUnavailable)
	result, err := ex.GenerateBrokerSubAccountDepositAddress(t.Context(), &BrokerSubAccountDepositAddressCreationRequest{Coin: currency.USDT, Network: "ERC-20"})
	require.NoError(t, err, "GenerateBrokerSubAccountDepositAddress must not error")
	exp := &BrokerSubAccountDepositAddress{Address: "TDunhSa7jkTNuKrusUTU1MUHtqXoBPKETV", Coin: currency.USDT, Network: "ERC-20"}
	assert.Equal(t, exp, result, "GenerateBrokerSubAccountDepositAddress should decode every field")
}

func TestGetBrokerSubAccountDepositAddress(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetBrokerSubAccountDepositAddress(t.Context(), currency.BTC)
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "GetBrokerSubAccountDepositAddress must not error")
		for _, a := range result {
			require.NotNil(t, a, "an address must not be null")
			assert.True(t, a.Coin.Equal(currency.BTC), "every address should be for the coin asked for")
			assert.NotEmpty(t, a.Network, "every address should name its network")
			assert.NotEmpty(t, a.Address, "every address should be returned")
		}
	})

	_, err := e.GetBrokerSubAccountDepositAddress(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetBrokerSubAccountDepositAddress must refuse a request naming no coin")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "broker/capital/deposit/subAddress",
		params: url.Values{"coin": {"USDT"}},
		reply: `[{"address":"TDunhSa7jkTNuKrusUTU1MUHtqXoBPKETV","coin":"USDT","network":"ERC-20","memo":""},` +
			`{"address":"TDunhSa7jkTNuKrusUTU1MUHtqXoBPKETV","coin":"USDT","network":"TRC-20","memo":"20361"}]`,
	}), liveUnavailable)
	result, err := ex.GetBrokerSubAccountDepositAddress(t.Context(), currency.USDT)
	require.NoError(t, err, "GetBrokerSubAccountDepositAddress must not error")
	exp := []*BrokerSubAccountDepositAddress{
		{Address: "TDunhSa7jkTNuKrusUTU1MUHtqXoBPKETV", Coin: currency.USDT, Network: "ERC-20"},
		{Address: "TDunhSa7jkTNuKrusUTU1MUHtqXoBPKETV", Coin: currency.USDT, Network: "TRC-20", Memo: "20361"},
	}
	assert.Equal(t, exp, result, "GetBrokerSubAccountDepositAddress should decode every address")
}

var subAccountDepositRequestCases = []struct {
	name string
	req  SubAccountDepositHistoryRequest
	want url.Values
}{
	{
		name: "every field",
		req:  SubAccountDepositHistoryRequest{Coin: currency.USDT, Status: "5", StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Limit: 50, Page: 2},
		want: url.Values{"coin": {"USDT"}, "status": {"5"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "limit": {"50"}, "page": {"2"}},
	},
	{
		name: "every field but the window",
		req:  SubAccountDepositHistoryRequest{Coin: currency.USDT, Status: "5", Limit: 50, Page: 2},
		want: url.Values{"coin": {"USDT"}, "status": {"5"}, "limit": {"50"}, "page": {"2"}},
	},
	{
		name: "a start without an end",
		req:  SubAccountDepositHistoryRequest{StartTime: requestFieldsStart},
		want: url.Values{"startTime": {"1793491200123"}},
	},
	{
		name: "an end without a start",
		req:  SubAccountDepositHistoryRequest{EndTime: requestFieldsEnd},
		want: url.Values{"endTime": {"1793577600456"}},
	},
	{name: "a limit alone", req: SubAccountDepositHistoryRequest{Limit: 1}, want: url.Values{"limit": {"1"}}},
	{
		name: "a limit and page beyond the largest int64",
		req:  SubAccountDepositHistoryRequest{Limit: 1 << 63, Page: math.MaxUint64},
		want: url.Values{"limit": {"9223372036854775808"}, "page": {"18446744073709551615"}},
	},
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
		for _, tc := range subAccountDepositRequestCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetSubAccountDepositHistory(t.Context(), &tc.req)
					return err
				}, http.MethodGet, "/api/v3/broker/capital/deposit/subHisrec", tc.want)
			})
		}
	})

	startTime, endTime := recentWindow()
	_, err := e.GetSubAccountDepositHistory(t.Context(), &SubAccountDepositHistoryRequest{Coin: currency.ETH, Status: "1", StartTime: endTime, EndTime: startTime, Page: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetSubAccountDepositHistory must refuse a start after the end")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetSubAccountDepositHistory(ctx, &SubAccountDepositHistoryRequest{StartTime: start, EndTime: end})
		return err
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetSubAccountDepositHistory(t.Context(), &SubAccountDepositHistoryRequest{Coin: currency.ETH, Status: "1", StartTime: startTime, EndTime: endTime, Limit: 1, Page: 10})
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "GetSubAccountDepositHistory must not error")
		assert.LessOrEqual(t, len(result), 1, "the venue should return at most the limit asked for")
		for _, d := range result {
			require.NotNil(t, d, "a deposit must not be null")
			assert.True(t, d.Coin.Equal(currency.ETH), "every deposit should be of the coin asked for")
			assert.Equal(t, 1.0, d.Status.Float64(), "every deposit should be in the status asked for")
			assert.WithinRange(t, d.InsertTime.Time(), startTime, endTime, "every deposit should fall inside the window asked for")
			assert.Positive(t, d.Amount.Float64(), "every deposit should carry an amount")
		}
	})

	// The documented example leaves each status out, so the reply sends 5, as a string as the field table has it
	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "broker/capital/deposit/subHisrec",
		params: url.Values{"status": {"5"}, "startTime": {"1767204283384"}, "endTime": {"1767204403384"}, "limit": {"20"}, "page": {"1"}},
		reply: `[{"amount":"0.00999800","coin":"PAXG","network":"ETH","status":"5","address":"0x788cabe9236ce061e5a892e1a595a81fc8d62c",` +
			`"addressTag":"","txId":"0xaad4654a3234aa6118af9b4b335f5aec360b2394721c019b5d1e75328b09f3","unlockConfirm":"12",` +
			`"confirmTimes":"7","insertTime":1659513342000,"memo":"xxyy1122"},{"amount":"0.50000000","coin":"IOTA","network":"IOTA",` +
			`"status":"5","address":"SIZ9VLMHWATXKV99LH99CIGFJFUMLEVZVNNZXRJJVWBPHYWPPBOSDORZ9EQSHCZAMPVAPGFYQAUUV9DROOXJLNW",` +
			`"addressTag":"ttzz1122","txId":"ESBFVQUTPIWQNJSPXFNHNYHSQNTGKRVBQWTAXCDWOAKDKYWPTVG9BGXNVNKTLEJGESAVXIKIZ9999",` +
			`"unlockConfirm":"12","confirmTimes":"7","insertTime":1659513352000,"memo":"ttzz1122"}]`,
	}), liveUnavailable)
	result, err := ex.GetSubAccountDepositHistory(t.Context(), &SubAccountDepositHistoryRequest{Status: "5", StartTime: startTime, EndTime: endTime, Limit: 20, Page: 1})
	require.NoError(t, err, "GetSubAccountDepositHistory must not error")
	exp := []*BrokerSubAccountDepositDetail{
		{
			Coin:          currency.PAXG,
			Network:       "ETH",
			Address:       "0x788cabe9236ce061e5a892e1a595a81fc8d62c",
			TransactionID: "0xaad4654a3234aa6118af9b4b335f5aec360b2394721c019b5d1e75328b09f3",
			UnlockConfirm: "12",
			Amount:        0.009998,
			Status:        5,
			ConfirmTimes:  7,
			InsertTime:    types.Time(time.UnixMilli(1659513342000)),
			Memo:          "xxyy1122",
		},
		{
			Coin:          currency.IOTA,
			Network:       "IOTA",
			Address:       "SIZ9VLMHWATXKV99LH99CIGFJFUMLEVZVNNZXRJJVWBPHYWPPBOSDORZ9EQSHCZAMPVAPGFYQAUUV9DROOXJLNW",
			AddressTag:    "ttzz1122",
			TransactionID: "ESBFVQUTPIWQNJSPXFNHNYHSQNTGKRVBQWTAXCDWOAKDKYWPTVG9BGXNVNKTLEJGESAVXIKIZ9999",
			UnlockConfirm: "12",
			Amount:        0.5,
			Status:        5,
			ConfirmTimes:  7,
			InsertTime:    types.Time(time.UnixMilli(1659513352000)),
			Memo:          "ttzz1122",
		},
	}
	assert.Equal(t, exp, result, "GetSubAccountDepositHistory should decode every field")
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
		for _, tc := range subAccountDepositRequestCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetAllRecentSubAccountDepositHistory(t.Context(), &tc.req)
					return err
				}, http.MethodGet, "/api/v3/broker/capital/deposit/subHisrec/getall", tc.want)
			})
		}
	})

	// The all-sub-accounts deposit history example MEXC documents, which names the sub-account and carries the
	// deposit's time and memo.
	const documented = `{"subAccount":"2896a8a258b84b7fb27eb7f076dcd91c","amount":"4.990000000000000000000000000000","coin":"USDT-BSC",` +
		`"network":"BNB Smart Chain(BEP20)","status":5,"address":"0x08b65ab99e2576d5bf30f6553f55661af47329ce",` +
		`"txId":"0x8ac3ecac6e53201037dd6394697132ae2f9eef176274e4e7f87ac3005a72921a:68","unlockConfirm":"61","confirmTimes":"136",` +
		`"insertTime":1779361732000,"netWork":"BSC","memo":""}`
	documentedDeposit := &BrokerSubAccountDepositDetail{
		SubAccount:    "2896a8a258b84b7fb27eb7f076dcd91c",
		Coin:          currency.NewCode("USDT-BSC"),
		Network:       "BNB Smart Chain(BEP20)",
		NetWork:       "BSC",
		Address:       "0x08b65ab99e2576d5bf30f6553f55661af47329ce",
		TransactionID: "0x8ac3ecac6e53201037dd6394697132ae2f9eef176274e4e7f87ac3005a72921a:68",
		UnlockConfirm: "61",
		Amount:        4.99,
		Status:        5,
		ConfirmTimes:  136,
		InsertTime:    types.Time(time.UnixMilli(1779361732000)),
	}
	t.Run("documented example decodes", func(t *testing.T) {
		t.Parallel()
		var d BrokerSubAccountDepositDetail
		require.NoError(t, json.Unmarshal([]byte(documented), &d), "Unmarshal must not error")
		assert.Equal(t, documentedDeposit, &d, "the documented example should decode every field, the network's display name and identifier apart")
	})

	startTime, endTime := recentWindow()
	_, err := e.GetAllRecentSubAccountDepositHistory(t.Context(), &SubAccountDepositHistoryRequest{Coin: currency.ETH, Status: "1", StartTime: endTime, EndTime: startTime, Limit: 1, Page: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAllRecentSubAccountDepositHistory must refuse a start after the end")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetAllRecentSubAccountDepositHistory(ctx, &SubAccountDepositHistoryRequest{StartTime: start, EndTime: end})
		return err
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetAllRecentSubAccountDepositHistory(t.Context(), &SubAccountDepositHistoryRequest{Coin: currency.ETH, Status: "1", StartTime: startTime, EndTime: endTime, Limit: 1, Page: 10})
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "GetAllRecentSubAccountDepositHistory must not error")
		assert.LessOrEqual(t, len(result), 1, "the venue should return at most the limit asked for")
		for _, d := range result {
			require.NotNil(t, d, "a deposit must not be null")
			assert.NotEmpty(t, d.SubAccount, "every deposit should name its sub-account")
			// The venue may suffix a coin with its network here, as USDT-BSC in the documented example
			assert.Truef(t, d.Coin.Equal(currency.ETH) || strings.HasPrefix(d.Coin.String(), "ETH-"), "deposit coin %s should be the coin asked for", d.Coin)
			assert.Equal(t, 1.0, d.Status.Float64(), "every deposit should be in the status asked for")
			assert.WithinRange(t, d.InsertTime.Time(), startTime, endTime, "every deposit should fall inside the window asked for")
			assert.Positive(t, d.Amount.Float64(), "every deposit should carry an amount")
		}
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "broker/capital/deposit/subHisrec/getall",
		params: url.Values{"status": {"5"}, "startTime": {"1767204283384"}, "endTime": {"1767204403384"}, "limit": {"100"}, "page": {"1"}},
		reply:  `[` + documented + `]`,
	}), liveUnavailable)
	result, err := ex.GetAllRecentSubAccountDepositHistory(t.Context(), &SubAccountDepositHistoryRequest{Status: "5", StartTime: startTime, EndTime: endTime, Limit: 100, Page: 1})
	require.NoError(t, err, "GetAllRecentSubAccountDepositHistory must not error")
	assert.Equal(t, []*BrokerSubAccountDepositDetail{documentedDeposit}, result, "GetAllRecentSubAccountDepositHistory should decode every field")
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
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.getSubAccountDepositList(ctx, &SubAccountDepositHistoryRequest{StartTime: start, EndTime: end}, "broker/capital/deposit/subHisrec")
		return err
	})
	startTime := time.UnixMilli(1779361732000)
	for name, tc := range map[string]struct {
		req  *SubAccountDepositHistoryRequest
		want url.Values
	}{
		"every field": {
			&SubAccountDepositHistoryRequest{Coin: currency.USDT, Status: "5", StartTime: startTime, EndTime: startTime.Add(time.Hour), Limit: 50, Page: 2},
			url.Values{"coin": {"USDT"}, "status": {"5"}, "startTime": {"1779361732000"}, "endTime": {"1779365332000"}, "limit": {"50"}, "page": {"2"}},
		},
		"a coin alone":   {&SubAccountDepositHistoryRequest{Coin: currency.USDT}, url.Values{"coin": {"USDT"}}},
		"a status alone": {&SubAccountDepositHistoryRequest{Status: "5"}, url.Values{"status": {"5"}}},
		"a page alone":   {&SubAccountDepositHistoryRequest{Page: 2}, url.Values{"page": {"2"}}},
	} {
		for _, path := range []string{"broker/capital/deposit/subHisrec", "broker/capital/deposit/subHisrec/getall"} {
			t.Run(name+" sent to "+path, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.getSubAccountDepositList(t.Context(), tc.req, path)
					return err
				}, http.MethodGet, "/api/v3/"+path, tc.want)
			})
		}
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
				req:  &BrokerUniversalTransferHistoryRequest{ClientTransactionID: "c0ffee42", FromAccountType: asset.Spot, ToAccountType: asset.Futures, FromAccount: "sub1", ToAccount: "sub2", StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Page: 2, Limit: 20},
				want: url.Values{"clientTranId": {"c0ffee42"}, "fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "fromAccount": {"sub1"}, "toAccount": {"sub2"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "page": {"2"}, "limit": {"20"}},
			},
			{
				name: "a client transaction ID",
				req:  &BrokerUniversalTransferHistoryRequest{ClientTransactionID: "c0ffee42", FromAccountType: asset.Spot, ToAccountType: asset.Futures},
				want: url.Values{"clientTranId": {"c0ffee42"}, "fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}},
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
			{
				name: "a source account alone",
				req:  &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, FromAccount: "sub1"},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "fromAccount": {"sub1"}},
			},
			{
				name: "a destination account alone",
				req:  &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, ToAccount: "sub2"},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "toAccount": {"sub2"}},
			},
			{
				name: "a page alone",
				req:  &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, Page: 2},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "page": {"2"}},
			},
			{
				name: "a destination account and a limit",
				req:  &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, ToAccount: "sub2", Limit: 1},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "toAccount": {"sub2"}, "limit": {"1"}},
			},
			{
				name: "a page and limit beyond the largest int64",
				req:  &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, Page: math.MaxUint64, Limit: 1 << 63},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "page": {"18446744073709551615"}, "limit": {"9223372036854775808"}},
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
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetBrokerUniversalTransferHistory(ctx, &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Futures, ToAccountType: asset.Spot, StartTime: start, EndTime: end})
		return err
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetBrokerUniversalTransferHistory(t.Context(), &BrokerUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, FromAccount: "test1@thrasher.io", ToAccount: "test2@thrasher.io", StartTime: startTime, EndTime: endTime, Page: 1, Limit: 10})
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "GetBrokerUniversalTransferHistory must not error")
		require.NotNil(t, result, "GetBrokerUniversalTransferHistory must return a result")
		assert.LessOrEqual(t, len(result.Result), 10, "the venue should return at most the limit asked for")
		assert.GreaterOrEqual(t, result.TotalCount, uint64(len(result.Result)), "the total should count at least the transfers returned")
		for _, transfer := range result.Result {
			require.NotNil(t, transfer, "a transfer must not be null")
			assert.Equal(t, "test1@thrasher.io", transfer.FromAccount, "every transfer should come from the account asked for")
			assert.Equal(t, "test2@thrasher.io", transfer.ToAccount, "every transfer should go to the account asked for")
			assert.Equal(t, "SPOT", transfer.FromAccountType, "every transfer should come from the account type asked for")
			assert.Contains(t, []string{"FUTURE", "FUTURES"}, transfer.ToAccountType, "every transfer should go to the account type asked for")
			assert.WithinRange(t, transfer.Timestamp.Time(), startTime, endTime, "every transfer should fall inside the window asked for")
			assert.Positive(t, transfer.Amount.Float64(), "every transfer should carry an amount")
		}
	})

	// The documented example is a bare list of transfers, while the method decodes an object holding the list and its
	// total, so the reply wraps the documented transfers in one
	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "broker/sub-account/universalTransfer",
		params: url.Values{
			"fromAccountType": {"SPOT"},
			"toAccountType":   {"FUTURES"},
			"fromAccount":     {"master@test.com"},
			"toAccount":       {"subaccount1@test.com"},
			"startTime":       {"1767204283384"},
			"endTime":         {"1767204403384"},
			"page":            {"1"},
			"limit":           {"10"},
		},
		reply: `{"result":[{"tranId":"11945860693","fromAccount":"master@test.com","toAccount":"subaccount1@test.com",` +
			`"clientTranId":"test","asset":"BTC","amount":"0.1","fromAccountType":"SPOT","toAccountType":"FUTURE",` +
			`"fromSymbol":"SPOT","toSymbol":"FUTURE","status":"SUCCESS","timestamp":1544433325000},{"tranId":"11945860693",` +
			`"fromAccount":"master@test.com","toAccount":"subaccount1@test.com","clientTranId":"test","asset":"BTC",` +
			`"amount":"0.1","fromAccountType":"SPOT","toAccountType":"FUTURE","fromSymbol":"SPOT","toSymbol":"FUTURE",` +
			`"status":"SUCCESS","timestamp":1544433325000}],"totalCount":2}`,
	}), liveUnavailable)
	result, err := ex.GetBrokerUniversalTransferHistory(t.Context(), &BrokerUniversalTransferHistoryRequest{
		FromAccountType: asset.Spot,
		ToAccountType:   asset.Futures,
		FromAccount:     "master@test.com",
		ToAccount:       "subaccount1@test.com",
		StartTime:       startTime,
		EndTime:         endTime,
		Page:            1,
		Limit:           10,
	})
	require.NoError(t, err, "GetBrokerUniversalTransferHistory must not error")
	transfer := &BrokerAssetTransfer{
		TransactionID:       "11945860693",
		FromAccount:         "master@test.com",
		ToAccount:           "subaccount1@test.com",
		ClientTransactionID: "test",
		Asset:               currency.BTC,
		FromAccountType:     "SPOT",
		ToAccountType:       "FUTURE",
		FromSymbol:          "SPOT",
		ToSymbol:            "FUTURE",
		Status:              "SUCCESS",
		Amount:              0.1,
		Timestamp:           types.Time(time.UnixMilli(1544433325000)),
	}
	exp := &BrokerUniversalTransferHistory{Result: []*BrokerAssetTransfer{transfer, transfer}, TotalCount: 2}
	assert.Equal(t, exp, result, "GetBrokerUniversalTransferHistory should decode every transfer and the total")
}

// liveBrokerSubAccount returns a sub-account of the live broker account, for a live case reading or changing one, and
// skips when the account holds none
func liveBrokerSubAccount(t *testing.T, ex *Exchange) string {
	t.Helper()
	subAccounts, err := ex.GetBrokerAccountSubAccountList(t.Context(), "", 1, 1)
	skipIfAccountCannot(t, err)
	require.NoError(t, err, "GetBrokerAccountSubAccountList must not error")
	require.NotNil(t, subAccounts, "GetBrokerAccountSubAccountList must return a result")
	if len(subAccounts.Data) == 0 {
		t.Skip("the broker account holds no sub-account")
	}
	return subAccounts.Data[0].SubAccount
}
