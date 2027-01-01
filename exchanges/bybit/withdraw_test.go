package bybit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetWithdrawalAddressList(t *testing.T) {
	t.Parallel()
	_, err := e.GetWithdrawalAddressList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetWithdrawalAddressList must reject a nil request")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetWithdrawalAddressList(t.Context(), &WithdrawalAddressListRequest{Chain: "ETH"})
	require.NoError(t, err, "GetWithdrawalAddressList must not error")
	t.Run("universal addresses", func(t *testing.T) {
		t.Parallel()
		// A chain with coin baseCoin returns only the chain's universal addresses
		next, err := e.GetWithdrawalAddressList(t.Context(), &WithdrawalAddressListRequest{Coin: "baseCoin", Chain: "ETH", Limit: 10, Cursor: result.NextPageCursor})
		require.NoError(t, err, "GetWithdrawalAddressList must not error")
		if mockTests && !e.HTTPRecording {
			exp := &WithdrawalAddressListResponse{
				Rows: []WithdrawalAddress{
					{
						Coin:      "baseCoin",
						Chain:     "ETH",
						Address:   "0xE3De6d711e0951d34777b5Cd93c827F822ee8514",
						Remark:    "Cold wallet",
						Verified:  true,
						CreatedAt: types.Time(time.Unix(1760900000, 0)),
					},
				},
			}
			assert.Equal(t, exp, next, "GetWithdrawalAddressList should send the coin, chain, limit and cursor and decode the page")
			return
		}
		assert.NotNil(t, next, "GetWithdrawalAddressList should return a page")
	})
	t.Run("internal transfer addresses", func(t *testing.T) {
		t.Parallel()
		// Bybit ignores the coin and chain filters for internal transfer addresses
		internal, err := e.GetWithdrawalAddressList(t.Context(), &WithdrawalAddressListRequest{AddressType: 1})
		require.NoError(t, err, "GetWithdrawalAddressList must not error")
		if mockTests && !e.HTTPRecording {
			exp := &WithdrawalAddressListResponse{
				Rows: []WithdrawalAddress{
					{
						Address:     "100000002",
						Remark:      "Sub-account",
						AddressType: 1,
						Verified:    true,
						CreatedAt:   types.Time(time.Unix(1760800000, 0)),
					},
				},
			}
			assert.Equal(t, exp, internal, "GetWithdrawalAddressList should send the address type and decode the internal transfer addresses")
			return
		}
		assert.NotNil(t, internal, "GetWithdrawalAddressList should return a page")
	})
	if mockTests && !e.HTTPRecording {
		exp := &WithdrawalAddressListResponse{
			Rows: []WithdrawalAddress{
				{
					Coin:      "USDT",
					Chain:     "ETH",
					Address:   "0x48101adb67d426cb15e46be5f1d9f6ab25f311ea",
					CreatedAt: types.Time(time.Unix(1760951195, 0)),
				},
				{
					Coin:        "baseCoin",
					Chain:       "ETH",
					Address:     "0x48101adb67d426cb15e46be5f1d9f6ab25f311ea",
					Tag:         "memo1",
					Remark:      "Universal Address",
					Status:      1,
					AddressType: 2,
					Verified:    true,
					CreatedAt:   types.Time(time.Unix(1760951332, 0)),
				},
			},
			NextPageCursor: "eyJtaW5JRCI6MTA1MDgsIm1heElEIjoxMDUwOX0=",
		}
		assert.Equal(t, exp, result, "GetWithdrawalAddressList should decode every field")
		return
	}
	assert.NotNil(t, result, "GetWithdrawalAddressList should return a page")
}

