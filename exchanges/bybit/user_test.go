package bybit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestSignAgreement(t *testing.T) {
	t.Parallel()
	err := e.SignAgreement(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SignAgreement must reject a nil request")
	err = e.SignAgreement(t.Context(), &SignAgreementRequest{})
	require.ErrorIs(t, err, errAgreementCategoryRequired, "SignAgreement must reject a missing category")
	requireRefusal(t, func(ex *Exchange) error { return ex.SignAgreement(t.Context(), &SignAgreementRequest{CategoryV2: 2}) })

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	require.NoError(t, e.SignAgreement(t.Context(), &SignAgreementRequest{CategoryV2: 2}), "SignAgreement must not error with categoryV2")
	require.NoError(t, e.SignAgreement(t.Context(), &SignAgreementRequest{Category: 3}), "SignAgreement must not error with category")
}

func TestCreateNewSubUserID(t *testing.T) {
	t.Parallel()
	_, err := e.CreateNewSubUserID(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CreateNewSubUserID must reject a nil request")
	_, err = e.CreateNewSubUserID(t.Context(), &CreateSubUserRequest{MemberType: 1})
	require.ErrorIs(t, err, errMissingUsername, "CreateNewSubUserID must reject a missing username")
	_, err = e.CreateNewSubUserID(t.Context(), &CreateSubUserRequest{Username: "gctsub01"})
	require.ErrorIs(t, err, errInvalidMemberType, "CreateNewSubUserID must reject a missing member type")
	testRequestBody(t, "no quick login", `{"username":"gctsub01","memberType":1}`, func(ex *Exchange) error {
		_, err := ex.CreateNewSubUserID(t.Context(), &CreateSubUserRequest{Username: "gctsub01", MemberType: 1})
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CreateNewSubUserID(t.Context(), &CreateSubUserRequest{Username: "gctsub01", Password: "Example1234", MemberType: 1, Switch: true, Note: "test"})
	require.NoError(t, err, "CreateNewSubUserID must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CreateSubUserResponse{
			UID:        "100000002",
			Username:   "gctsub01",
			MemberType: 1,
			Status:     1,
			Remark:     "test",
		}
		assert.Equal(t, exp, result, "CreateNewSubUserID should decode every field")
		return
	}
	assert.NotEmpty(t, result.UID, "CreateNewSubUserID should return the new sub UID")
}

func TestCreateSubUIDAPIKey(t *testing.T) {
	t.Parallel()
	_, err := e.CreateSubUIDAPIKey(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CreateSubUIDAPIKey must reject a nil request")
	_, err = e.CreateSubUIDAPIKey(t.Context(), &CreateSubUIDAPIKeyRequest{})
	require.ErrorIs(t, err, errMissingUserID, "CreateSubUIDAPIKey must reject a missing sub UID")
	_, err = e.CreateSubUIDAPIKey(t.Context(), &CreateSubUIDAPIKeyRequest{SubUID: 100000002})
	require.ErrorIs(t, err, errAPIKeyPermissionsRequired, "CreateSubUIDAPIKey must reject missing permissions")
	for _, tc := range []struct {
		name     string
		readOnly bool
		bybitPay []string
		err      error
		exp      string
	}{
		{name: "Bybit Pay for a read-write key", bybitPay: []string{"FaitPayOrder"}, err: errReadOnlyAPIKeyRequired},
		{name: "Bybit Pay among blank entries for a read-write key", bybitPay: []string{"", "FaitPayOrder", ""}, err: errReadOnlyAPIKeyRequired},
		{name: "Bybit Pay for a read-only key", readOnly: true, bybitPay: []string{"FaitPayOrder"}, exp: `{"subuid":100000002,"readOnly":1,"permissions":{"Spot":["SpotTrade"],"FiatBitPay":["FaitPayOrder"]}}`},
		{name: "an empty Bybit Pay list for a read-write key", bybitPay: []string{}, exp: `{"subuid":100000002,"readOnly":0,"permissions":{"Spot":["SpotTrade"],"FiatBitPay":[]}}`},
		{name: "no Bybit Pay list for a read-write key", exp: `{"subuid":100000002,"readOnly":0,"permissions":{"Spot":["SpotTrade"]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestCapture(t, emptyReply)
			_, err := ex.CreateSubUIDAPIKey(t.Context(), &CreateSubUIDAPIKeyRequest{SubUID: 100000002, ReadOnly: tc.readOnly, Permissions: CreateSubUIDAPIKeyPermissionsRequest{Spot: []string{"SpotTrade"}, FiatBitPay: tc.bybitPay}})
			assert.ErrorIs(t, err, tc.err, "CreateSubUIDAPIKey should return the expected error")
			if tc.exp == "" {
				assert.Empty(t, sent(), "CreateSubUIDAPIKey should not send a grant Bybit rejects")
				return
			}
			assert.JSONEq(t, tc.exp, sent(), "CreateSubUIDAPIKey should send the settings once, as given")
		})
	}
	req := &CreateSubUIDAPIKeyRequest{
		SubUID:   100000002,
		Note:     "gct test",
		ReadOnly: true,
		IPs:      []string{"192.0.2.1", "192.0.2.2"},
		Permissions: CreateSubUIDAPIKeyPermissionsRequest{
			Wallet: []string{"AccountTransfer"},
			Spot:   []string{"SpotTrade"},
		},
	}
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.CreateSubUIDAPIKey(t.Context(), req)
		return err
	})

	if e.HTTPRecording {
		t.Skip("the fixture's replies are checked on replay")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CreateSubUIDAPIKey(t.Context(), req)
	require.NoError(t, err, "CreateSubUIDAPIKey must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CreateSubUIDAPIKeyResponse{
			ID:       "16651283",
			Note:     "gct test",
			APIKey:   "mock-sub-api-key",
			ReadOnly: true,
			Secret:   "mock-sub-api-secret",
			Permissions: SubAPIKeyPermissions{
				ContractTrade:     []string{},
				Spot:              []string{"SpotTrade"},
				Wallet:            []string{"AccountTransfer"},
				Options:           []string{},
				Derivatives:       []string{},
				Exchange:          []string{},
				Earn:              []string{},
				FiatBitPay:        []string{},
				BlockTrade:        []string{},
				Affiliate:         []string{},
				FiatP2P:           []string{},
				FiatConvertBroker: []string{},
				NFT:               []string{},
				CopyTrading:       []string{},
			},
		}
		assert.Equal(t, exp, result, "CreateSubUIDAPIKey should decode every field")
		return
	}
	assert.NotEmpty(t, result.APIKey, "CreateSubUIDAPIKey should return the new API key")
}

func TestGetSubUIDList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSubUIDList(t.Context())
	require.NoError(t, err, "GetSubUIDList must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SubUIDListResponse{
			SubMembers: []SubMember{
				{
					UID:         "100000002",
					Username:    "gctsub01",
					MemberType:  1,
					Status:      1,
					AccountMode: 5,
					Remark:      "test",
				},
				{
					UID:         "100000003",
					Username:    "gctsub02",
					MemberType:  6,
					Status:      4,
					AccountMode: 6,
				},
			},
		}
		assert.Equal(t, exp, result, "GetSubUIDList should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSubUIDList should return a result")
}

func TestGetSubUIDListUnlimited(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSubUIDListUnlimited(t.Context(), 2, "300")
	require.NoError(t, err, "GetSubUIDListUnlimited must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SubUIDListUnlimitedResponse{
			SubMembers: []SubMember{
				{
					UID:         "100000004",
					Username:    "gctsub03",
					MemberType:  4,
					Status:      1,
					AccountMode: 5,
					Remark:      "copy trading",
				},
				{
					UID:         "100000005",
					Username:    "gctsub04",
					MemberType:  16,
					Status:      2,
					AccountMode: 6,
				},
			},
			NextCursor: "302",
		}
		assert.Equal(t, exp, result, "GetSubUIDListUnlimited should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSubUIDListUnlimited should return a result")
}

func TestGetFundCustodialSubAccounts(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFundCustodialSubAccounts(t.Context(), 2, "342")
	require.NoError(t, err, "GetFundCustodialSubAccounts must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FundCustodialSubAccountsResponse{
			SubMembers: []SubMember{
				{
					UID:         "100000006",
					Username:    "Private_Wealth_Management",
					MemberType:  12,
					Status:      1,
					AccountMode: 3,
					Remark:      "earn fund",
				},
				{
					UID:         "100000007",
					Username:    "Private_Wealth_Management",
					MemberType:  12,
					Status:      1,
					AccountMode: 1,
					Remark:      "earn fund",
				},
			},
			NextCursor: "344",
		}
		assert.Equal(t, exp, result, "GetFundCustodialSubAccounts should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFundCustodialSubAccounts should return a result")
}

func TestFreezeSubUID(t *testing.T) {
	t.Parallel()
	err := e.FreezeSubUID(t.Context(), 0, true)
	require.ErrorIs(t, err, errMissingUserID, "FreezeSubUID must reject a missing sub UID")
	testRequestBody(t, "unfreeze", `{"subuid":100000002,"frozen":0}`, func(ex *Exchange) error {
		return ex.FreezeSubUID(t.Context(), 100000002, false)
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	require.NoError(t, e.FreezeSubUID(t.Context(), 100000002, true), "FreezeSubUID must not error")
}

func TestGetAPIKeyInformation(t *testing.T) {
	t.Parallel()
	if e.HTTPRecording {
		t.Skip("the fixture's replies are checked on replay")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAPIKeyInformation(t.Context())
	require.NoError(t, err, "GetAPIKeyInformation must not error")
	if mockTests && !e.HTTPRecording {
		exp := &APIKeyInformationResponse{
			ID:       "2208369",
			Note:     "gct test",
			APIKey:   "mock-api-key",
			ReadOnly: true,
			Secret:   "******",
			Permissions: APIKeyInformationPermissions{
				ContractTrade:     []string{"Order", "Position"},
				Spot:              []string{"SpotTrade"},
				Wallet:            []string{"AccountTransfer", "SubMemberTransfer"},
				Options:           []string{"OptionsTrade"},
				Derivatives:       []string{"DerivativesTrade"},
				Exchange:          []string{"ExchangeHistory"},
				Earn:              []string{"Earn"},
				FiatP2P:           []string{"FiatP2POrder", "Advertising"},
				FiatBitPay:        []string{"FaitPayOrder"},
				FiatConvertBroker: []string{"FiatConvertBrokerOrder"},
				BitCard:           []string{"BitCard"},
				ByXPost:           []string{"ByXPost"},
				Affiliate:         []string{},
				BlockTrade:        []string{"BlockTrade"},
				Compliance:        []string{},
				NFT:               []string{},
				CopyTrading:       []string{},
				FiatGlobalPay:     []string{},
			},
			IPs:                 []string{"192.0.2.1", "192.0.2.2"},
			Type:                1,
			DeadlineDay:         83,
			ExpiredAt:           time.Date(2026, 12, 31, 3, 20, 45, 0, time.UTC),
			CreatedAt:           time.Date(2025, 10, 13, 3, 20, 45, 0, time.UTC),
			UnifiedTradeAccount: true,
			UserID:              100000001,
			InviterID:           100000009,
			VIPLevel:            "PRO-1",
			MarketMakerLevel:    "0",
			AffiliateID:         100000010,
			RSAPublicKey:        "mock-rsa-public-key",
			IsFIXAPI:            true,
			IsMaster:            true,
			ParentUID:           "0",
			KYCLevel:            "LEVEL_1",
			KYCRegion:           "AUS",
			Unified:             true,
			UserIDInt64:         "100000001",
			InviterIDInt64:      "100000009",
			AffiliateIDInt64:    "100000010",
		}
		assert.Equal(t, exp, result, "GetAPIKeyInformation should decode every field")
		return
	}
	assert.NotEmpty(t, result.APIKey, "GetAPIKeyInformation should return the API key")
}

func TestGetSubAccountAllAPIKeys(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubAccountAllAPIKeys(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSubAccountAllAPIKeys must reject a nil request")
	_, err = e.GetSubAccountAllAPIKeys(t.Context(), &SubAccountAllAPIKeysRequest{Limit: 1})
	require.ErrorIs(t, err, errMemberIDRequired, "GetSubAccountAllAPIKeys must reject a missing sub UID")

	if e.HTTPRecording {
		t.Skip("the fixture's replies are checked on replay")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSubAccountAllAPIKeys(t.Context(), &SubAccountAllAPIKeysRequest{SubMemberID: "100000002", Limit: 1, Cursor: "24828208"})
	require.NoError(t, err, "GetSubAccountAllAPIKeys must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SubAccountAllAPIKeysResponse{
			Result: []SubAccountAPIKey{
				{
					ID:        "24828209",
					IPs:       []string{"*"},
					APIKey:    "mock-sub-api-key",
					Note:      "UTA",
					Status:    3,
					ExpiredAt: time.Date(2023, 12, 1, 2, 36, 6, 0, time.UTC),
					CreatedAt: time.Date(2023, 8, 25, 6, 42, 39, 0, time.UTC),
					Type:      1,
					Permissions: SubAccountAPIKeyPermissions{
						ContractTrade: []string{"Order", "Position"},
						Spot:          []string{"SpotTrade"},
						Wallet:        []string{"AccountTransfer", "SubMemberTransferList"},
						Options:       []string{"OptionsTrade"},
						Derivatives:   []string{"DerivativesTrade"},
						Exchange:      []string{"ExchangeHistory"},
						Earn:          []string{"Earn"},
						FiatBitPay:    []string{"FaitPayOrder"},
						Affiliate:     []string{},
						BlockTrade:    []string{},
						NFT:           []string{},
						CopyTrading:   []string{},
					},
					Secret:      "******",
					ReadOnly:    true,
					DeadlineDay: 21,
					Flag:        "hmac",
				},
			},
			NextPageCursor: "24828209",
		}
		assert.Equal(t, exp, result, "GetSubAccountAllAPIKeys should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSubAccountAllAPIKeys should return a result")
}

func TestGetUIDWalletType(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetUIDWalletType(t.Context(), "100000002", "100000003")
	require.NoError(t, err, "GetUIDWalletType must not error")
	if mockTests && !e.HTTPRecording {
		exp := &UIDWalletTypeResponse{
			Accounts: []UIDWalletType{
				{
					UID:         "100000001",
					AccountType: []string{"UNIFIED", "FUND"},
				},
				{
					UID:         "100000002",
					AccountType: []string{"UNIFIED", "FUND"},
				},
				{
					UID:         "100000003",
					AccountType: []string{"FUND"},
				},
			},
		}
		assert.Equal(t, exp, result, "GetUIDWalletType should decode every field")
		return
	}
	assert.NotEmpty(t, result.Accounts, "GetUIDWalletType should return the master account")
}

func TestModifyMasterAPIKey(t *testing.T) {
	t.Parallel()
	_, err := e.ModifyMasterAPIKey(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ModifyMasterAPIKey must reject a nil request")
	for _, tc := range []struct {
		name     string
		readOnly *bool
		spot     []string
		exp      string
	}{
		{name: "read-only setting left out", spot: []string{"SpotTrade"}, exp: `{"permissions":{"Spot":["SpotTrade"]}}`},
		{name: "read-write key", readOnly: new(false), spot: []string{"SpotTrade"}, exp: `{"readOnly":0,"permissions":{"Spot":["SpotTrade"]}}`},
		{name: "read-only setting alone", readOnly: new(true), exp: `{"readOnly":1}`},
	} {
		testRequestBody(t, tc.name, tc.exp, func(ex *Exchange) error {
			_, err := ex.ModifyMasterAPIKey(t.Context(), &ModifyMasterAPIKeyRequest{ReadOnly: tc.readOnly, Permissions: ModifyMasterAPIKeyPermissionsRequest{Spot: tc.spot}})
			return err
		})
	}

	if e.HTTPRecording {
		t.Skip("the fixture's replies are checked on replay")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	readOnly := true
	result, err := e.ModifyMasterAPIKey(t.Context(), &ModifyMasterAPIKeyRequest{
		ReadOnly: &readOnly,
		Permissions: ModifyMasterAPIKeyPermissionsRequest{
			ContractTrade: []string{"Order", "Position"},
			Spot:          []string{"SpotTrade"},
			Wallet:        []string{"AccountTransfer", "SubMemberTransfer"},
			Options:       []string{"OptionsTrade"},
			Exchange:      []string{"ExchangeHistory"},
			Earn:          []string{"Earn"},
			Derivatives:   []string{"DerivativesTrade"},
			BlockTrade:    []string{},
		},
	})
	require.NoError(t, err, "ModifyMasterAPIKey must not error")
	if mockTests && !e.HTTPRecording {
		exp := &ModifyMasterAPIKeyResponse{
			ID:       "13770661",
			Note:     "gct test",
			APIKey:   "mock-api-key",
			ReadOnly: true,
			Secret:   "******",
			Permissions: MasterAPIKeyPermissions{
				ContractTrade:     []string{"Order", "Position"},
				Spot:              []string{"SpotTrade"},
				Wallet:            []string{"AccountTransfer", "SubMemberTransfer"},
				Options:           []string{"OptionsTrade"},
				Derivatives:       []string{"DerivativesTrade"},
				BlockTrade:        []string{},
				Compliance:        []string{},
				Exchange:          []string{"ExchangeHistory"},
				Earn:              []string{"Earn"},
				Affiliate:         []string{},
				FiatP2P:           []string{"FiatP2POrder"},
				FiatBitPay:        []string{"FaitPayOrder"},
				FiatConvertBroker: []string{"FiatConvertBrokerOrder"},
				NFT:               []string{},
				CopyTrading:       []string{},
			},
			IPs: []string{"192.0.2.1"},
		}
		assert.Equal(t, exp, result, "ModifyMasterAPIKey should decode every field")
		return
	}
	assert.True(t, result.ReadOnly.Bool(), "ModifyMasterAPIKey should make the key read only")
}

func TestModifySubAPIKey(t *testing.T) {
	t.Parallel()
	_, err := e.ModifySubAPIKey(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ModifySubAPIKey must reject a nil request")
	testRequestBody(t, "several IPs", `{"ips":"2001:db8::1,2001:db8::2"}`, func(ex *Exchange) error {
		_, err := ex.ModifySubAPIKey(t.Context(), &ModifySubAPIKeyRequest{IPs: []string{"2001:db8::1", "2001:db8::2"}})
		return err
	})
	for _, tc := range []struct {
		name     string
		readOnly *bool
		bybitPay []string
		err      error
		exp      string
	}{
		{name: "Bybit Pay without the read-only setting", bybitPay: []string{"FaitPayOrder"}, err: errReadOnlyAPIKeyRequired},
		{name: "Bybit Pay among blank entries without the read-only setting", bybitPay: []string{"", "FaitPayOrder", ""}, err: errReadOnlyAPIKeyRequired},
		{name: "Bybit Pay for a read-write key", readOnly: new(false), bybitPay: []string{"FaitPayOrder"}, err: errReadOnlyAPIKeyRequired},
		{name: "Bybit Pay for a read-only key", readOnly: new(true), bybitPay: []string{"FaitPayOrder"}, exp: `{"readOnly":1,"permissions":{"Spot":["SpotTrade"],"FiatBitPay":["FaitPayOrder"]}}`},
		{name: "Bybit Pay revoked from a read-only key", readOnly: new(true), bybitPay: []string{}, exp: `{"readOnly":1,"permissions":{"Spot":["SpotTrade"],"FiatBitPay":[]}}`},
		{name: "an empty Bybit Pay list without the read-only setting, left to Bybit", bybitPay: []string{}, exp: `{"permissions":{"Spot":["SpotTrade"],"FiatBitPay":[]}}`},
		{name: "an empty Bybit Pay list for a read-write key", readOnly: new(false), bybitPay: []string{}, exp: `{"readOnly":0,"permissions":{"Spot":["SpotTrade"],"FiatBitPay":[]}}`},
		{name: "no Bybit Pay list for a read-write key", readOnly: new(false), exp: `{"readOnly":0,"permissions":{"Spot":["SpotTrade"]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestCapture(t, emptyReply)
			_, err := ex.ModifySubAPIKey(t.Context(), &ModifySubAPIKeyRequest{ReadOnly: tc.readOnly, Permissions: ModifySubAPIKeyPermissionsRequest{Spot: []string{"SpotTrade"}, FiatBitPay: tc.bybitPay}})
			assert.ErrorIs(t, err, tc.err, "ModifySubAPIKey should return the expected error")
			if tc.exp == "" {
				assert.Empty(t, sent(), "ModifySubAPIKey should not send a grant Bybit rejects")
				return
			}
			assert.JSONEq(t, tc.exp, sent(), "ModifySubAPIKey should send the settings once, as given")
		})
	}

	if e.HTTPRecording {
		t.Skip("the fixture's replies are checked on replay")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	readOnly, readWrite := true, false
	permissions := SubAPIKeyPermissions{
		ContractTrade:     []string{},
		Spot:              []string{"SpotTrade"},
		Wallet:            []string{"AccountTransfer"},
		Options:           []string{"OptionsTrade"},
		Derivatives:       []string{"DerivativesTrade"},
		Exchange:          []string{"ExchangeHistory"},
		Earn:              []string{"Earn"},
		FiatBitPay:        []string{},
		BlockTrade:        []string{},
		Affiliate:         []string{},
		FiatP2P:           []string{},
		FiatConvertBroker: []string{},
		NFT:               []string{},
		CopyTrading:       []string{},
	}
	for _, tc := range []struct {
		name string
		req  *ModifySubAPIKeyRequest
		exp  *ModifySubAPIKeyResponse
	}{
		{
			name: "read write",
			req: &ModifySubAPIKeyRequest{
				APIKey:   "mock-sub-api-key",
				ReadOnly: &readWrite,
				IPs:      []string{"192.0.2.3"},
				Permissions: ModifySubAPIKeyPermissionsRequest{
					ContractTrade: []string{},
					Spot:          []string{"SpotTrade"},
					Wallet:        []string{"AccountTransfer"},
				},
			},
			exp: &ModifySubAPIKeyResponse{
				ID:          "16651472",
				Note:        "gct test",
				APIKey:      "mock-sub-api-key",
				Secret:      "******",
				Permissions: permissions,
				IPs:         []string{"192.0.2.3"},
			},
		},
		{
			name: "read only",
			req:  &ModifySubAPIKeyRequest{APIKey: "mock-sub-api-key", ReadOnly: &readOnly},
			exp: &ModifySubAPIKeyResponse{
				ID:          "16651472",
				Note:        "gct test",
				APIKey:      "mock-sub-api-key",
				ReadOnly:    true,
				Permissions: permissions,
				IPs:         []string{"192.0.2.3"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.ModifySubAPIKey(t.Context(), tc.req)
			require.NoError(t, err, "ModifySubAPIKey must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "ModifySubAPIKey should decode every field")
				return
			}
			assert.Equal(t, *tc.req.ReadOnly, result.ReadOnly.Bool(), "ModifySubAPIKey should set the key's read only setting")
		})
	}
}

func TestCreateSubUIDAPIKeyPermissionsRequestBody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		req  *CreateSubUIDAPIKeyPermissionsRequest
		exp  map[string]any
	}{
		{
			name: "every permission",
			req: &CreateSubUIDAPIKeyPermissionsRequest{
				ContractTrade: []string{"Order", "Position"},
				Spot:          []string{"SpotTrade"},
				Options:       []string{"OptionsTrade"},
				Wallet:        []string{"AccountTransfer", "SubMemberTransferList"},
				Exchange:      []string{"ExchangeHistory"},
				Earn:          []string{},
				FiatBitPay:    []string{"FaitPayOrder"},
			},
			exp: map[string]any{
				"ContractTrade": []string{"Order", "Position"},
				"Spot":          []string{"SpotTrade"},
				"Options":       []string{"OptionsTrade"},
				"Wallet":        []string{"AccountTransfer", "SubMemberTransferList"},
				"Exchange":      []string{"ExchangeHistory"},
				"Earn":          []string{},
				"FiatBitPay":    []string{"FaitPayOrder"},
			},
		},
		{
			name: "Bybit Pay alone",
			req:  &CreateSubUIDAPIKeyPermissionsRequest{FiatBitPay: []string{"FaitPayOrder"}},
			exp:  map[string]any{"FiatBitPay": []string{"FaitPayOrder"}},
		},
		{
			name: "nil lists are not sent",
			req:  &CreateSubUIDAPIKeyPermissionsRequest{},
			exp:  map[string]any{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.req.body(), "body should send every permission list that is not nil")
		})
	}
}

func TestModifyMasterAPIKeyPermissionsRequestBody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		req  *ModifyMasterAPIKeyPermissionsRequest
		exp  map[string]any
	}{
		{
			name: "every permission",
			req: &ModifyMasterAPIKeyPermissionsRequest{
				ContractTrade:     []string{"Order", "Position"},
				Spot:              []string{"SpotTrade"},
				Wallet:            []string{"AccountTransfer", "SubMemberTransfer"},
				Options:           []string{"OptionsTrade"},
				Exchange:          []string{"ExchangeHistory"},
				Earn:              []string{"Earn"},
				FiatP2P:           []string{"FiatP2POrder", "Advertising"},
				FiatBitPay:        []string{"FaitPayOrder"},
				FiatConvertBroker: []string{"FiatConvertBrokerOrder"},
				BitCard:           []string{"BitCard"},
				ByXPost:           []string{"ByXPost"},
				Affiliate:         []string{"Affiliate"},
				Derivatives:       []string{"DerivativesTrade"},
				BlockTrade:        []string{},
				Compliance:        []string{"ComplianceAppeal"},
			},
			exp: map[string]any{
				"ContractTrade":     []string{"Order", "Position"},
				"Spot":              []string{"SpotTrade"},
				"Wallet":            []string{"AccountTransfer", "SubMemberTransfer"},
				"Options":           []string{"OptionsTrade"},
				"Exchange":          []string{"ExchangeHistory"},
				"Earn":              []string{"Earn"},
				"FiatP2P":           []string{"FiatP2POrder", "Advertising"},
				"FiatBitPay":        []string{"FaitPayOrder"},
				"FiatConvertBroker": []string{"FiatConvertBrokerOrder"},
				"BitCard":           []string{"BitCard"},
				"ByXPost":           []string{"ByXPost"},
				"Affiliate":         []string{"Affiliate"},
				"Derivatives":       []string{"DerivativesTrade"},
				"BlockTrade":        []string{},
				"Compliance":        []string{"ComplianceAppeal"},
			},
		},
		{
			name: "compliance revoked",
			req:  &ModifyMasterAPIKeyPermissionsRequest{Compliance: []string{}},
			exp:  map[string]any{"Compliance": []string{}},
		},
		{
			name: "nil lists are not sent",
			req:  &ModifyMasterAPIKeyPermissionsRequest{},
			exp:  map[string]any{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.req.body(), "body should send every permission list that is not nil")
		})
	}
}

func TestModifySubAPIKeyPermissionsRequestBody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		req  *ModifySubAPIKeyPermissionsRequest
		exp  map[string]any
	}{
		{
			name: "every permission",
			req: &ModifySubAPIKeyPermissionsRequest{
				ContractTrade: []string{"Order", "Position"},
				Spot:          []string{"SpotTrade"},
				Wallet:        []string{"AccountTransfer", "SubMemberTransferList"},
				Options:       []string{"OptionsTrade"},
				Derivatives:   []string{"DerivativesTrade"},
				Exchange:      []string{"ExchangeHistory"},
				Earn:          []string{},
				FiatBitPay:    []string{},
			},
			exp: map[string]any{
				"ContractTrade": []string{"Order", "Position"},
				"Spot":          []string{"SpotTrade"},
				"Wallet":        []string{"AccountTransfer", "SubMemberTransferList"},
				"Options":       []string{"OptionsTrade"},
				"Derivatives":   []string{"DerivativesTrade"},
				"Exchange":      []string{"ExchangeHistory"},
				"Earn":          []string{},
				"FiatBitPay":    []string{},
			},
		},
		{
			name: "Bybit Pay granted",
			req:  &ModifySubAPIKeyPermissionsRequest{FiatBitPay: []string{"FaitPayOrder"}},
			exp:  map[string]any{"FiatBitPay": []string{"FaitPayOrder"}},
		},
		{
			name: "nil lists are not sent",
			req:  &ModifySubAPIKeyPermissionsRequest{},
			exp:  map[string]any{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.req.body(), "body should send every permission list that is not nil")
		})
	}
}