func TestGetWithdrawalRecords(t *testing.T) {
	t.Parallel()
	_, err := e.GetWithdrawalRecords(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetWithdrawalRecords must reject a nil request")
	_, err = e.GetWithdrawalRecords(t.Context(), &WithdrawalRecordsRequest{StartTime: time.UnixMilli(1742738305000), EndTime: time.UnixMilli(1742700000000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetWithdrawalRecords must reject a reversed window")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetWithdrawalRecords(t.Context(), &WithdrawalRecordsRequest{Coin: currency.LTC, Limit: 10})
	require.NoError(t, err, "GetWithdrawalRecords must not error")
	t.Run("every filter", func(t *testing.T) {
		t.Parallel()
		// Withdraw type 2 asks for both on-chain and off-chain withdrawals
		next, err := e.GetWithdrawalRecords(t.Context(), &WithdrawalRecordsRequest{
			WithdrawID:    "131700001",
			TransactionID: "6b1d0f3e2a4c5b7d9e8f0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f",
			Coin:          currency.NewCode("ltc"),
			WithdrawType:  2,
			StartTime:     time.Date(2026, time.September, 1, 0, 0, 0, 0, time.UTC),
			EndTime:       time.Date(2026, time.September, 8, 0, 0, 0, 0, time.UTC),
			Limit:         10,
			Cursor:        result.NextPageCursor,
		})
		require.NoError(t, err, "GetWithdrawalRecords must not error")
		if mockTests && !e.HTTPRecording {
			exp := &WithdrawalRecordsResponse{
				Rows: []WithdrawalRecord{
					{
						TransactionID: "6b1d0f3e2a4c5b7d9e8f0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f",
						Coin:          currency.LTC,
						Chain:         "LTC",
						Amount:        3,
						WithdrawFee:   0.001,
						Status:        "success",
						ToAddress:     "XXXXXX",
						CreateTime:    types.Time(time.UnixMilli(1788400000000)),
						UpdateTime:    types.Time(time.UnixMilli(1788400600000)),
						WithdrawID:    "131700001",
					},
				},
			}
			assert.Equal(t, exp, next, "GetWithdrawalRecords should send every filter and decode the matching page")
			return
		}
		assert.NotNil(t, next, "GetWithdrawalRecords should return a page")
	})
	if mockTests && !e.HTTPRecording {
		exp := &WithdrawalRecordsResponse{
			Rows: []WithdrawalRecord{
				{
					TransactionID: "9f4c1e2b3a4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7",
					Coin:          currency.LTC,
					Chain:         "LTC",
					Amount:        2.5,
					WithdrawFee:   0.001,
					Status:        "success",
					ToAddress:     "XXXXXX",
					CreateTime:    types.Time(time.Unix(1742738305, 0)),
					UpdateTime:    types.Time(time.Unix(1742738340, 0)),
					WithdrawID:    "131629076",
					Tax:           0.0125,
					TaxRate:       0.005,
					TaxType:       "TDS",
				},
				{
					Coin:         currency.LTC,
					Chain:        "LTC",
					Amount:       1,
					Status:       "CancelByUser",
					ToAddress:    "100000002",
					Tag:          "memo1",
					CreateTime:   types.Time(time.Unix(1742729329, 0)),
					UpdateTime:   types.Time(time.Unix(1742729437, 0)),
					WithdrawID:   "131603458",
					WithdrawType: 1,
					Fee:          0.0001,
				},
			},
			NextPageCursor: "eyJtaW5JRCI6MTMxNjAzNDU4LCJtYXhJRCI6MTMxNjI5MDc2fQ==",
		}
		assert.Equal(t, exp, result, "GetWithdrawalRecords should decode every field")
		return
	}
	assert.NotNil(t, result, "GetWithdrawalRecords should return a page")
}

func TestGetAvailableVirtualAssetServiceProviders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAvailableVirtualAssetServiceProviders(t.Context())
	require.NoError(t, err, "GetAvailableVirtualAssetServiceProviders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AvailableVirtualAssetServiceProvidersResponse{
			VirtualAssetServiceProvider: []VirtualAssetServiceProvider{
				{
					VirtualAssetServiceProviderEntityID: "basic-finance",
					VirtualAssetServiceProviderName:     "Basic-finance",
				},
				{
					VirtualAssetServiceProviderEntityID: "korbit",
					VirtualAssetServiceProviderName:     "korbit",
				},
				{
					VirtualAssetServiceProviderEntityID: "others",
					VirtualAssetServiceProviderName:     "Others (including Upbit)",
				},
			},
		}
		assert.Equal(t, exp, result, "GetAvailableVirtualAssetServiceProviders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetAvailableVirtualAssetServiceProviders should return the list")
}

func TestWithdrawCurrency(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawCurrency(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WithdrawCurrency must reject a nil request")
	arg := &WithdrawalRequest{}
	_, err = e.WithdrawCurrency(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "WithdrawCurrency must reject an empty coin")
	arg.Coin = currency.LTC
	_, err = e.WithdrawCurrency(t.Context(), arg)
	require.ErrorIs(t, err, errMissingChainInformation, "WithdrawCurrency must reject an empty chain for an on-chain withdrawal")
	arg.ForceChain = forceChainUID
	_, err = e.WithdrawCurrency(t.Context(), arg)
	require.ErrorIs(t, err, errMissingAddressInfo, "WithdrawCurrency must accept an empty chain for a UID withdrawal and reject an empty address")
	arg.ForceChain = 1
	arg.Chain = "LTC"
	arg.Address = "234234234"
	_, err = e.WithdrawCurrency(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrAmountIsInvalid, "WithdrawCurrency must reject a zero amount")
	arg.Amount = 0.1
	_, err = e.WithdrawCurrency(t.Context(), arg)
	require.ErrorIs(t, err, errMissingAccountType, "WithdrawCurrency must reject an empty account type")
	arg.AccountType = "FUND"
	arg.Questionnaire = &TravelRuleQuestionnaire{WalletType: new(uint64(1))}
	_, err = e.WithdrawCurrency(t.Context(), arg)
	require.ErrorIs(t, err, errLegalTypeRequired, "WithdrawCurrency must reject a questionnaire without a legal type")
	arg.Questionnaire = &TravelRuleQuestionnaire{LegalType: "individual", FirstName: "Rahul", LastName: "Sharma"}
	_, err = e.WithdrawCurrency(t.Context(), arg)
	require.ErrorIs(t, err, errWalletTypeRequired, "WithdrawCurrency must reject a questionnaire without a wallet type")

	// The timestamp guards against replays, so it goes in milliseconds and is the current time unless one is given
	withdrawal := &WithdrawalRequest{Coin: currency.LTC, Chain: "LTC", Address: "234234234", Amount: 0.1, AccountType: "FUND"}
	sentTimestamp := func() time.Time {
		ex, sent := newRequestCapture(t, `{"retCode":0,"retMsg":"success","result":{"id":"10196"},"retExtInfo":{},"time":1672196571239}`)
		_, err := ex.WithdrawCurrency(t.Context(), withdrawal)
		require.NoError(t, err, "WithdrawCurrency must not error")
		var body struct {
			Timestamp int64 `json:"timestamp"`
		}
		require.NoError(t, json.Unmarshal([]byte(sent()), &body), "WithdrawCurrency must send one request, with a numeric timestamp")
		return time.UnixMilli(body.Timestamp)
	}
	before := time.Now().Truncate(time.Millisecond)
	assert.WithinRange(t, sentTimestamp(), before, time.Now(), "WithdrawCurrency should send the current time in milliseconds when none is given")
	withdrawal.Timestamp = time.UnixMilli(1760000000123)
	assert.Equal(t, withdrawal.Timestamp, sentTimestamp(), "WithdrawCurrency should send the timestamp it is given")
	testRequestBody(t, "required parameters alone, to a UID", `{"coin":"LTC","address":"234234234","amount":"0.1","timestamp":1760000000123,"forceChain":2,"accountType":"FUND"}`, func(ex *Exchange) error {
		_, err := ex.WithdrawCurrency(t.Context(), &WithdrawalRequest{Coin: currency.LTC, Address: "234234234", Amount: 0.1, Timestamp: time.UnixMilli(1760000000123), ForceChain: forceChainUID, AccountType: "FUND"})
		return err
	})
	testRequestBody(t, "no chain", `{"coin":"LTC","address":"234234234","tag":"1","amount":"0.1","timestamp":1760000000123,"forceChain":2,"accountType":"FUND","feeType":1,"requestId":"test-01","questionnaire":"{\"sameEconomicGroup\":\"no\",\"transactionPurposeCategory\":\"giftDonation\"}"}`, func(ex *Exchange) error {
		_, err := ex.WithdrawCurrency(t.Context(), &WithdrawalRequest{
			Coin: currency.LTC, Address: "234234234", Tag: "1", Amount: 0.1, Timestamp: time.UnixMilli(1760000000123), ForceChain: forceChainUID, AccountType: "FUND",
			FeeType: 1, RequestID: "test-01", Questionnaire: &TravelRuleQuestionnaire{SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"},
		})
		return err
	})

	t.Run("Brazil questionnaires", func(t *testing.T) {
		t.Parallel()
		internal := &TravelRuleQuestionnaire{SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}
		for _, tc := range []struct {
			name          string
			chain         string
			forceChain    uint64
			questionnaire *TravelRuleQuestionnaire
			exp           string
			err           error
		}{
			{name: "internal transfer to a Bybit address", chain: "LTC", questionnaire: internal, exp: `{"sameEconomicGroup":"no","transactionPurposeCategory":"giftDonation"}`},
			{name: "internal transfer to a UID", forceChain: 2, questionnaire: internal, exp: `{"sameEconomicGroup":"no","transactionPurposeCategory":"giftDonation"}`},
			{name: "internal transfer forced on-chain", chain: "LTC", forceChain: 1, questionnaire: internal, err: errWalletTypeRequired},
			{
				name:       "internal transfer with a zero expiry date in another location forced on-chain",
				chain:      "LTC",
				forceChain: 1,
				questionnaire: &TravelRuleQuestionnaire{
					SameEconomicGroup:          new(false),
					TransactionPurposeCategory: "giftDonation",
					ProofOfIdentityExpiredDate: time.Time{}.In(time.FixedZone("BRT", -3*60*60)),
				},
				err: errWalletTypeRequired,
			},
			{
				name:       "someone else's non-custodial wallet from 50,000 USD forced on-chain",
				chain:      "LTC",
				forceChain: 1,
				questionnaire: &TravelRuleQuestionnaire{
					WalletType:                 new(uint64(1)),
					UnhostedWalletType:         new(uint64(1)),
					LegalType:                  "individual",
					FirstName:                  "Ana",
					LastName:                   "Silva",
					ProofOfIdentityType:        "CPF",
					ProofOfIdentityNumber:      "00000000000",
					SameEconomicGroup:          new(false),
					TransactionPurposeCategory: "familyTransfers",
					TransactionPurposeDetail:   "giftDonation",
				},
				exp: `{"walletType":1,"unhostWalletType":1,"legalType":"individual","firstName":"Ana","lastName":"Silva","poiType":"CPF","poiNumber":"00000000000",` +
					`"sameEconomicGroup":"no","transactionPurposeCategory":"familyTransfers","transactionPurposeDetail":"giftDonation"}`,
			},
			{
				name:       "company's custodial wallet from 50,000 USD forced on-chain",
				chain:      "LTC",
				forceChain: 1,
				questionnaire: &TravelRuleQuestionnaire{
					WalletType:                      new(uint64(0)),
					VirtualAssetServiceProviderCode: "EXAMPLE_VASP",
					LegalType:                       "company",
					CompanyName:                     "Example Ltda.",
					Country:                         "BRA",
					ProofOfIdentityType:             "CNPJ",
					ProofOfIdentityNumber:           "00000000000000",
					SameEconomicGroup:               new(false),
				},
				exp: `{"walletType":0,"vaspCode":"EXAMPLE_VASP","legalType":"company","companyName":"Example Ltda.","country":"BRA","poiType":"CNPJ",` +
					`"poiNumber":"00000000000000","sameEconomicGroup":"no"}`,
			},
			{
				name:          "own non-custodial wallet forced on-chain",
				chain:         "LTC",
				forceChain:    1,
				questionnaire: &TravelRuleQuestionnaire{WalletType: new(uint64(1)), UnhostedWalletType: new(uint64(0)), TransactionPurposeCategory: "servicesOrSalary"},
				exp:           `{"transactionPurposeCategory":"servicesOrSalary","unhostWalletType":0,"walletType":1}`,
			},
			{
				name:          "own non-custodial wallet named by the deposit field",
				chain:         "LTC",
				forceChain:    1,
				questionnaire: &TravelRuleQuestionnaire{WalletType: new(uint64(1)), IsSelfWallet: new(true), TransactionPurposeCategory: "servicesOrSalary"},
				err:           errLegalTypeRequired,
			},
			{
				name:          "own non-custodial wallet with the economic group but no wallet type",
				chain:         "LTC",
				questionnaire: &TravelRuleQuestionnaire{UnhostedWalletType: new(uint64(0)), SameEconomicGroup: new(true), TransactionPurposeCategory: "ownAccountTransfer"},
				err:           errWalletTypeRequired,
			},
			{
				name:          "someone else's non-custodial wallet with the economic group but no wallet or legal type",
				chain:         "LTC",
				questionnaire: &TravelRuleQuestionnaire{UnhostedWalletType: new(uint64(1)), SameEconomicGroup: new(true), TransactionPurposeCategory: "cryptoTrade"},
				err:           errLegalTypeRequired,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestCapture(t, `{"retCode":0,"retMsg":"success","result":{"id":"10196"},"retExtInfo":{},"time":1672196571239}`)
				_, err := ex.WithdrawCurrency(t.Context(), &WithdrawalRequest{Coin: currency.LTC, Chain: tc.chain, Address: "234234234", Amount: 0.1, AccountType: "FUND", ForceChain: tc.forceChain, Questionnaire: tc.questionnaire})
				if tc.err != nil {
					require.ErrorIs(t, err, tc.err, "WithdrawCurrency must reject the questionnaire")
					assert.Empty(t, sent(), "WithdrawCurrency should send nothing")
					return
				}
				require.NoError(t, err, "WithdrawCurrency must not error")
				var body map[string]any
				require.NoError(t, json.Unmarshal([]byte(sent()), &body), "WithdrawCurrency must send one request")
				questionnaire, ok := body["questionnaire"].(string)
				require.True(t, ok, "WithdrawCurrency must send the questionnaire as a string")
				assert.JSONEq(t, tc.exp, questionnaire, "WithdrawCurrency should send the questionnaire")
				forceChain, ok := body["forceChain"]
				if tc.forceChain == 0 {
					assert.False(t, ok, "WithdrawCurrency should leave out the default forceChain")
					return
				}
				assert.Equal(t, float64(tc.forceChain), forceChain, "WithdrawCurrency should send forceChain")
			})
		}
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	isSelfWallet := true
	arg.Tag = "memo1"
	arg.FeeType = 1
	arg.RequestID = "test00001"
	arg.Questionnaire = &TravelRuleQuestionnaire{
		WalletType:                    new(uint64(1)),
		LegalType:                     "individual",
		IsSelfWallet:                  &isSelfWallet,
		FirstName:                     "Ahmet",
		LastName:                      "Yilmaz",
		TransactionPurpose:            "Long-term holding for retirement savings purpose",
		ProofOfIdentityType:           "ID_CARD",
		ProofOfIdentityNumber:         "12345678901",
		ProofOfIdentityIssuingCountry: "TUR",
		ProofOfIdentityExpiredDate:    time.Date(2030, time.June, 15, 0, 0, 0, 0, time.UTC),
	}
	result, err := e.WithdrawCurrency(t.Context(), arg)
	require.NoError(t, err, "WithdrawCurrency must not error")
	if mockTests && !e.HTTPRecording {
		exp := &WithdrawalResponse{
			ID: "10195",
		}
		assert.Equal(t, exp, result, "WithdrawCurrency should decode every field")
		return
	}
	assert.NotEmpty(t, result.ID, "WithdrawCurrency should return the withdrawal ID")
}

func TestCancelWithdrawal(t *testing.T) {
	t.Parallel()
	_, err := e.CancelWithdrawal(t.Context(), "")
	require.ErrorIs(t, err, errMissingWithdrawalID, "CancelWithdrawal must reject an empty withdrawal ID")
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.CancelWithdrawal(t.Context(), "12314")
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelWithdrawal(t.Context(), "12314")
	require.NoError(t, err, "CancelWithdrawal must not error")
	if mockTests && !e.HTTPRecording {
		exp := &StatusResponse{
			Status: true,
		}
		assert.Equal(t, exp, result, "CancelWithdrawal should decode every field")
		return
	}
	assert.True(t, result.Status.Bool(), "CancelWithdrawal should succeed")
}

func TestTravelRuleQuestionnaireEncode(t *testing.T) {
	t.Parallel()
	// The Brazil cases follow Bybit's Questionnaire - Brazil page, and those that encode include each of its examples.
	// Each runs for both endpoints, as encode tells them apart only by the field naming Brazil's own non-custodial wallet
	for _, tc := range []struct {
		name                      string
		q                         *TravelRuleQuestionnaire
		exp                       string
		depositErr, withdrawalErr error
	}{
		{name: "no legal type", q: &TravelRuleQuestionnaire{FirstName: "Rahul"}, depositErr: errLegalTypeRequired, withdrawalErr: errLegalTypeRequired},
		{name: "nothing set", q: &TravelRuleQuestionnaire{}, depositErr: errLegalTypeRequired, withdrawalErr: errLegalTypeRequired},
		{name: "no wallet type", q: &TravelRuleQuestionnaire{LegalType: "individual", FirstName: "Rahul", LastName: "Sharma"}, depositErr: errWalletTypeRequired, withdrawalErr: errWalletTypeRequired},
		{
			name:          "Brazil withdrawal to the user's own non-custodial wallet without a wallet type",
			q:             &TravelRuleQuestionnaire{UnhostedWalletType: new(uint64(0)), TransactionPurposeCategory: "servicesOrSalary"},
			depositErr:    errLegalTypeRequired,
			withdrawalErr: errWalletTypeRequired,
		},
		{
			name:          "Brazil deposit from the user's own non-custodial wallet without a wallet type",
			q:             &TravelRuleQuestionnaire{IsSelfWallet: new(true), TransactionPurposeCategory: "servicesOrSalary"},
			depositErr:    errWalletTypeRequired,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name:          "Brazil custodial wallet without a legal type",
			q:             &TravelRuleQuestionnaire{WalletType: new(uint64(0)), VirtualAssetServiceProviderCode: "EXAMPLE_VASP", TransactionPurposeCategory: "cryptoTrade"},
			depositErr:    errLegalTypeRequired,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name:          "Brazil custodial wallet answering both ownership fields without a legal type",
			q:             &TravelRuleQuestionnaire{WalletType: new(uint64(0)), IsSelfWallet: new(true), UnhostedWalletType: new(uint64(0)), TransactionPurposeCategory: "cryptoTrade"},
			depositErr:    errLegalTypeRequired,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name:          "Brazil custodial wallet answering the economic group without a legal type",
			q:             &TravelRuleQuestionnaire{WalletType: new(uint64(0)), SameEconomicGroup: new(false), TransactionPurposeCategory: "cryptoTrade"},
			depositErr:    errLegalTypeRequired,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name:          "Brazil withdrawal to someone else's non-custodial wallet without a legal type",
			q:             &TravelRuleQuestionnaire{WalletType: new(uint64(1)), UnhostedWalletType: new(uint64(1)), TransactionPurposeCategory: "giftDonation"},
			depositErr:    errLegalTypeRequired,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name:          "Brazil deposit from someone else's non-custodial wallet without a legal type",
			q:             &TravelRuleQuestionnaire{WalletType: new(uint64(1)), IsSelfWallet: new(false), TransactionPurposeCategory: "giftDonation"},
			depositErr:    errLegalTypeRequired,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name:          "Brazil non-custodial wallet the user's own by isSelfWallet and someone else's by unhostWalletType",
			q:             &TravelRuleQuestionnaire{WalletType: new(uint64(1)), IsSelfWallet: new(true), UnhostedWalletType: new(uint64(1)), TransactionPurposeCategory: "giftDonation"},
			exp:           `{"isSelfWallet":true,"transactionPurposeCategory":"giftDonation","unhostWalletType":1,"walletType":1}`,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name:       "Brazil non-custodial wallet the user's own by unhostWalletType and someone else's by isSelfWallet",
			q:          &TravelRuleQuestionnaire{WalletType: new(uint64(1)), IsSelfWallet: new(false), UnhostedWalletType: new(uint64(0)), TransactionPurposeCategory: "giftDonation"},
			exp:        `{"isSelfWallet":false,"transactionPurposeCategory":"giftDonation","unhostWalletType":0,"walletType":1}`,
			depositErr: errLegalTypeRequired,
		},
		{name: "own non-custodial wallet in another zone without a legal type", q: &TravelRuleQuestionnaire{WalletType: new(uint64(1)), IsSelfWallet: new(true)}, depositErr: errLegalTypeRequired, withdrawalErr: errLegalTypeRequired},
		{
			name:          "own non-custodial wallet by unhostWalletType in another zone without a legal type",
			q:             &TravelRuleQuestionnaire{WalletType: new(uint64(1)), UnhostedWalletType: new(uint64(0))},
			depositErr:    errLegalTypeRequired,
			withdrawalErr: errLegalTypeRequired,
		},
		{name: "economic group answer alone", q: &TravelRuleQuestionnaire{SameEconomicGroup: new(false)}, depositErr: errLegalTypeRequired, withdrawalErr: errLegalTypeRequired},
		{name: "Brazil purpose category alone", q: &TravelRuleQuestionnaire{TransactionPurposeCategory: "giftDonation"}, depositErr: errLegalTypeRequired, withdrawalErr: errLegalTypeRequired},
		{
			name:          "Brazil on-chain company from 50,000 USD without a wallet type",
			q:             &TravelRuleQuestionnaire{LegalType: "company", CompanyName: "Example Ltda.", SameEconomicGroup: new(false), TransactionPurposeCategory: "cryptoTrade"},
			depositErr:    errWalletTypeRequired,
			withdrawalErr: errWalletTypeRequired,
		},
		{
			name:          "Brazil deposit from someone else's non-custodial wallet with the economic group but no wallet or legal type",
			q:             &TravelRuleQuestionnaire{IsSelfWallet: new(false), SameEconomicGroup: new(true), TransactionPurposeCategory: "cryptoTrade"},
			depositErr:    errLegalTypeRequired,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name:          "Brazil withdrawal to someone else's non-custodial wallet with the economic group but no wallet or legal type",
			q:             &TravelRuleQuestionnaire{UnhostedWalletType: new(uint64(1)), SameEconomicGroup: new(true), TransactionPurposeCategory: "cryptoTrade"},
			depositErr:    errLegalTypeRequired,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name:          "Brazil deposit from the user's own non-custodial wallet with the economic group but no wallet type",
			q:             &TravelRuleQuestionnaire{IsSelfWallet: new(true), SameEconomicGroup: new(false), TransactionPurposeCategory: "ownAccountTransfer"},
			depositErr:    errWalletTypeRequired,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name:          "Brazil withdrawal to the user's own non-custodial wallet with the economic group but no wallet type",
			q:             &TravelRuleQuestionnaire{UnhostedWalletType: new(uint64(0)), SameEconomicGroup: new(false), TransactionPurposeCategory: "ownAccountTransfer"},
			depositErr:    errLegalTypeRequired,
			withdrawalErr: errWalletTypeRequired,
		},
		{
			name:          "Brazil custodial wallet's VASP code with the economic group but no wallet or legal type",
			q:             &TravelRuleQuestionnaire{VirtualAssetServiceProviderCode: "EXAMPLE_VASP", SameEconomicGroup: new(false), TransactionPurposeCategory: "cryptoTrade"},
			depositErr:    errLegalTypeRequired,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name:          "Brazil undocumented wallet type answering both ownership fields without a legal type",
			q:             &TravelRuleQuestionnaire{WalletType: new(uint64(2)), IsSelfWallet: new(true), UnhostedWalletType: new(uint64(0)), TransactionPurposeCategory: "ownAccountTransfer"},
			depositErr:    errLegalTypeRequired,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name: "every field of the other zones",
			q: &TravelRuleQuestionnaire{
				WalletType:                      new(uint64(0)),
				LegalType:                       "company",
				VirtualAssetServiceProviderCode: "EXAMPLE_VASP",
				IsSelfWallet:                    new(false),
				FirstName:                       "John",
				LastName:                        "Smith",
				CompanyName:                     "Example LLC",
				TransactionPurpose:              "Settlement of an invoice for services",
				ProofOfIdentityType:             "OTHER",
				ProofOfIdentityNumber:           "BIN1234567890",
				ProofOfIdentityIssuingCountry:   "KAZ",
				ProofOfIdentityExpiredDate:      time.Date(2099, time.December, 31, 0, 0, 0, 0, time.UTC),
				RepresentativeFirstName:         "Min-jun",
				RepresentativeLastName:          "Kim",
			},
			exp: `{"companyName":"Example LLC","firstName":"John","isSelfWallet":false,"lastName":"Smith","legalType":"company",` +
				`"poiExpiredDate":"2099-12-31","poiIssuingCountry":"KAZ","poiNumber":"BIN1234567890","poiType":"OTHER",` +
				`"representativeFirstName":"Min-jun","representativeLastName":"Kim","transactionPurpose":"Settlement of an invoice for services",` +
				`"vaspCode":"EXAMPLE_VASP","walletType":0}`,
		},
		{
			name: "Brazil internal transfer below 50,000 USD",
			q:    &TravelRuleQuestionnaire{SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"},
			exp:  `{"sameEconomicGroup":"no","transactionPurposeCategory":"giftDonation"}`,
		},
		{
			name: "Brazil internal transfer within an economic group",
			q:    &TravelRuleQuestionnaire{SameEconomicGroup: new(true), TransactionPurposeCategory: "ownAccountTransfer"},
			exp:  `{"sameEconomicGroup":"yes","transactionPurposeCategory":"ownAccountTransfer"}`,
		},
		{
			name: "Brazil internal transfer of 50,000 USD or more with its purpose detail",
			q:    &TravelRuleQuestionnaire{SameEconomicGroup: new(false), TransactionPurposeCategory: "familyTransfers", TransactionPurposeDetail: "familyAid"},
			exp:  `{"sameEconomicGroup":"no","transactionPurposeCategory":"familyTransfers","transactionPurposeDetail":"familyAid"}`,
		},
		{
			name: "Brazil internal transfer for another purpose with its text",
			q:    &TravelRuleQuestionnaire{SameEconomicGroup: new(false), TransactionPurposeCategory: "other", TransactionPurposeText: "Repayment of a family loan"},
			exp:  `{"sameEconomicGroup":"no","transactionPurposeCategory":"other","transactionPurposeText":"Repayment of a family loan"}`,
		},
		{
			name: "Brazil internal transfer within an economic group of 50,000 USD or more with its purpose detail",
			q:    &TravelRuleQuestionnaire{SameEconomicGroup: new(true), TransactionPurposeCategory: "servicesOrSalary", TransactionPurposeDetail: "technologySoftware"},
			exp:  `{"sameEconomicGroup":"yes","transactionPurposeCategory":"servicesOrSalary","transactionPurposeDetail":"technologySoftware"}`,
		},
		{
			name: "Brazil internal transfer within an economic group for another purpose with 15 characters of text",
			q:    &TravelRuleQuestionnaire{SameEconomicGroup: new(true), TransactionPurposeCategory: "other", TransactionPurposeText: "Loan repayments"},
			exp:  `{"sameEconomicGroup":"yes","transactionPurposeCategory":"other","transactionPurposeText":"Loan repayments"}`,
		},
		{
			name: "Brazil internal transfer of 50,000 USD or more for an investment with its purpose detail",
			q:    &TravelRuleQuestionnaire{SameEconomicGroup: new(false), TransactionPurposeCategory: "investmentOrProperty", TransactionPurposeDetail: "stocks"},
			exp:  `{"sameEconomicGroup":"no","transactionPurposeCategory":"investmentOrProperty","transactionPurposeDetail":"stocks"}`,
		},
		{
			name: "Brazil internal transfer within an economic group of 50,000 USD or more for family with its purpose detail",
			q:    &TravelRuleQuestionnaire{SameEconomicGroup: new(true), TransactionPurposeCategory: "familyTransfers", TransactionPurposeDetail: "familyAid"},
			exp:  `{"sameEconomicGroup":"yes","transactionPurposeCategory":"familyTransfers","transactionPurposeDetail":"familyAid"}`,
		},
		{
			name: "Brazil internal transfer of 50,000 USD or more for services with its purpose detail",
			q:    &TravelRuleQuestionnaire{SameEconomicGroup: new(false), TransactionPurposeCategory: "servicesOrSalary", TransactionPurposeDetail: "technologySoftware"},
			exp:  `{"sameEconomicGroup":"no","transactionPurposeCategory":"servicesOrSalary","transactionPurposeDetail":"technologySoftware"}`,
		},
		{
			name: "Brazil internal transfer within an economic group of 50,000 USD or more for an investment with its purpose detail",
			q:    &TravelRuleQuestionnaire{SameEconomicGroup: new(true), TransactionPurposeCategory: "investmentOrProperty", TransactionPurposeDetail: "stocks"},
			exp:  `{"sameEconomicGroup":"yes","transactionPurposeCategory":"investmentOrProperty","transactionPurposeDetail":"stocks"}`,
		},
		{
			name: "Brazil internal transfer with a zero expiry date in another location",
			q: &TravelRuleQuestionnaire{
				SameEconomicGroup:          new(false),
				TransactionPurposeCategory: "giftDonation",
				ProofOfIdentityExpiredDate: time.Time{}.In(time.FixedZone("BRT", -3*60*60)),
			},
			exp: `{"sameEconomicGroup":"no","transactionPurposeCategory":"giftDonation"}`,
		},
		{
			name: "Brazil deposit below 50,000 USD from an individual's custodial wallet",
			q: &TravelRuleQuestionnaire{
				WalletType:                      new(uint64(0)),
				VirtualAssetServiceProviderCode: "EXAMPLE_VASP",
				LegalType:                       "individual",
				FirstName:                       "Ana",
				LastName:                        "Silva",
				Country:                         "BRA",
				ProofOfIdentityType:             "CPF",
				ProofOfIdentityNumber:           "00000000000",
				TransactionPurposeCategory:      "other",
				TransactionPurposeText:          "Event fee",
			},
			exp: `{"country":"BRA","firstName":"Ana","lastName":"Silva","legalType":"individual","poiNumber":"00000000000","poiType":"CPF",` +
				`"transactionPurposeCategory":"other","transactionPurposeText":"Event fee","vaspCode":"EXAMPLE_VASP","walletType":0}`,
		},
		{
			name:       "Brazil withdrawal below 50,000 USD to the user's own non-custodial wallet",
			q:          &TravelRuleQuestionnaire{WalletType: new(uint64(1)), UnhostedWalletType: new(uint64(0)), TransactionPurposeCategory: "servicesOrSalary"},
			exp:        `{"transactionPurposeCategory":"servicesOrSalary","unhostWalletType":0,"walletType":1}`,
			depositErr: errLegalTypeRequired,
		},
		{
			name:          "Brazil deposit below 50,000 USD from the user's own non-custodial wallet",
			q:             &TravelRuleQuestionnaire{WalletType: new(uint64(1)), IsSelfWallet: new(true), TransactionPurposeCategory: "servicesOrSalary"},
			exp:           `{"isSelfWallet":true,"transactionPurposeCategory":"servicesOrSalary","walletType":1}`,
			withdrawalErr: errLegalTypeRequired,
		},
		{
			name:       "Brazil withdrawal from 50,000 USD to the user's own non-custodial wallet",
			q:          &TravelRuleQuestionnaire{WalletType: new(uint64(1)), UnhostedWalletType: new(uint64(0)), SameEconomicGroup: new(true), TransactionPurposeCategory: "ownAccountTransfer"},
			exp:        `{"sameEconomicGroup":"yes","transactionPurposeCategory":"ownAccountTransfer","unhostWalletType":0,"walletType":1}`,
			depositErr: errLegalTypeRequired,
		},
		{
			name: "Brazil withdrawal from 50,000 USD to a company's custodial wallet",
			q: &TravelRuleQuestionnaire{
				WalletType:                      new(uint64(0)),
				VirtualAssetServiceProviderCode: "EXAMPLE_VASP",
				LegalType:                       "company",
				CompanyName:                     "Example Ltda.",
				Country:                         "BRA",
				ProofOfIdentityType:             "CNPJ",
				ProofOfIdentityNumber:           "00000000000000",
				SameEconomicGroup:               new(false),
			},
			exp: `{"companyName":"Example Ltda.","country":"BRA","legalType":"company","poiNumber":"00000000000000","poiType":"CNPJ",` +
				`"sameEconomicGroup":"no","vaspCode":"EXAMPLE_VASP","walletType":0}`,
		},
		{
			name: "Brazil withdrawal from 50,000 USD to someone else's non-custodial wallet",
			q: &TravelRuleQuestionnaire{
				WalletType:                 new(uint64(1)),
				UnhostedWalletType:         new(uint64(1)),
				LegalType:                  "individual",
				FirstName:                  "Ana",
				LastName:                   "Silva",
				ProofOfIdentityType:        "CPF",
				ProofOfIdentityNumber:      "00000000000",
				SameEconomicGroup:          new(false),
				TransactionPurposeCategory: "familyTransfers",
				TransactionPurposeDetail:   "giftDonation",
			},
			exp: `{"firstName":"Ana","lastName":"Silva","legalType":"individual","poiNumber":"00000000000","poiType":"CPF","sameEconomicGroup":"no",` +
				`"transactionPurposeCategory":"familyTransfers","transactionPurposeDetail":"giftDonation","unhostWalletType":1,"walletType":1}`,
		},
	} {
		for _, endpoint := range []struct {
			name     string
			endpoint questionnaireEndpoint
			err      error
		}{
			{name: "deposit", endpoint: depositQuestionnaire, err: tc.depositErr},
			{name: "withdrawal", endpoint: withdrawalQuestionnaire, err: tc.withdrawalErr},
		} {
			t.Run(tc.name+"/"+endpoint.name, func(t *testing.T) {
				t.Parallel()
				got, err := tc.q.encode(endpoint.endpoint)
				if endpoint.err != nil {
					require.ErrorIs(t, err, endpoint.err, "encode must reject the questionnaire")
					return
				}
				require.NoError(t, err, "encode must not error")
				assert.JSONEq(t, tc.exp, got, "encode should send every field set, and only those")
			})
		}
	}
}

func TestTravelRuleQuestionnaireInternalTransfer(t *testing.T) {
	t.Parallel()
	zeroWithOffset, err := time.Parse(time.RFC3339, "0001-01-01T00:00:00+00:00")
	require.NoError(t, err, "time.Parse must not error")
	for _, tc := range []struct {
		name string
		q    *TravelRuleQuestionnaire
		exp  bool
	}{
		{name: "Brazil internal transfer", q: &TravelRuleQuestionnaire{SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}, exp: true},
		{
			name: "Brazil internal transfer with a purpose detail",
			q:    &TravelRuleQuestionnaire{SameEconomicGroup: new(true), TransactionPurposeCategory: "familyTransfers", TransactionPurposeDetail: "familyAid"},
			exp:  true,
		},
		{
			name: "Brazil internal transfer with purpose text",
			q:    &TravelRuleQuestionnaire{SameEconomicGroup: new(false), TransactionPurposeCategory: "other", TransactionPurposeText: "Repayment of a shared expense"},
			exp:  true,
		},
		{
			name: "Brazil internal transfer with a zero expiry date in another location",
			q: &TravelRuleQuestionnaire{
				ProofOfIdentityExpiredDate: time.Time{}.In(time.FixedZone("BRT", -3*60*60)),
				SameEconomicGroup:          new(false),
				TransactionPurposeCategory: "giftDonation",
			},
			exp: true,
		},
		{
			name: "Brazil internal transfer with a zero expiry date in local time",
			q:    &TravelRuleQuestionnaire{ProofOfIdentityExpiredDate: time.Time{}.Local(), SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"},
			exp:  true,
		},
		{
			name: "Brazil internal transfer with a zero expiry date parsed with an offset",
			q:    &TravelRuleQuestionnaire{ProofOfIdentityExpiredDate: zeroWithOffset, SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"},
			exp:  true,
		},
		{name: "economic group without a purpose category", q: &TravelRuleQuestionnaire{SameEconomicGroup: new(false)}},
		{name: "purpose category without the economic group", q: &TravelRuleQuestionnaire{TransactionPurposeCategory: "giftDonation"}},
		{name: "with a wallet type", q: &TravelRuleQuestionnaire{WalletType: new(uint64(1)), SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}},
		{name: "with a legal type", q: &TravelRuleQuestionnaire{LegalType: "individual", SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}},
		{name: "with a VASP code", q: &TravelRuleQuestionnaire{VirtualAssetServiceProviderCode: "EXAMPLE_VASP", SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}},
		{name: "with isSelfWallet true", q: &TravelRuleQuestionnaire{IsSelfWallet: new(true), SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}},
		{name: "with isSelfWallet false", q: &TravelRuleQuestionnaire{IsSelfWallet: new(false), SameEconomicGroup: new(true), TransactionPurposeCategory: "cryptoTrade"}},
		{name: "with unhostWalletType 0", q: &TravelRuleQuestionnaire{UnhostedWalletType: new(uint64(0)), SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}},
		{name: "with unhostWalletType 1", q: &TravelRuleQuestionnaire{UnhostedWalletType: new(uint64(1)), SameEconomicGroup: new(true), TransactionPurposeCategory: "cryptoTrade"}},
		{name: "with a first name", q: &TravelRuleQuestionnaire{FirstName: "Ana", SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}},
		{name: "with a last name", q: &TravelRuleQuestionnaire{LastName: "Silva", SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}},
		{name: "with a company name", q: &TravelRuleQuestionnaire{CompanyName: "Example Ltda.", SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}},
		{name: "with a country", q: &TravelRuleQuestionnaire{Country: "BRA", SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}},
		{
			name: "with the other zones' purpose",
			q:    &TravelRuleQuestionnaire{TransactionPurpose: "Settlement of an invoice for services", SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"},
		},
		{name: "with a document type", q: &TravelRuleQuestionnaire{ProofOfIdentityType: "CPF", SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}},
		{name: "with a document number", q: &TravelRuleQuestionnaire{ProofOfIdentityNumber: "00000000000", SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"}},
		{
			name: "with a document issuing country",
			q:    &TravelRuleQuestionnaire{ProofOfIdentityIssuingCountry: "KAZ", SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"},
		},
		{
			name: "with a document expiry date",
			q: &TravelRuleQuestionnaire{
				ProofOfIdentityExpiredDate: time.Date(2099, time.December, 31, 0, 0, 0, 0, time.UTC),
				SameEconomicGroup:          new(false),
				TransactionPurposeCategory: "giftDonation",
			},
		},
		{
			name: "with a representative's first name",
			q:    &TravelRuleQuestionnaire{RepresentativeFirstName: "Min-jun", SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"},
		},
		{
			name: "with a representative's last name",
			q:    &TravelRuleQuestionnaire{RepresentativeLastName: "Kim", SameEconomicGroup: new(false), TransactionPurposeCategory: "giftDonation"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.q.internalTransfer(), "internalTransfer should report only Brazil's internal transfer shape")
		})
	}
}

func TestTravelRuleQuestionnaireOwnNonCustodialWallet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		q                   *TravelRuleQuestionnaire
		deposit, withdrawal bool
	}{
		{name: "own by isSelfWallet", q: &TravelRuleQuestionnaire{WalletType: new(uint64(1)), IsSelfWallet: new(true), TransactionPurposeCategory: "giftDonation"}, deposit: true},
		{name: "own by unhostWalletType", q: &TravelRuleQuestionnaire{WalletType: new(uint64(1)), UnhostedWalletType: new(uint64(0)), TransactionPurposeCategory: "giftDonation"}, withdrawal: true},
		{name: "own by both fields", q: &TravelRuleQuestionnaire{WalletType: new(uint64(1)), IsSelfWallet: new(true), UnhostedWalletType: new(uint64(0)), TransactionPurposeCategory: "giftDonation"}, deposit: true, withdrawal: true},
		{name: "own without a wallet type", q: &TravelRuleQuestionnaire{IsSelfWallet: new(true), UnhostedWalletType: new(uint64(0)), TransactionPurposeCategory: "giftDonation"}, deposit: true, withdrawal: true},
		{name: "someone else's", q: &TravelRuleQuestionnaire{WalletType: new(uint64(1)), IsSelfWallet: new(false), UnhostedWalletType: new(uint64(1)), TransactionPurposeCategory: "giftDonation"}},
		{name: "custodial", q: &TravelRuleQuestionnaire{WalletType: new(uint64(0)), IsSelfWallet: new(true), UnhostedWalletType: new(uint64(0)), TransactionPurposeCategory: "giftDonation"}},
		{name: "undocumented wallet type", q: &TravelRuleQuestionnaire{WalletType: new(uint64(2)), IsSelfWallet: new(true), UnhostedWalletType: new(uint64(0)), TransactionPurposeCategory: "giftDonation"}},
		{name: "without a purpose category", q: &TravelRuleQuestionnaire{WalletType: new(uint64(1)), IsSelfWallet: new(true), UnhostedWalletType: new(uint64(0))}},
		{name: "ownership unsaid", q: &TravelRuleQuestionnaire{WalletType: new(uint64(1)), TransactionPurposeCategory: "giftDonation"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.deposit, tc.q.ownNonCustodialWallet(depositQuestionnaire), "ownNonCustodialWallet should read isSelfWallet on a deposit")
			assert.Equal(t, tc.withdrawal, tc.q.ownNonCustodialWallet(withdrawalQuestionnaire), "ownNonCustodialWallet should read unhostWalletType on a withdrawal")
		})
	}
}