func TestBoolToInt(t *testing.T) {
	t.Parallel()
	assert.Equal(t, uint64(1), boolToInt(true), "boolToInt should return 1 for true")
	assert.Equal(t, uint64(0), boolToInt(false), "boolToInt should return 0 for false")
}

func TestAddPermission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		list []string
		exp  map[string]any
	}{
		{name: "nil list", exp: map[string]any{}},
		{name: "empty list", list: []string{}, exp: map[string]any{"Wallet": []string{}}},
		{name: "list", list: []string{"AccountTransfer", "SubMemberTransfer"}, exp: map[string]any{"Wallet": []string{"AccountTransfer", "SubMemberTransfer"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			permissions := map[string]any{}
			addPermission(permissions, "Wallet", tc.list)
			assert.Equal(t, tc.exp, permissions, "addPermission should add a list that is not nil, even an empty one")
		})
	}
}

func TestDeleteSubUID(t *testing.T) {
	t.Parallel()
	err := e.DeleteSubUID(t.Context(), "")
	require.ErrorIs(t, err, errMemberIDRequired, "DeleteSubUID must reject a missing sub UID")
	requireRefusal(t, func(ex *Exchange) error { return ex.DeleteSubUID(t.Context(), "100000002") })

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	require.NoError(t, e.DeleteSubUID(t.Context(), "100000002"), "DeleteSubUID must not error")
}

func TestDeleteMasterAPIKey(t *testing.T) {
	t.Parallel()
	requireRefusal(t, func(ex *Exchange) error { return ex.DeleteMasterAPIKey(t.Context()) })
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	require.NoError(t, e.DeleteMasterAPIKey(t.Context()), "DeleteMasterAPIKey must not error")
}

func TestDeleteSubAccountAPIKey(t *testing.T) {
	t.Parallel()
	testRequestBody(t, "the key that signs the request", `{}`, func(ex *Exchange) error {
		return ex.DeleteSubAccountAPIKey(t.Context(), "")
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	require.NoError(t, e.DeleteSubAccountAPIKey(t.Context(), "mock-sub-api-key"), "DeleteSubAccountAPIKey must not error")
}

func TestGetFriendReferrals(t *testing.T) {
	t.Parallel()
	_, err := e.GetFriendReferrals(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFriendReferrals must reject a nil request")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFriendReferrals(t.Context(), &FriendReferralsRequest{Status: "1", Size: 2, Cursor: "6867"})
	require.NoError(t, err, "GetFriendReferrals must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FriendReferralsResponse{
			NextCursor: "6863",
			Records: []FriendReferral{
				{
					ID:         "6866",
					InviteeUID: "100000011",
					Status:     1,
					CreatedAt:  types.Time(time.Unix(1681206247, 0)),
					UpdatedAt:  types.Time(time.Unix(1681306247, 0)),
				},
				{
					ID:         "6865",
					InviteeUID: "100000012",
					Status:     1,
					CreatedAt:  types.Time(time.Unix(1681192249, 0)),
					UpdatedAt:  types.Time(time.Unix(1681292248, 0)),
				},
			},
		}
		assert.Equal(t, exp, result, "GetFriendReferrals should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFriendReferrals should return a result")
}

func TestGetReferralCode(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetReferralCode(t.Context())
	require.NoError(t, err, "GetReferralCode must not error")
	if mockTests && !e.HTTPRecording {
		exp := &ReferralCodeResponse{
			ReferralCodes: []ReferralCode{
				{
					ReferralCode: "AFFIL001",
					ReferralLink: "https://www.bybit.com/en/invite/?ref=AFFIL001",
					Scene:        1,
				},
				{
					ReferralCode: "FRIEND01",
					ReferralLink: "https://www.bybit.com/ru-RU/invite/?ref=FRIEND01",
					Scene:        2,
				},
			},
		}
		assert.Equal(t, exp, result, "GetReferralCode should decode every field")
		return
	}
	assert.NotNil(t, result, "GetReferralCode should return a result")
}
