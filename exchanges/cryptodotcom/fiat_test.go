package cryptodotcom

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetFiatAccess(t *testing.T) {
	t.Parallel()
	t.Run("broker account is in the request envelope", func(t *testing.T) {
		t.Parallel()
		ex, sent := newEnvelopeRecorder(t, "private/fiat/fiat-access", `{"accesses":[]}`)
		_, err := ex.GetFiatAccess(t.Context(), "52e7c00f-1324-5a6a-bf6e-de445bde21a5")
		require.NoError(t, err, "GetFiatAccess must not error for a broker's user")
		_, err = ex.GetFiatAccess(t.Context(), "")
		require.NoError(t, err, "GetFiatAccess must not error for the account itself")
		raws, bodies := sent()
		require.Len(t, bodies, 2, "GetFiatAccess must send two requests")
		assert.Equal(t, "52e7c00f-1324-5a6a-bf6e-de445bde21a5", bodies[0].OnBehalfOfAccountUUID, "the broker's user should be named beside the params")
		assert.JSONEq(t, `{}`, string(bodies[0].Params), "the params should be unchanged")
		assert.NotContains(t, raws[1], "on_behalf_of_account_uuid", "no user should be named for the account itself")
	})
	ex, sent := newSignedRecorder(t, "private/fiat/fiat-access", `{"accesses":[]}`)
	_, err := ex.GetFiatAccess(t.Context(), "")
	require.NoError(t, err, "GetFiatAccess must not error")
	params := sent()
	require.Len(t, params, 1, "GetFiatAccess must send one request")
	assert.JSONEq(t, `{}`, params[0], "GetFiatAccess should send empty params")

	_, err = newResponseServerExchange(t, `{"id":1,"method":"private/fiat/fiat-access","code":0,"result":null}`).GetFiatAccess(t.Context(), "")
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetFiatAccess should error for a null result")
	_, err = newUnavailableServerExchange(t).GetFiatAccess(t.Context(), "")
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFiatAccess should return the request's failure")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFiatAccess(t.Context(), "")
	require.NoError(t, err, "GetFiatAccess must not error")
	if mockTests {
		exp := []FiatAccessResponse{
			{Currency: currency.USD, PaymentNetwork: PaymentNetworkUSACH, DepositEnabled: true, WithdrawalEnabled: true},
			{Currency: currency.EUR, PaymentNetwork: PaymentNetworkOpenPaydSEPA, DepositEnabled: true},
		}
		assert.Equal(t, exp, result, "GetFiatAccess should decode every field")
	} else {
		for i := range result {
			assert.NotEmptyf(t, result[i].PaymentNetwork, "GetFiatAccess should name access %d's payment network", i)
		}
	}
}

func TestGetFiatDepositInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetFiatDepositInfo(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFiatDepositInfo must refuse a nil request")

	ex, sent := newSignedRecorder(t, "private/fiat/fiat-deposit-info", `{"deposit_info_list":[]}`)
	_, err = ex.GetFiatDepositInfo(t.Context(), &FiatPaymentNetworksRequest{PaymentNetworks: []string{PaymentNetworkUSDCubix, PaymentNetworkUSDSWIFT}})
	require.NoError(t, err, "GetFiatDepositInfo must not error with every param")
	_, err = ex.GetFiatDepositInfo(t.Context(), &FiatPaymentNetworksRequest{})
	require.NoError(t, err, "GetFiatDepositInfo must not error without params")
	params := sent()
	require.Len(t, params, 2, "GetFiatDepositInfo must send two requests")
	assert.JSONEq(t, `{"payment_networks":"usd_cubix, usd_swift"}`, params[0], "GetFiatDepositInfo should send the payment networks as the docs' example lists them")
	assert.JSONEq(t, `{}`, params[1], "GetFiatDepositInfo should send no params when none are set")

	_, err = newResponseServerExchange(t, `{"id":1,"method":"private/fiat/fiat-deposit-info","code":0,"result":null}`).GetFiatDepositInfo(t.Context(), &FiatPaymentNetworksRequest{})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetFiatDepositInfo should error for a null result")
	_, err = newUnavailableServerExchange(t).GetFiatDepositInfo(t.Context(), &FiatPaymentNetworksRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFiatDepositInfo should return the request's failure")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFiatDepositInfo(t.Context(), &FiatPaymentNetworksRequest{PaymentNetworks: []string{PaymentNetworkUSDCubix, PaymentNetworkUSDSWIFT, PaymentNetworkOpenPaydSEPA, PaymentNetworkUKFPS}})
	require.NoError(t, err, "GetFiatDepositInfo must not error")
	if mockTests {
		exp := []FiatDepositInfoResponse{
			{
				PaymentNetwork: PaymentNetworkUSDCubix,
				Currency:       currency.USD,
				BankDetails: FiatDepositBankDetails{
					CubixPartnerName:   "Crypto.com",
					CubixAccountName:   "Foris Dax Inc",
					CubixAccountID:     "48e8431d-2026-41d4-a872-b1ed00db8626",
					CubixAccountNumber: "5859",
					Meta:               json.RawMessage(`null`),
				},
			},
			{
				PaymentNetwork: PaymentNetworkUSDSWIFT,
				Currency:       currency.USD,
				BankDetails: FiatDepositBankDetails{
					BankName:           "Customers Bank",
					BankAddress:        "701 Reading Avenue, West Reading, Pennsylvania 19611",
					RoutingNumber:      "031302971",
					AccountNumber:      "5415859",
					RecipientName:      "FORIS DAX LIMITED",
					RecipientAddress:   "P.O. BOX 31910, 20 GENESIS CLOSE GRAND CAYMAN",
					BankIdentifierCode: "CUESUS33",
					ReferenceCode:      "676938157158298",
					Meta:               json.RawMessage(`null`),
				},
			},
			{
				PaymentNetwork: PaymentNetworkOpenPaydSEPA,
				Currency:       currency.EUR,
				BankDetails: FiatDepositBankDetails{
					AccountHolderName:              "Example Holdings Malta Limited",
					BankName:                       "Example Bank Malta",
					BankAddress:                    "1 Example Square, Valletta VLT 1000",
					BankCountry:                    "MT",
					BankIdentifierCode:             "EXMPMTMT",
					InternationalBankAccountNumber: "MT00EXMP00000000000000012345678",
					ReferenceCode:                  "CDCX1234567",
					AccountType:                    "IBAN",
					Meta:                           json.RawMessage(`{"note":"Include the reference code"}`),
				},
			},
			{
				PaymentNetwork: PaymentNetworkUKFPS,
				Currency:       currency.GBP,
				BankDetails: FiatDepositBankDetails{
					AccountHolderName: "Example Holdings UK Limited",
					BankName:          "Example Bank UK",
					BankAddress:       "1 Example Lane, London EC1A 1AA",
					BankCountry:       "GB",
					AccountNumber:     "12345678",
					ReferenceCode:     "CDCX7654321",
					SortCode:          "00-00-00",
					AccountType:       "Current",
					Meta:              json.RawMessage(`null`),
				},
			},
		}
		assert.Equal(t, exp, result, "GetFiatDepositInfo should decode every field")
	} else {
		for i := range result {
			assert.NotEmptyf(t, result[i].PaymentNetwork, "GetFiatDepositInfo should name deposit details %d's payment network", i)
		}
	}
}

// fiatHistoryValidationCases are the fiat history requests both fiat history methods must refuse
var fiatHistoryValidationCases = []struct {
	name string
	req  *FiatHistoryRequest
	err  error
}{
	{name: "a nil request", req: nil, err: common.ErrNilPointer},
	{name: "a request without a page size", req: &FiatHistoryRequest{}, err: errPageSizeRequired},
	{name: "an end without a start", req: &FiatHistoryRequest{PageSize: 10, EndTime: time.UnixMilli(1781127400000)}, err: common.ErrDateUnset},
	{name: "a window starting after it ends", req: &FiatHistoryRequest{PageSize: 10, StartTime: time.UnixMilli(1781127400000), EndTime: time.UnixMilli(1781126400000)}, err: common.ErrStartAfterEnd},
	{name: "a start before the Unix epoch", req: &FiatHistoryRequest{PageSize: 10, StartTime: time.UnixMilli(-1)}, err: common.ErrTimeBeforeUnixEpoch},
	{name: "a window before the Unix epoch", req: &FiatHistoryRequest{PageSize: 10, StartTime: time.UnixMilli(-2), EndTime: time.UnixMilli(-1)}, err: common.ErrTimeBeforeUnixEpoch},
}

func TestGetFiatDepositHistory(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same method
	t.Parallel()
	// The cases run in order on e, before the GetFiatDepositHistory calls below, so each also checks that a refusal
	// leaves nothing behind
	for _, tc := range fiatHistoryValidationCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.GetFiatDepositHistory(t.Context(), tc.req)
			require.ErrorIsf(t, err, tc.err, "GetFiatDepositHistory must refuse %+v", tc.req)
		})
	}

	ex, sent := newSignedRecorder(t, "private/fiat/fiat-deposit-history", `{"page":"0","page_size":"10","total":"0","transaction_history_list":[]}`)
	_, err := ex.GetFiatDepositHistory(t.Context(), &FiatHistoryRequest{Page: 3, PageSize: 10, StartTime: time.UnixMilli(1781126400000), EndTime: time.UnixMilli(1781127400000), PaymentNetworks: []string{PaymentNetworkUSDCubix}})
	require.NoError(t, err, "GetFiatDepositHistory must not error with every param")
	_, err = ex.GetFiatDepositHistory(t.Context(), &FiatHistoryRequest{PageSize: 10})
	require.NoError(t, err, "GetFiatDepositHistory must not error with only the required params")
	params := sent()
	require.Len(t, params, 2, "GetFiatDepositHistory must send two requests")
	assert.JSONEq(t, `{"page":"3","page_size":"10","start_time":"1781126400000","end_time":"1781127400000","payment_networks":"usd_cubix"}`, params[0], "GetFiatDepositHistory should send every param")
	assert.JSONEq(t, `{"page":"0","page_size":"10"}`, params[1], "GetFiatDepositHistory should send the first page, which is required, when no page is set")

	_, err = newResponseServerExchange(t, `{"id":1,"method":"private/fiat/fiat-deposit-history","code":0,"result":null}`).GetFiatDepositHistory(t.Context(), &FiatHistoryRequest{PageSize: 10})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetFiatDepositHistory should error for a null result")
	_, err = newUnavailableServerExchange(t).GetFiatDepositHistory(t.Context(), &FiatHistoryRequest{PageSize: 10})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFiatDepositHistory should return the request's failure")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFiatDepositHistory(t.Context(), &FiatHistoryRequest{PageSize: 2, StartTime: time.UnixMilli(1778140000000), EndTime: time.UnixMilli(1778141000000), PaymentNetworks: []string{PaymentNetworkUSACH}})
	require.NoError(t, err, "GetFiatDepositHistory must not error")
	if mockTests {
		exp := &FiatTransactionHistoryResponse{
			PageSize: 2,
			Total:    41,
			Transactions: []FiatTransaction{
				{
					ID:                  "c2669ca7-35a2-464c-8114-2313912c6d76",
					Currency:            currency.USD,
					Amount:              preciseNumber("100.0"),
					FeeCurrency:         currency.USD,
					FeeAmount:           preciseNumber("0.5"),
					Fee:                 preciseNumber("0.5"),
					PaymentNetwork:      PaymentNetworkUSACH,
					Status:              FiatTransactionStatusCompleted,
					CreatedAt:           types.Time(time.UnixMilli(1778140550953)),
					UpdatedAt:           types.Time(time.UnixMilli(1778140573431)),
					CompletedAt:         types.Time(time.UnixMilli(1778140573431)),
					VendorTransactionID: "N89940DKZD",
					Sender:              &FiatTransactionParty{AccountIdentifierValue: "****6789"},
				},
				{
					ID:                  "f5527db9-c0ca-4d82-b3f8-4470c3398384",
					Currency:            currency.USD,
					Amount:              preciseNumber("100.0"),
					FeeCurrency:         currency.USD,
					FeeAmount:           preciseNumber("0.0"),
					PaymentNetwork:      PaymentNetworkUSACH,
					Status:              FiatTransactionStatusCompleted,
					CreatedAt:           types.Time(time.UnixMilli(1778140412428)),
					UpdatedAt:           types.Time(time.UnixMilli(1778140429199)),
					CompletedAt:         types.Time(time.UnixMilli(1778140429199)),
					VendorTransactionID: "F6KSNMQV0B",
				},
			},
		}
		assert.Equal(t, exp, result, "GetFiatDepositHistory should decode every field")
	} else {
		assert.LessOrEqual(t, len(result.Transactions), 2, "GetFiatDepositHistory should return at most a page of deposits")
	}
}

func TestGetFiatWithdrawHistory(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same method
	t.Parallel()
	// The cases run in order on e, before the GetFiatWithdrawHistory calls below, so each also checks that a refusal
	// leaves nothing behind
	for _, tc := range fiatHistoryValidationCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.GetFiatWithdrawHistory(t.Context(), tc.req)
			require.ErrorIsf(t, err, tc.err, "GetFiatWithdrawHistory must refuse %+v", tc.req)
		})
	}

	ex, sent := newSignedRecorder(t, "private/fiat/fiat-withdraw-history", `{"page":"0","page_size":"10","total":"0","transaction_history_list":[]}`)
	_, err := ex.GetFiatWithdrawHistory(t.Context(), &FiatHistoryRequest{Page: 3, PageSize: 10, StartTime: time.UnixMilli(1781126400000), EndTime: time.UnixMilli(1781127400000), PaymentNetworks: []string{PaymentNetworkUSDCubix, PaymentNetworkUSDSWIFT}})
	require.NoError(t, err, "GetFiatWithdrawHistory must not error with every param")
	_, err = ex.GetFiatWithdrawHistory(t.Context(), &FiatHistoryRequest{PageSize: 10})
	require.NoError(t, err, "GetFiatWithdrawHistory must not error with only the required params")
	params := sent()
	require.Len(t, params, 2, "GetFiatWithdrawHistory must send two requests")
	assert.JSONEq(t, `{"page":"3","page_size":"10","start_time":"1781126400000","end_time":"1781127400000","payment_networks":"usd_cubix, usd_swift"}`, params[0], "GetFiatWithdrawHistory should send every param")
	assert.JSONEq(t, `{"page":"0","page_size":"10"}`, params[1], "GetFiatWithdrawHistory should send the first page, which is required, when no page is set")

	_, err = newResponseServerExchange(t, `{"id":1,"method":"private/fiat/fiat-withdraw-history","code":0,"result":null}`).GetFiatWithdrawHistory(t.Context(), &FiatHistoryRequest{PageSize: 10})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetFiatWithdrawHistory should error for a null result")
	_, err = newUnavailableServerExchange(t).GetFiatWithdrawHistory(t.Context(), &FiatHistoryRequest{PageSize: 10})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFiatWithdrawHistory should return the request's failure")

	// Serial too, so the case runs before the GetFiatWithdrawHistory call below
	t.Run("bare account ID", func(t *testing.T) {
		ex := newResponseServerExchange(t, testResponse("private/fiat/fiat-withdraw-history",
			`{"page":0,"page_size":1,"total":1,"transaction_history_list":[{"id":"a6a41d92-1cdc-4dd3-b845-85fa203405a2","account_id":6871391474021396480,"currency":"EUR","amount":"10","status":"pending","payment_network":"openpayd_exchange_sepa","created_at":1778553420579}]}`))
		history, err := ex.GetFiatWithdrawHistory(t.Context(), &FiatHistoryRequest{PageSize: 1})
		require.NoError(t, err, "GetFiatWithdrawHistory must accept a bare account ID")
		exp := &FiatTransactionHistoryResponse{
			PageSize: 1,
			Total:    1,
			Transactions: []FiatTransaction{{
				ID:             "a6a41d92-1cdc-4dd3-b845-85fa203405a2",
				AccountID:      "6871391474021396480",
				Currency:       currency.EUR,
				Amount:         preciseNumber("10"),
				PaymentNetwork: PaymentNetworkOpenPaydSEPA,
				Status:         FiatTransactionStatusPending,
				CreatedAt:      types.Time(time.UnixMilli(1778553420579)),
			}},
		}
		assert.Equal(t, exp, history, "GetFiatWithdrawHistory should keep every digit of a bare account ID")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFiatWithdrawHistory(t.Context(), &FiatHistoryRequest{PageSize: 2, StartTime: time.UnixMilli(1778200000000), EndTime: time.UnixMilli(1778600000000)})
	require.NoError(t, err, "GetFiatWithdrawHistory must not error")
	if mockTests {
		exp := &FiatTransactionHistoryResponse{
			PageSize: 2,
			Total:    132,
			Transactions: []FiatTransaction{
				{
					ID:                 "a6a41d92-1cdc-4dd3-b845-85fa203405a2",
					AccountID:          "6871391474021396480",
					Currency:           currency.EUR,
					Amount:             preciseNumber("10.0"),
					AmountInUSD:        preciseNumber("10.87"),
					FeeCurrency:        currency.EUR,
					FeeAmount:          preciseNumber("1.0"),
					FeeAmountInUSD:     preciseNumber("1.09"),
					PaymentNetwork:     PaymentNetworkOpenPaydSEPA,
					Status:             FiatTransactionStatusPending,
					CreatedAt:          types.Time(time.UnixMilli(1778553420579)),
					UpdatedAt:          types.Time(time.UnixMilli(1778553420643)),
					ClientWithdrawalID: "c1d2e3f4-a5b6-7890-cdef-123456789abc",
					Beneficiary:        &FiatTransactionParty{AccountIdentifierValue: "****6789"},
				},
				{
					ID:                  "fb372838-be75-4699-92c8-0db0efee6506",
					Currency:            currency.USD,
					Amount:              preciseNumber("100.0"),
					FeeCurrency:         currency.USD,
					FeeAmount:           preciseNumber("1.0"),
					PaymentNetwork:      PaymentNetworkUSACH,
					Status:              FiatTransactionStatusCompleted,
					CreatedAt:           types.Time(time.UnixMilli(1778212310417)),
					UpdatedAt:           types.Time(time.UnixMilli(1778212506975)),
					CompletedAt:         types.Time(time.UnixMilli(1778212506975)),
					VendorTransactionID: "db0fee89-6ab7-4431-b715-798655891555",
				},
			},
		}
		assert.Equal(t, exp, result, "GetFiatWithdrawHistory should decode every field")
	} else {
		assert.LessOrEqual(t, len(result.Transactions), 2, "GetFiatWithdrawHistory should return at most a page of withdrawals")
	}
}

func TestCreateFiatWithdrawal(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same method
	t.Parallel()
	// The cases run in order on e, before the CreateFiatWithdrawal calls below, so each also checks that a refusal
	// leaves nothing behind
	for _, tc := range []struct {
		name string
		req  *FiatWithdrawalRequest
		err  error
	}{
		{name: "a nil request", req: nil, err: common.ErrNilPointer},
		{name: "a withdrawal without a bank account", req: &FiatWithdrawalRequest{Amount: 1, Currency: currency.USD, PaymentNetwork: PaymentNetworkUSDSWIFT}, err: errBankAccountIDRequired},
		{name: "a withdrawal without an amount", req: &FiatWithdrawalRequest{BankAccountID: "b", Currency: currency.USD, PaymentNetwork: PaymentNetworkUSDSWIFT}, err: errInvalidAmount},
		{name: "a negative amount", req: &FiatWithdrawalRequest{BankAccountID: "b", Amount: -1, Currency: currency.USD, PaymentNetwork: PaymentNetworkUSDSWIFT}, err: errInvalidAmount},
		{name: "a withdrawal without a currency", req: &FiatWithdrawalRequest{BankAccountID: "b", Amount: 1, PaymentNetwork: PaymentNetworkUSDSWIFT}, err: currency.ErrCurrencyCodeEmpty},
		{name: "a withdrawal without a payment network", req: &FiatWithdrawalRequest{BankAccountID: "b", Amount: 1, Currency: currency.USD}, err: errPaymentNetworkRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.CreateFiatWithdrawal(t.Context(), tc.req)
			require.ErrorIsf(t, err, tc.err, "CreateFiatWithdrawal must refuse %+v", tc.req)
		})
	}

	ex, sent := newSignedRecorder(t, "private/fiat/fiat-create-withdraw", `{"id":"1"}`)
	_, err := ex.CreateFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{
		ClientWithdrawalID: "c1",
		BankAccountID:      "b1",
		Amount:             105,
		Currency:           currency.NewCode("aed"),
		PaymentNetwork:     PaymentNetworkAEDIPI,
		IntermediateBank: &FiatIntermediateBank{
			BankIdentifierType:  "SWIFT",
			BankIdentifierValue: "CHASUS33",
			BankName:            "JPMorgan Chase Bank",
			AddressLine1:        "270 Park Avenue",
			AddressLine2:        "New York, NY 10017",
		},
		BeneficiaryID:          "be1",
		AuthorisationID:        "au1",
		BankIdentifierValue:    "bi1",
		AccountIdentifierValue: "ai1",
	})
	require.NoError(t, err, "CreateFiatWithdrawal must not error with every param")
	_, err = ex.CreateFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{BankAccountID: "b2", Amount: 100, Currency: currency.EUR, PaymentNetwork: PaymentNetworkOpenPaydSEPA})
	require.NoError(t, err, "CreateFiatWithdrawal must not error with only the required params")
	params := sent()
	require.Len(t, params, 2, "CreateFiatWithdrawal must send two requests")
	assert.JSONEq(t, `{
		"client_wid": "c1",
		"account_id": "b1",
		"amount": "105",
		"currency": "AED",
		"payment_network": "aed_ipi",
		"intermediate_bank": {
			"bank_identifier_type": "SWIFT",
			"bank_identifier_value": "CHASUS33",
			"bank_name": "JPMorgan Chase Bank",
			"address_1": "270 Park Avenue",
			"address_2": "New York, NY 10017"
		},
		"beneficiary_id": "be1",
		"authorization_id": "au1",
		"bank_identifier_value": "bi1",
		"account_identifier_value": "ai1"
	}`, params[0], "CreateFiatWithdrawal should send every param, the currency in upper case")
	assert.JSONEq(t, `{"account_id":"b2","amount":"100","currency":"EUR","payment_network":"openpayd_exchange_sepa"}`, params[1], "CreateFiatWithdrawal should send only the required params when the others are unset")

	req := &FiatWithdrawalRequest{
		ClientWithdrawalID: "c1d2e3f4-a5b6-7890-cdef-123456789abc",
		BankAccountID:      "7d1e5a3b-2c4f-4e8a-9b6d-0f1a2b3c4d5e",
		Amount:             500,
		Currency:           currency.USD,
		PaymentNetwork:     PaymentNetworkUSDSWIFT,
		IntermediateBank: &FiatIntermediateBank{
			BankIdentifierType:  "SWIFT",
			BankIdentifierValue: "CHASUS33",
			BankName:            "JPMorgan Chase Bank",
			AddressLine1:        "270 Park Avenue",
			AddressLine2:        "New York, NY 10017",
		},
		BeneficiaryID:   "b5d7c1e2-3f4a-4b6c-8d9e-0a1b2c3d4e5f",
		AuthorisationID: "a9e8f7d6-c5b4-4a39-8281-7f6e5d4c3b2a",
	}
	_, err = newResponseServerExchange(t, `{"id":1,"method":"private/fiat/fiat-create-withdraw","code":0,"result":null}`).CreateFiatWithdrawal(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrNoResponse, "CreateFiatWithdrawal should error for a null result")
	_, err = newUnavailableServerExchange(t).CreateFiatWithdrawal(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "CreateFiatWithdrawal should return the request's failure")

	if !mockTests || e.HTTPRecording {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		bankAccounts, err := e.GetFiatBankAccounts(t.Context(), &FiatPaymentNetworksRequest{})
		require.NoError(t, err, "GetFiatBankAccounts must not error")
		account, network := fiatWithdrawalTestAccount(bankAccounts)
		if account == nil {
			t.Skip("no completed bank account is linked for fiat withdrawals")
		}
		quota, err := e.GetFiatTransactionQuota(t.Context(), network)
		require.NoError(t, err, "GetFiatTransactionQuota must not error")
		if !fiatQuotaAllowsMinimumWithdrawal(quota) {
			t.Skipf("the %s quota does not show room for a withdrawal of the minimum amount", network)
		}
		require.NotNil(t, quota.MinimumWithdrawalAmount.Amount, "the payment network must have a minimum withdrawal amount")
		req = &FiatWithdrawalRequest{BankAccountID: account.ID, Amount: *quota.MinimumWithdrawalAmount.Amount, Currency: account.Currency, PaymentNetwork: network}
	}
	result, err := e.CreateFiatWithdrawal(t.Context(), req)
	require.NoError(t, err, "CreateFiatWithdrawal must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FiatWithdrawalResponse{
			ID:                 "27f3b781-e8e4-4ae9-871e-0edd7f9deba9",
			ClientWithdrawalID: "c1d2e3f4-a5b6-7890-cdef-123456789abc",
			BankAccountID:      "7d1e5a3b-2c4f-4e8a-9b6d-0f1a2b3c4d5e",
			Status:             FiatTransactionStatusDebitProcessing,
			PaymentNetwork:     PaymentNetworkUSDSWIFT,
			Currency:           currency.USD,
			Amount:             preciseNumber("500.0"),
			AmountInUSD:        preciseNumber("500.0"),
			FeeCurrency:        currency.USD,
			FeeAmount:          preciseNumber("45.0"),
			BeneficiaryID:      "b5d7c1e2-3f4a-4b6c-8d9e-0a1b2c3d4e5f",
			AuthorisationID:    "a9e8f7d6-c5b4-4a39-8281-7f6e5d4c3b2a",
		}
		assert.Equal(t, exp, result, "CreateFiatWithdrawal should decode every field")
	} else {
		assert.NotEmpty(t, result.ID, "CreateFiatWithdrawal should return the withdrawal's ID")
	}
}

// fiatWithdrawalTestAccount returns the first completed bank account that takes withdrawals, as an expired one must be
// relinked first, and the first network it takes them on: the first it lists for withdrawals, or, where that list is
// null, which Crypto.com sends where it does not apply, the first it supports. It returns nil when no account takes
// withdrawals
func fiatWithdrawalTestAccount(accounts []FiatBankAccountResponse) (account *FiatBankAccountResponse, network string) {
	for i := range accounts {
		networks := accounts[i].WithdrawalPaymentNetworks
		if networks == nil {
			networks = accounts[i].SupportedPaymentNetworks
		}
		if accounts[i].Status == FiatBankAccountStatusCompleted && len(networks) > 0 {
			return &accounts[i], networks[0]
		}
	}
	return nil, ""
}

func TestFiatWithdrawalTestAccount(t *testing.T) {
	t.Parallel()
	type testCase struct {
		name     string
		accounts []FiatBankAccountResponse
		account  string
		network  string
	}
	run := func(tc testCase) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			account, network := fiatWithdrawalTestAccount(tc.accounts)
			if tc.account == "" {
				assert.Nil(t, account, "fiatWithdrawalTestAccount should return no account")
			} else if assert.NotNil(t, account, "fiatWithdrawalTestAccount should return an account") {
				assert.Equal(t, tc.account, account.ID, "fiatWithdrawalTestAccount should return the expected account")
			}
			assert.Equal(t, tc.network, network, "fiatWithdrawalTestAccount should return the expected network")
		})
	}
	for _, tc := range []testCase{
		{name: "no account"},
		{
			name:     "an account's withdrawal networks before those it supports",
			accounts: []FiatBankAccountResponse{{ID: "a", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_cubix", "usd_swift"}, WithdrawalPaymentNetworks: []string{"usd_swift"}}},
			account:  "a",
			network:  "usd_swift",
		},
		{
			name:     "the first of several withdrawal networks",
			accounts: []FiatBankAccountResponse{{ID: "a", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_cubix", "usd_fedwire", "usd_swift"}, WithdrawalPaymentNetworks: []string{"usd_swift", "usd_fedwire"}}},
			account:  "a",
			network:  "usd_swift",
		},
		{
			name:     "the first of several withdrawal networks where usd_swift is not first",
			accounts: []FiatBankAccountResponse{{ID: "a", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_swift", "usd_cubix"}, WithdrawalPaymentNetworks: []string{"usd_cubix", "usd_swift"}}},
			account:  "a",
			network:  "usd_cubix",
		},
		{
			name:     "the first supported network where the withdrawal networks are null",
			accounts: []FiatBankAccountResponse{{ID: "a", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_swift", "usd_cubix"}}},
			account:  "a",
			network:  "usd_swift",
		},
		{
			name: "the first completed account",
			accounts: []FiatBankAccountResponse{
				{ID: "a", Status: FiatBankAccountStatusExpired, SupportedPaymentNetworks: []string{"usd_cubix"}},
				{ID: "b", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_swift"}},
				{ID: "c", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_cubix"}},
			},
			account: "b",
			network: "usd_swift",
		},
		{
			name: "the first completed account where its withdrawal networks are null and the next lists them",
			accounts: []FiatBankAccountResponse{
				{ID: "a", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_cubix"}},
				{ID: "b", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_swift"}, WithdrawalPaymentNetworks: []string{"usd_swift"}},
			},
			account: "a",
			network: "usd_cubix",
		},
		{
			name: "the first completed account where it lists withdrawal networks and the next's are null",
			accounts: []FiatBankAccountResponse{
				{ID: "a", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_cubix", "usd_swift"}, WithdrawalPaymentNetworks: []string{"usd_cubix"}},
				{ID: "b", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_swift"}},
			},
			account: "a",
			network: "usd_cubix",
		},
		{
			name: "past a completed account with no withdrawal network",
			accounts: []FiatBankAccountResponse{
				{ID: "a", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_cubix"}, WithdrawalPaymentNetworks: []string{}},
				{ID: "b", Status: FiatBankAccountStatusCompleted},
				{ID: "c", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_swift"}},
			},
			account: "c",
			network: "usd_swift",
		},
		{
			name:     "none while no completed account takes withdrawals",
			accounts: []FiatBankAccountResponse{{ID: "a", Status: FiatBankAccountStatusExpired, SupportedPaymentNetworks: []string{"usd_cubix"}}, {ID: "b", Status: FiatBankAccountStatusCompleted, WithdrawalPaymentNetworks: []string{}}},
		},
		{
			name: "the first of every network where the withdrawal networks are null",
			accounts: []FiatBankAccountResponse{{ID: "a", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{
				PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire, PaymentNetworkUSDSWIFT, PaymentNetworkUSACH, PaymentNetworkOpenPaydSEPA, PaymentNetworkUKFPS, PaymentNetworkAEDIPI,
			}}},
			account: "a",
			network: PaymentNetworkUSDCubix,
		},
		{
			name: "the first of every network it lists for withdrawals",
			accounts: []FiatBankAccountResponse{{
				ID: "a", Status: FiatBankAccountStatusCompleted,
				SupportedPaymentNetworks: []string{
					PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire, PaymentNetworkUSDSWIFT, PaymentNetworkUSACH, PaymentNetworkOpenPaydSEPA, PaymentNetworkUKFPS, PaymentNetworkAEDIPI,
				},
				WithdrawalPaymentNetworks: []string{
					PaymentNetworkUSDSWIFT, PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire, PaymentNetworkUSACH, PaymentNetworkOpenPaydSEPA, PaymentNetworkUKFPS, PaymentNetworkAEDIPI,
				},
			}},
			account: "a",
			network: PaymentNetworkUSDSWIFT,
		},
		{
			name: "the first network of a USD account where the withdrawal networks are null",
			accounts: []FiatBankAccountResponse{{
				ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD,
				SupportedPaymentNetworks: []string{PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire, PaymentNetworkUSDSWIFT, PaymentNetworkUSACH},
			}},
			account: "a",
			network: PaymentNetworkUSDCubix,
		},
		{
			name: "the first network of a USD account where the withdrawal networks are null and usd_cubix is last",
			accounts: []FiatBankAccountResponse{{
				ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD,
				SupportedPaymentNetworks: []string{PaymentNetworkUSDFedwire, PaymentNetworkUSDSWIFT, PaymentNetworkUSACH, PaymentNetworkUSDCubix},
			}},
			account: "a",
			network: PaymentNetworkUSDFedwire,
		},
		{
			name: "the first network a USD account lists for withdrawals",
			accounts: []FiatBankAccountResponse{{
				ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD,
				SupportedPaymentNetworks:  []string{PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire, PaymentNetworkUSDSWIFT, PaymentNetworkUSACH},
				WithdrawalPaymentNetworks: []string{PaymentNetworkUSDSWIFT, PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire, PaymentNetworkUSACH},
			}},
			account: "a",
			network: PaymentNetworkUSDSWIFT,
		},
		{
			name: "the first network a USD account lists for withdrawals where usd_swift is last",
			accounts: []FiatBankAccountResponse{{
				ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD,
				SupportedPaymentNetworks:  []string{PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire, PaymentNetworkUSDSWIFT, PaymentNetworkUSACH},
				WithdrawalPaymentNetworks: []string{PaymentNetworkUSACH, PaymentNetworkUSDFedwire, PaymentNetworkUSDCubix, PaymentNetworkUSDSWIFT},
			}},
			account: "a",
			network: PaymentNetworkUSACH,
		},
		{
			name: "the first network of a USD account where the withdrawal networks are null and usd_swift is first",
			accounts: []FiatBankAccountResponse{{
				ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD,
				SupportedPaymentNetworks: []string{PaymentNetworkUSDSWIFT, PaymentNetworkUSACH, PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire},
			}},
			account: "a",
			network: PaymentNetworkUSDSWIFT,
		},
		{
			name: "the first network of a USD account where the withdrawal networks are null and us_ach is first",
			accounts: []FiatBankAccountResponse{{
				ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD,
				SupportedPaymentNetworks: []string{PaymentNetworkUSACH, PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire, PaymentNetworkUSDSWIFT},
			}},
			account: "a",
			network: PaymentNetworkUSACH,
		},
		{
			name: "the first network a USD account lists for withdrawals where usd_cubix is first",
			accounts: []FiatBankAccountResponse{{
				ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD,
				SupportedPaymentNetworks:  []string{PaymentNetworkUSDSWIFT, PaymentNetworkUSACH, PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire},
				WithdrawalPaymentNetworks: []string{PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire, PaymentNetworkUSDSWIFT, PaymentNetworkUSACH},
			}},
			account: "a",
			network: PaymentNetworkUSDCubix,
		},
		{
			name: "the first network a USD account lists for withdrawals where usd_fedwire is first",
			accounts: []FiatBankAccountResponse{{
				ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD,
				SupportedPaymentNetworks:  []string{PaymentNetworkUSDSWIFT, PaymentNetworkUSACH, PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire},
				WithdrawalPaymentNetworks: []string{PaymentNetworkUSDFedwire, PaymentNetworkUSDSWIFT, PaymentNetworkUSACH, PaymentNetworkUSDCubix},
			}},
			account: "a",
			network: PaymentNetworkUSDFedwire,
		},
		{
			name:     "the first supported network where the withdrawal networks are null and usd_swift is not first",
			accounts: []FiatBankAccountResponse{{ID: "a", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_cubix", "usd_swift"}}},
			account:  "a",
			network:  "usd_cubix",
		},
		{
			name: "the first completed account where a later one is in USD",
			accounts: []FiatBankAccountResponse{
				{ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.EUR, SupportedPaymentNetworks: []string{"openpayd_exchange_sepa"}},
				{ID: "b", Status: FiatBankAccountStatusCompleted, Currency: currency.USD, SupportedPaymentNetworks: []string{"usd_cubix"}},
			},
			account: "a",
			network: "openpayd_exchange_sepa",
		},
		{
			name: "the first completed account where a later one is in EUR",
			accounts: []FiatBankAccountResponse{
				{ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD, SupportedPaymentNetworks: []string{"usd_cubix"}},
				{ID: "b", Status: FiatBankAccountStatusCompleted, Currency: currency.EUR, SupportedPaymentNetworks: []string{"openpayd_exchange_sepa"}},
			},
			account: "a",
			network: "usd_cubix",
		},
	} {
		run(tc)
	}
	for _, a := range []struct {
		code    currency.Code
		network string
	}{
		{currency.USD, PaymentNetworkUSDCubix},
		{currency.USD, PaymentNetworkUSDFedwire},
		{currency.USD, PaymentNetworkUSDSWIFT},
		{currency.USD, PaymentNetworkUSACH},
		{currency.EUR, PaymentNetworkOpenPaydSEPA},
		{currency.GBP, PaymentNetworkUKFPS},
		{currency.AED, PaymentNetworkAEDIPI},
	} {
		run(testCase{
			name:     "none where a completed " + a.code.String() + " account supporting " + a.network + " lists no withdrawal network",
			accounts: []FiatBankAccountResponse{{ID: "a", Status: FiatBankAccountStatusCompleted, Currency: a.code, SupportedPaymentNetworks: []string{a.network}, WithdrawalPaymentNetworks: []string{}}},
		})
	}
	usdNetworks := []string{PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire, PaymentNetworkUSDSWIFT, PaymentNetworkUSACH}
	for _, first := range usdNetworks {
		for _, second := range usdNetworks {
			if first == second {
				continue
			}
			run(testCase{
				name:     "the first network of a USD account where the withdrawal networks are null and it supports only " + first + " and " + second,
				accounts: []FiatBankAccountResponse{{ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD, SupportedPaymentNetworks: []string{first, second}}},
				account:  "a",
				network:  first,
			})
			run(testCase{
				name: "the first network a USD account lists for withdrawals where it lists only " + first + " and " + second + " and supports them in the other order",
				accounts: []FiatBankAccountResponse{{
					ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD,
					SupportedPaymentNetworks: []string{second, first}, WithdrawalPaymentNetworks: []string{first, second},
				}},
				account: "a",
				network: first,
			})
			run(testCase{
				name:     "none where a completed USD account supporting only " + first + " and " + second + " lists no withdrawal network",
				accounts: []FiatBankAccountResponse{{ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD, SupportedPaymentNetworks: []string{first, second}, WithdrawalPaymentNetworks: []string{}}},
			})
			supported := []string{second, first}
			for _, network := range usdNetworks {
				if network != first && network != second {
					supported = append(supported, network)
				}
			}
			run(testCase{
				name: "the first network a USD account lists for withdrawals where it lists only " + first + " and " + second + " and supports all four with " + second + " first",
				accounts: []FiatBankAccountResponse{{
					ID: "a", Status: FiatBankAccountStatusCompleted, Currency: currency.USD,
					SupportedPaymentNetworks: supported, WithdrawalPaymentNetworks: []string{first, second},
				}},
				account: "a",
				network: first,
			})
		}
	}
	otherStatuses := []string{
		FiatBankAccountStatusPending, FiatBankAccountStatusSubmitted, FiatBankAccountStatusPendingAuthorise,
		FiatBankAccountStatusAuthenticated, FiatBankAccountStatusTransactionEnabled, FiatBankAccountStatusPendingProof,
		FiatBankAccountStatusProofSubmitted, FiatBankAccountStatusApproved, FiatBankAccountStatusRejected,
		FiatBankAccountStatusEscalated, FiatBankAccountStatusDeleted, FiatBankAccountStatusExpired,
	}
	listing, supporting := make([]FiatBankAccountResponse, len(otherStatuses)), make([]FiatBankAccountResponse, len(otherStatuses))
	for i, status := range otherStatuses {
		listing[i] = FiatBankAccountResponse{ID: status, Status: status, SupportedPaymentNetworks: []string{"usd_cubix"}, WithdrawalPaymentNetworks: []string{"usd_cubix"}}
		supporting[i] = FiatBankAccountResponse{ID: status, Status: status, SupportedPaymentNetworks: []string{"usd_cubix"}}
	}
	run(testCase{name: "none where no account is completed and each lists withdrawal networks", accounts: listing})
	run(testCase{name: "none where no account is completed and every withdrawal list is null", accounts: supporting})
	for _, status := range otherStatuses {
		run(testCase{
			name:     "none where the only account has status " + status,
			accounts: []FiatBankAccountResponse{{ID: "a", Status: status, SupportedPaymentNetworks: []string{"usd_cubix"}, WithdrawalPaymentNetworks: []string{"usd_cubix"}}},
		})
		run(testCase{
			name:     "none where the only account has status " + status + " and its withdrawal networks are null",
			accounts: []FiatBankAccountResponse{{ID: "a", Status: status, SupportedPaymentNetworks: []string{"usd_cubix"}}},
		})
		run(testCase{
			name: "past an account with status " + status,
			accounts: []FiatBankAccountResponse{
				{ID: "a", Status: status, SupportedPaymentNetworks: []string{"usd_cubix"}, WithdrawalPaymentNetworks: []string{"usd_cubix"}},
				{ID: "b", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_swift"}},
			},
			account: "b",
			network: "usd_swift",
		})
		run(testCase{
			name: "past an account with status " + status + " where its withdrawal networks are null",
			accounts: []FiatBankAccountResponse{
				{ID: "a", Status: status, SupportedPaymentNetworks: []string{"usd_cubix"}},
				{ID: "b", Status: FiatBankAccountStatusCompleted, SupportedPaymentNetworks: []string{"usd_swift"}},
			},
			account: "b",
			network: "usd_swift",
		})
	}
}

// fiatQuotaAllowsMinimumWithdrawal reports whether a payment network's quota, as decoded, shows room for a withdrawal of
// the network's minimum amount: a transaction left today and this month, on the network and in its currency, and of
// each amount quota left, more than nothing and no less than the minimum withdrawal in the same currency, taking the
// amounts left on the network and in its currency as in the reply's currency and RemainingDailyQuotaInUSD and
// RemainingMonthlyQuotaInUSD as in USD. A limit shows room only where the reply gives what is left of it, and either
// amount in USD only where there is a minimum in USD, as nothing else gives the withdrawal's value in USD. On a network
// in USD, its own minimum stands for a missing one in USD, both minimums apply to every amount, and the network's,
// which the withdrawal sends, must be no less than the one in USD. Crypto.com sends null where there is no limit
func fiatQuotaAllowsMinimumWithdrawal(q *FiatTransactionQuotaResponse) bool {
	for _, count := range [][2]*types.Number{
		{q.TransactionsPerDay, q.RemainingTransactionsDailyCount},
		{q.TransactionsPerMonth, q.RemainingTransactionsMonthlyCount},
		{q.CurrencyTransactionsPerDay, q.CurrencyRemainingTransactionsDailyCount},
		{q.CurrencyTransactionsPerMonth, q.CurrencyRemainingTransactionsMonthlyCount},
	} {
		if limit, left := count[0], count[1]; left == nil && limit != nil || left != nil && left.Float64() < 1 {
			return false
		}
	}
	minimum, minimumInUSD := q.MinimumWithdrawalAmount.Amount, q.MinimumWithdrawalAmountInUSD.Amount
	if q.Currency.Equal(currency.USD) {
		switch {
		case minimum == nil:
			minimum = minimumInUSD
		case minimumInUSD == nil || minimum.Float64() >= minimumInUSD.Float64():
			minimumInUSD = minimum
		default:
			return false
		}
	}
	if minimumInUSD == nil && (q.RemainingDailyQuotaInUSD.Amount != nil || q.RemainingMonthlyQuotaInUSD.Amount != nil) {
		return false
	}
	leaves := func(limit, left FiatCurrencyAmount, minimum *types.Number) bool {
		if left.Amount == nil {
			return limit.Amount == nil
		}
		return left.Amount.Float64() > 0 && (minimum == nil || left.Amount.Float64() >= minimum.Float64())
	}
	return leaves(q.DailyQuota, q.RemainingDailyQuota, minimum) && leaves(q.MonthlyQuota, q.RemainingMonthlyQuota, minimum) &&
		leaves(q.CurrencyDailyQuota, q.CurrencyRemainingDailyQuota, minimum) &&
		leaves(q.CurrencyMonthlyQuota, q.CurrencyRemainingMonthlyQuota, minimum) &&
		leaves(q.DailyQuotaInUSD, q.RemainingDailyQuotaInUSD, minimumInUSD) &&
		leaves(q.MonthlyQuotaInUSD, q.RemainingMonthlyQuotaInUSD, minimumInUSD)
}

func TestFiatQuotaAllowsMinimumWithdrawal(t *testing.T) {
	t.Parallel()
	number := func(f float64) *types.Number {
		n := types.Number(f)
		return &n
	}
	countsOf := func(q *FiatTransactionQuotaResponse) []**types.Number {
		return []**types.Number{&q.RemainingTransactionsDailyCount, &q.RemainingTransactionsMonthlyCount, &q.CurrencyRemainingTransactionsDailyCount, &q.CurrencyRemainingTransactionsMonthlyCount}
	}
	amountsOf := func(q *FiatTransactionQuotaResponse) []**types.Number {
		return []**types.Number{&q.RemainingDailyQuota.Amount, &q.RemainingMonthlyQuota.Amount, &q.CurrencyRemainingDailyQuota.Amount, &q.CurrencyRemainingMonthlyQuota.Amount}
	}
	amountsInUSDOf := func(q *FiatTransactionQuotaResponse) []**types.Number {
		return []**types.Number{&q.RemainingDailyQuotaInUSD.Amount, &q.RemainingMonthlyQuotaInUSD.Amount}
	}
	countLimitsOf := func(q *FiatTransactionQuotaResponse) []**types.Number {
		return []**types.Number{&q.TransactionsPerDay, &q.TransactionsPerMonth, &q.CurrencyTransactionsPerDay, &q.CurrencyTransactionsPerMonth}
	}
	limitsOf := func(q *FiatTransactionQuotaResponse) []**types.Number {
		return []**types.Number{&q.DailyQuota.Amount, &q.MonthlyQuota.Amount, &q.CurrencyDailyQuota.Amount, &q.CurrencyMonthlyQuota.Amount}
	}
	limitsInUSDOf := func(q *FiatTransactionQuotaResponse) []**types.Number {
		return []**types.Number{&q.DailyQuotaInUSD.Amount, &q.MonthlyQuotaInUSD.Amount}
	}
	usedOf := func(q *FiatTransactionQuotaResponse) []**types.Number {
		return []**types.Number{&q.UsedDailyQuota.Amount, &q.UsedMonthlyQuota.Amount, &q.CurrencyUsedDailyQuota.Amount, &q.CurrencyUsedMonthlyQuota.Amount}
	}
	usedInUSDOf := func(q *FiatTransactionQuotaResponse) []**types.Number {
		return []**types.Number{&q.UsedDailyQuotaInUSD.Amount, &q.UsedMonthlyQuotaInUSD.Amount}
	}
	madeOf := func(q *FiatTransactionQuotaResponse) []*types.Number {
		return []*types.Number{&q.TransactionsDailyCount, &q.TransactionsMonthlyCount, &q.CurrencyTransactionsDailyCount, &q.CurrencyTransactionsMonthlyCount}
	}
	limitAmountsOf := func(q *FiatTransactionQuotaResponse) []*FiatCurrencyAmount {
		return []*FiatCurrencyAmount{&q.DailyQuota, &q.MonthlyQuota, &q.CurrencyDailyQuota, &q.CurrencyMonthlyQuota}
	}
	usedAmountsOf := func(q *FiatTransactionQuotaResponse) []*FiatCurrencyAmount {
		return []*FiatCurrencyAmount{&q.UsedDailyQuota, &q.UsedMonthlyQuota, &q.CurrencyUsedDailyQuota, &q.CurrencyUsedMonthlyQuota}
	}
	leftAmountsOf := func(q *FiatTransactionQuotaResponse) []*FiatCurrencyAmount {
		return []*FiatCurrencyAmount{&q.RemainingDailyQuota, &q.RemainingMonthlyQuota, &q.CurrencyRemainingDailyQuota, &q.CurrencyRemainingMonthlyQuota}
	}
	limitAmountsInUSDOf := func(q *FiatTransactionQuotaResponse) []*FiatCurrencyAmount {
		return []*FiatCurrencyAmount{&q.DailyQuotaInUSD, &q.MonthlyQuotaInUSD}
	}
	usedAmountsInUSDOf := func(q *FiatTransactionQuotaResponse) []*FiatCurrencyAmount {
		return []*FiatCurrencyAmount{&q.UsedDailyQuotaInUSD, &q.UsedMonthlyQuotaInUSD}
	}
	leftAmountsInUSDOf := func(q *FiatTransactionQuotaResponse) []*FiatCurrencyAmount {
		return []*FiatCurrencyAmount{&q.RemainingDailyQuotaInUSD, &q.RemainingMonthlyQuotaInUSD}
	}
	quotaNames := []string{"on the network today", "on the network this month", "in the currency today", "in the currency this month"}
	quotaInUSDNames := []string{"in USD today", "in USD this month"}
	type quotaChange func(*FiatTransactionQuotaResponse)
	set := func(of func(*FiatTransactionQuotaResponse) []**types.Number, i int, amount float64) quotaChange {
		return func(q *FiatTransactionQuotaResponse) { *of(q)[i] = number(amount) }
	}
	unset := func(of func(*FiatTransactionQuotaResponse) []**types.Number, i int) quotaChange {
		return func(q *FiatTransactionQuotaResponse) { *of(q)[i] = nil }
	}
	minimums := func(minimum, minimumInUSD *types.Number) quotaChange {
		return func(q *FiatTransactionQuotaResponse) {
			q.MinimumWithdrawalAmount.Amount, q.MinimumWithdrawalAmountInUSD.Amount = minimum, minimumInUSD
		}
	}
	leaveEach := func(transactions, amount, amountInUSD float64) quotaChange {
		return func(q *FiatTransactionQuotaResponse) {
			for _, n := range countsOf(q) {
				*n = number(transactions)
			}
			for _, n := range amountsOf(q) {
				*n = number(amount)
			}
			for _, n := range amountsInUSDOf(q) {
				*n = number(amountInUSD)
			}
		}
	}
	limitEach := func(transactions, amount, amountInUSD float64) quotaChange {
		return func(q *FiatTransactionQuotaResponse) {
			for _, n := range countLimitsOf(q) {
				*n = number(transactions)
			}
			for _, n := range limitsOf(q) {
				*n = number(amount)
			}
			for _, n := range limitsInUSDOf(q) {
				*n = number(amountInUSD)
			}
		}
	}
	useEach := func(transactions, amount, amountInUSD float64) quotaChange {
		return func(q *FiatTransactionQuotaResponse) {
			for _, n := range madeOf(q) {
				*n = types.Number(transactions)
			}
			for _, n := range usedOf(q) {
				*n = number(amount)
			}
			for _, n := range usedInUSDOf(q) {
				*n = number(amountInUSD)
			}
		}
	}
	plenty := leaveEach(3, 100, 100)
	mostlyUsed := func(q *FiatTransactionQuotaResponse) {
		limitEach(10, 1000, 1000)(q)
		useEach(7, 900, 900)(q)
		plenty(q)
	}
	type testCase struct {
		name    string
		network currency.Code
		modify  []quotaChange
		allowed bool
	}
	// The amounts the documentation marks optional, in the network's currency and in USD
	optional := func(q *FiatTransactionQuotaResponse) []*FiatCurrencyAmount {
		return []*FiatCurrencyAmount{
			&q.CurrencyDailyQuota, &q.CurrencyMonthlyQuota, &q.CurrencyUsedDailyQuota, &q.CurrencyUsedMonthlyQuota,
			&q.CurrencyRemainingDailyQuota, &q.CurrencyRemainingMonthlyQuota,
		}
	}
	optionalInUSD := func(q *FiatTransactionQuotaResponse) []*FiatCurrencyAmount {
		return []*FiatCurrencyAmount{
			&q.MinimumWithdrawalAmountInUSD, &q.DailyQuotaInUSD, &q.MonthlyQuotaInUSD, &q.UsedDailyQuotaInUSD,
			&q.UsedMonthlyQuotaInUSD, &q.RemainingDailyQuotaInUSD, &q.RemainingMonthlyQuotaInUSD,
		}
	}
	nameCurrency := func(code currency.Code, amounts ...*FiatCurrencyAmount) {
		for _, a := range amounts {
			a.Currency = code
		}
	}
	nameEach := func(q *FiatTransactionQuotaResponse) {
		nameCurrency(q.Currency, append(optional(q), &q.MinimumWithdrawalAmount, &q.DailyQuota, &q.MonthlyQuota, &q.UsedDailyQuota,
			&q.UsedMonthlyQuota, &q.RemainingDailyQuota, &q.RemainingMonthlyQuota)...)
		nameCurrency(currency.USD, optionalInUSD(q)...)
	}
	// Crypto.com names each amount's currency and may leave out the amounts its documentation marks optional, and a
	// reply naming fewer currencies, or none, decodes too and must get the same answer
	type quotaForm struct {
		name  string
		apply func(*FiatTransactionQuotaResponse)
	}
	groups := []quotaForm{
		{name: "the minimums", apply: func(q *FiatTransactionQuotaResponse) {
			nameCurrency(q.Currency, &q.MinimumWithdrawalAmount)
			nameCurrency(currency.USD, &q.MinimumWithdrawalAmountInUSD)
		}},
		{name: "the limits", apply: func(q *FiatTransactionQuotaResponse) {
			nameCurrency(q.Currency, limitAmountsOf(q)...)
			nameCurrency(currency.USD, limitAmountsInUSDOf(q)...)
		}},
		{name: "the amounts used", apply: func(q *FiatTransactionQuotaResponse) {
			nameCurrency(q.Currency, usedAmountsOf(q)...)
			nameCurrency(currency.USD, usedAmountsInUSDOf(q)...)
		}},
		{name: "the amounts left", apply: func(q *FiatTransactionQuotaResponse) {
			nameCurrency(q.Currency, leftAmountsOf(q)...)
			nameCurrency(currency.USD, leftAmountsInUSDOf(q)...)
		}},
	}
	labelled := make([]quotaForm, 0, 2*len(groups))
	for _, group := range groups {
		labelled = append(labelled, quotaForm{name: "the case's currencies and those of " + group.name, apply: group.apply})
	}
	for g, group := range groups {
		labelled = append(labelled, quotaForm{name: "the case's currencies and those of every amount but " + group.name, apply: func(q *FiatTransactionQuotaResponse) {
			for other, rest := range groups {
				if other != g {
					rest.apply(q)
				}
			}
		}})
	}
	forms := slices.Concat([]quotaForm{
		{name: "amounts naming their currency", apply: nameEach},
		{name: "amounts naming their currency and the optional ones without an amount left out", apply: func(q *FiatTransactionQuotaResponse) {
			nameEach(q)
			for _, a := range slices.Concat(optional(q), optionalInUSD(q)) {
				if a.Amount == nil {
					*a = FiatCurrencyAmount{}
				}
			}
		}},
		{name: "the minimums and the amounts left naming their currency", apply: func(q *FiatTransactionQuotaResponse) {
			nameCurrency(q.Currency, &q.MinimumWithdrawalAmount, &q.RemainingDailyQuota, &q.RemainingMonthlyQuota, &q.CurrencyRemainingDailyQuota, &q.CurrencyRemainingMonthlyQuota)
			nameCurrency(currency.USD, &q.MinimumWithdrawalAmountInUSD, &q.RemainingDailyQuotaInUSD, &q.RemainingMonthlyQuotaInUSD)
		}},
		{name: "amounts naming only the currencies the case sets", apply: func(*FiatTransactionQuotaResponse) {}},
	}, labelled)
	// Each case starts on a network in EUR, unless it names another, with a minimum withdrawal of 25 in the network's
	// currency and 30 in USD
	run := func(tc testCase) {
		// Serial, as there are thousands of quick subtests and the test runner keeps every parallel one waiting in memory
		t.Run(tc.name, func(t *testing.T) {
			network := tc.network
			if network.IsEmpty() {
				network = currency.EUR
			}
			for _, form := range forms {
				t.Run(form.name, func(t *testing.T) {
					q := &FiatTransactionQuotaResponse{
						Currency:                     network,
						MinimumWithdrawalAmount:      FiatCurrencyAmount{Amount: number(25)},
						MinimumWithdrawalAmountInUSD: FiatCurrencyAmount{Amount: number(30)},
					}
					for _, modify := range tc.modify {
						modify(q)
					}
					form.apply(q)
					assert.Equal(t, tc.allowed, fiatQuotaAllowsMinimumWithdrawal(q), "fiatQuotaAllowsMinimumWithdrawal should report whether the quota leaves a withdrawal of the minimum amount")
				})
			}
		})
	}
	for _, tc := range []testCase{
		{name: "no limit", allowed: true},
		{name: "a transaction and the minimum left of each quota", modify: []quotaChange{leaveEach(1, 25, 30)}, allowed: true},
		{name: "a EUR network's minimum below the minimum in USD with plenty left", modify: []quotaChange{plenty}, allowed: true},
		{name: "a limit on each quota with plenty left", modify: []quotaChange{limitEach(10, 1000, 1000), plenty}, allowed: true},
		{name: "a limit on each quota with a transaction and the minimum left of each", modify: []quotaChange{limitEach(10, 1000, 1000), leaveEach(1, 25, 30)}, allowed: true},
		{name: "plenty left where the case sets only the minimums' currencies", modify: []quotaChange{plenty, func(q *FiatTransactionQuotaResponse) {
			nameCurrency(currency.EUR, &q.MinimumWithdrawalAmount)
			nameCurrency(currency.USD, &q.MinimumWithdrawalAmountInUSD)
		}}, allowed: true},
		{name: "a limit on each quota with plenty left where the case sets only the limits' currencies", modify: []quotaChange{limitEach(10, 1000, 1000), plenty, func(q *FiatTransactionQuotaResponse) {
			nameCurrency(currency.EUR, &q.DailyQuota, &q.MonthlyQuota, &q.CurrencyDailyQuota, &q.CurrencyMonthlyQuota)
			nameCurrency(currency.USD, &q.DailyQuotaInUSD, &q.MonthlyQuotaInUSD)
		}}, allowed: true},
		{name: "a limit on each quota mostly used with plenty left where the case sets only the currency of the minimum", modify: []quotaChange{mostlyUsed, func(q *FiatTransactionQuotaResponse) {
			nameCurrency(q.Currency, &q.MinimumWithdrawalAmount)
		}}, allowed: true},
		{name: "a limit on each quota mostly used with plenty left where the case sets only the currency of the minimum in USD", modify: []quotaChange{mostlyUsed, func(q *FiatTransactionQuotaResponse) {
			nameCurrency(currency.USD, &q.MinimumWithdrawalAmountInUSD)
		}}, allowed: true},
		{name: "a USD network's minimum below the minimum in USD", network: currency.USD, modify: []quotaChange{minimums(number(25), number(30))}},
		{name: "a USD network's minimum below the minimum in USD with plenty left", network: currency.USD, modify: []quotaChange{plenty, minimums(number(25), number(30))}},
		{name: "a USD network's minimum equal to the minimum in USD", network: currency.USD, modify: []quotaChange{minimums(number(30), number(30))}, allowed: true},
		{name: "a GBP network's minimum below the minimum in USD with plenty left", network: currency.GBP, modify: []quotaChange{plenty}, allowed: true},
		{name: "an AED network's minimum below the minimum in USD with plenty left", network: currency.AED, modify: []quotaChange{plenty}, allowed: true},
		{name: "a EUR network without a minimum in USD where nothing in USD is limited", modify: []quotaChange{minimums(number(25), nil)}, allowed: true},
		{name: "plenty left in USD today and this month where a EUR network has no minimum in USD", modify: []quotaChange{minimums(number(25), nil), set(amountsInUSDOf, 0, 100), set(amountsInUSDOf, 1, 100)}},
		{name: "some left in USD today where a EUR network has no minimum in USD and the case sets the minimums' currencies", modify: []quotaChange{func(q *FiatTransactionQuotaResponse) {
			q.MinimumWithdrawalAmount.Currency = currency.EUR
			q.MinimumWithdrawalAmountInUSD = FiatCurrencyAmount{Currency: currency.USD}
			q.RemainingDailyQuotaInUSD.Amount = number(10)
		}}},
	} {
		run(tc)
	}
	for i, name := range quotaNames {
		for _, tc := range []testCase{
			{name: "no transaction left " + name, modify: []quotaChange{set(countsOf, i, 0)}},
			{name: "one transaction left " + name, modify: []quotaChange{set(countsOf, i, 1)}, allowed: true},
			{name: "no transaction left " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(countsOf, i, 0)}},
			{name: "no transaction left " + name + " where each quota has a limit, with plenty of the rest", modify: []quotaChange{limitEach(10, 1000, 1000), plenty, set(countsOf, i, 0)}},
			{name: "a negative transaction count left " + name, modify: []quotaChange{set(countsOf, i, -1)}},
			{name: "less than the minimum left " + name, modify: []quotaChange{set(amountsOf, i, 24.99)}},
			{name: "the minimum left " + name, modify: []quotaChange{set(amountsOf, i, 25)}, allowed: true},
			{name: "between the network's minimum and the minimum in USD left " + name, modify: []quotaChange{set(amountsOf, i, 29.99)}, allowed: true},
			{name: "less than the minimum left " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(amountsOf, i, 24.99)}},
			{name: "less than the minimum left " + name + " where each quota has a limit, with plenty of the rest", modify: []quotaChange{limitEach(10, 1000, 1000), plenty, set(amountsOf, i, 24.99)}},
			{name: "nothing left " + name + " where there is no minimum", modify: []quotaChange{minimums(nil, nil), set(amountsOf, i, 0)}},
			{name: "a little left " + name + " where there is no minimum", modify: []quotaChange{minimums(nil, nil), set(amountsOf, i, 0.01)}, allowed: true},
			{name: "less than a USD network's minimum above the minimum in USD left " + name, network: currency.USD, modify: []quotaChange{minimums(number(30), number(25)), set(amountsOf, i, 29.99)}},
			{name: "a USD network's minimum above the minimum in USD left " + name, network: currency.USD, modify: []quotaChange{minimums(number(30), number(25)), set(amountsOf, i, 30)}, allowed: true},
			{name: "less than the minimum in USD left " + name + " where a USD network has no minimum of its own", network: currency.USD, modify: []quotaChange{minimums(nil, number(30)), set(amountsOf, i, 29.99)}},
			{name: "the minimum in USD left " + name + " where a USD network has no minimum of its own", network: currency.USD, modify: []quotaChange{minimums(nil, number(30)), set(amountsOf, i, 30)}, allowed: true},
			{name: "less than the minimum left " + name + " where a USD network's minimums are equal", network: currency.USD, modify: []quotaChange{minimums(number(30), number(30)), set(amountsOf, i, 29.99)}},
			{name: "the minimum left " + name + " where a USD network's minimums are equal", network: currency.USD, modify: []quotaChange{minimums(number(30), number(30)), set(amountsOf, i, 30)}, allowed: true},
			{name: "less than a USD network's minimum left " + name + " where there is no minimum in USD", network: currency.USD, modify: []quotaChange{minimums(number(25), nil), set(amountsOf, i, 24.99)}},
			{name: "a USD network's minimum left " + name + " where there is no minimum in USD", network: currency.USD, modify: []quotaChange{minimums(number(25), nil), set(amountsOf, i, 25)}, allowed: true},
			{name: "less than the minimum left " + name + " where a EUR network's minimum is a higher number", modify: []quotaChange{minimums(number(35), number(30)), set(amountsOf, i, 34.99)}},
			{name: "the minimum left " + name + " where a EUR network's minimum is a higher number", modify: []quotaChange{minimums(number(35), number(30)), set(amountsOf, i, 35)}, allowed: true},
			{name: "a limit without the transactions left " + name, modify: []quotaChange{set(countLimitsOf, i, 10)}},
			{name: "a limit without the transactions left " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(countLimitsOf, i, 10), unset(countsOf, i)}},
			{name: "a limit without the transactions left " + name + " where each quota has a limit, with plenty of the rest", modify: []quotaChange{limitEach(10, 1000, 1000), plenty, unset(countsOf, i)}},
			{name: "a limit and two transactions made without the transactions left " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(countLimitsOf, i, 10), func(q *FiatTransactionQuotaResponse) { *madeOf(q)[i] = 2 }, unset(countsOf, i)}},
			{name: "most of a transaction limit made without the transactions left " + name + " where each other quota is mostly used with plenty left", modify: []quotaChange{mostlyUsed, unset(countsOf, i)}},
			{name: "a limit and one transaction left " + name, modify: []quotaChange{set(countLimitsOf, i, 10), set(countsOf, i, 1)}, allowed: true},
			{name: "a limit without the amount left " + name, modify: []quotaChange{set(limitsOf, i, 100)}},
			{name: "a limit without the amount left " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(limitsOf, i, 1000), unset(amountsOf, i)}},
			{name: "a limit without the amount left " + name + " where each quota has a limit, with plenty of the rest", modify: []quotaChange{limitEach(10, 1000, 1000), plenty, unset(amountsOf, i)}},
			{name: "a limit and some used without the amount left " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(limitsOf, i, 1000), set(usedOf, i, 100), unset(amountsOf, i)}},
			{name: "a limit and none used without the amount left " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(limitsOf, i, 1000), set(usedOf, i, 0), unset(amountsOf, i)}},
			{name: "a limit and none used without the amount left " + name + " where each quota has a limit and none is used, with plenty of the rest", modify: []quotaChange{limitEach(10, 1000, 1000), useEach(0, 0, 0), plenty, unset(amountsOf, i)}},
			{name: "most of a limit used without the amount left " + name + " where each other quota is mostly used with plenty left", modify: []quotaChange{mostlyUsed, unset(amountsOf, i)}},
			{name: "a limit and the minimum left " + name, modify: []quotaChange{set(limitsOf, i, 100), set(amountsOf, i, 25)}, allowed: true},
			{name: "less than the minimum left of a limit " + name, modify: []quotaChange{set(limitsOf, i, 100), set(usedOf, i, 75.01), set(amountsOf, i, 24.99)}},
			{name: "nothing left of a limit " + name, modify: []quotaChange{set(limitsOf, i, 100), set(usedOf, i, 100), set(amountsOf, i, 0)}},
			{name: "nothing left of a limit " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(limitsOf, i, 100), set(usedOf, i, 100), set(amountsOf, i, 0)}},
			{name: "nothing left of a limit " + name + " where each quota has a limit, with plenty of the rest", modify: []quotaChange{limitEach(10, 1000, 1000), plenty, set(limitsOf, i, 100), set(usedOf, i, 100), set(amountsOf, i, 0)}},
			{name: "all of a limit used with nothing left " + name + " where each other quota is mostly used with plenty left", modify: []quotaChange{mostlyUsed, set(usedOf, i, 1000), set(amountsOf, i, 0)}},
			{name: "no limit where some is used " + name, modify: []quotaChange{set(usedOf, i, 10)}, allowed: true},
			{name: "a limit on each quota mostly used with plenty left where the case sets only the currency of the limit " + name, modify: []quotaChange{mostlyUsed, func(q *FiatTransactionQuotaResponse) { nameCurrency(q.Currency, limitAmountsOf(q)[i]) }}, allowed: true},
			{name: "a limit on each quota mostly used with plenty left where the case sets only the currency of the amount used " + name, modify: []quotaChange{mostlyUsed, func(q *FiatTransactionQuotaResponse) { nameCurrency(q.Currency, usedAmountsOf(q)[i]) }}, allowed: true},
			{name: "a limit on each quota mostly used with plenty left where the case sets only the currency of the amount left " + name, modify: []quotaChange{mostlyUsed, func(q *FiatTransactionQuotaResponse) { nameCurrency(q.Currency, leftAmountsOf(q)[i]) }}, allowed: true},
		} {
			run(tc)
		}
	}
	for i, name := range quotaInUSDNames {
		for _, tc := range []testCase{
			{name: "less than the minimum left " + name, modify: []quotaChange{set(amountsInUSDOf, i, 29.99)}},
			{name: "the minimum left " + name, modify: []quotaChange{set(amountsInUSDOf, i, 30)}, allowed: true},
			{name: "the minimum left " + name + " where a EUR network's minimum is a higher number", modify: []quotaChange{minimums(number(35), number(30)), set(amountsInUSDOf, i, 30)}, allowed: true},
			{name: "less than the minimum left " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(amountsInUSDOf, i, 29.99)}},
			{name: "less than the minimum left " + name + " where each quota has a limit, with plenty of the rest", modify: []quotaChange{limitEach(10, 1000, 1000), plenty, set(amountsInUSDOf, i, 29.99)}},
			{name: "nothing left " + name + " where there is no minimum", modify: []quotaChange{minimums(nil, nil), set(amountsInUSDOf, i, 0)}},
			{name: "a little left " + name + " where there is no minimum", modify: []quotaChange{minimums(nil, nil), set(amountsInUSDOf, i, 0.01)}},
			{name: "less than a USD network's minimum above the minimum in USD left " + name, network: currency.USD, modify: []quotaChange{minimums(number(30), number(25)), set(amountsInUSDOf, i, 29.99)}},
			{name: "a USD network's minimum above the minimum in USD left " + name, network: currency.USD, modify: []quotaChange{minimums(number(30), number(25)), set(amountsInUSDOf, i, 30)}, allowed: true},
			{name: "less than a USD network's minimum left " + name + " where there is no minimum in USD", network: currency.USD, modify: []quotaChange{minimums(number(25), nil), set(amountsInUSDOf, i, 24.99)}},
			{name: "a USD network's minimum left " + name + " where there is no minimum in USD", network: currency.USD, modify: []quotaChange{minimums(number(25), nil), set(amountsInUSDOf, i, 25)}, allowed: true},
			{name: "less than the minimum left " + name + " where a USD network's minimums are equal", network: currency.USD, modify: []quotaChange{minimums(number(30), number(30)), set(amountsInUSDOf, i, 29.99)}},
			{name: "the minimum left " + name + " where a USD network's minimums are equal", network: currency.USD, modify: []quotaChange{minimums(number(30), number(30)), set(amountsInUSDOf, i, 30)}, allowed: true},
			{name: "some left " + name + " where a EUR network has no minimum in USD", modify: []quotaChange{minimums(number(25), nil), set(amountsInUSDOf, i, 10)}},
			{name: "plenty left " + name + " where a EUR network has no minimum in USD", modify: []quotaChange{minimums(number(25), nil), set(amountsInUSDOf, i, 100)}},
			{name: "a limit without the amount left " + name, modify: []quotaChange{set(limitsInUSDOf, i, 100)}},
			{name: "a limit without the amount left " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(limitsInUSDOf, i, 1000), unset(amountsInUSDOf, i)}},
			{name: "a limit without the amount left " + name + " where each quota has a limit, with plenty of the rest", modify: []quotaChange{limitEach(10, 1000, 1000), plenty, unset(amountsInUSDOf, i)}},
			{name: "a limit and some used without the amount left " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(limitsInUSDOf, i, 1000), set(usedInUSDOf, i, 100), unset(amountsInUSDOf, i)}},
			{name: "a limit and none used without the amount left " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(limitsInUSDOf, i, 1000), set(usedInUSDOf, i, 0), unset(amountsInUSDOf, i)}},
			{name: "a limit and none used without the amount left " + name + " where each quota has a limit and none is used, with plenty of the rest", modify: []quotaChange{limitEach(10, 1000, 1000), useEach(0, 0, 0), plenty, unset(amountsInUSDOf, i)}},
			{name: "most of a limit used without the amount left " + name + " where each other quota is mostly used with plenty left", modify: []quotaChange{mostlyUsed, unset(amountsInUSDOf, i)}},
			{name: "a limit and the minimum left " + name, modify: []quotaChange{set(limitsInUSDOf, i, 100), set(amountsInUSDOf, i, 30)}, allowed: true},
			{name: "less than the minimum left of a limit " + name, modify: []quotaChange{set(limitsInUSDOf, i, 100), set(usedInUSDOf, i, 70.01), set(amountsInUSDOf, i, 29.99)}},
			{name: "nothing left of a limit " + name, modify: []quotaChange{set(limitsInUSDOf, i, 100), set(usedInUSDOf, i, 100), set(amountsInUSDOf, i, 0)}},
			{name: "nothing left of a limit " + name + " with plenty of the rest", modify: []quotaChange{plenty, set(limitsInUSDOf, i, 100), set(usedInUSDOf, i, 100), set(amountsInUSDOf, i, 0)}},
			{name: "nothing left of a limit " + name + " where each quota has a limit, with plenty of the rest", modify: []quotaChange{limitEach(10, 1000, 1000), plenty, set(limitsInUSDOf, i, 100), set(usedInUSDOf, i, 100), set(amountsInUSDOf, i, 0)}},
			{name: "all of a limit used with nothing left " + name + " where each other quota is mostly used with plenty left", modify: []quotaChange{mostlyUsed, set(usedInUSDOf, i, 1000), set(amountsInUSDOf, i, 0)}},
			{name: "no limit where some is used " + name, modify: []quotaChange{set(usedInUSDOf, i, 10)}, allowed: true},
			{name: "a limit on each quota mostly used with plenty left where the case sets only the currency of the limit " + name, modify: []quotaChange{mostlyUsed, func(q *FiatTransactionQuotaResponse) { nameCurrency(currency.USD, limitAmountsInUSDOf(q)[i]) }}, allowed: true},
			{name: "a limit on each quota mostly used with plenty left where the case sets only the currency of the amount used " + name, modify: []quotaChange{mostlyUsed, func(q *FiatTransactionQuotaResponse) { nameCurrency(currency.USD, usedAmountsInUSDOf(q)[i]) }}, allowed: true},
			{name: "a limit on each quota mostly used with plenty left where the case sets only the currency of the amount left " + name, modify: []quotaChange{mostlyUsed, func(q *FiatTransactionQuotaResponse) { nameCurrency(currency.USD, leftAmountsInUSDOf(q)[i]) }}, allowed: true},
			{name: "a limit used up without the amount left " + name + " where an AED network has no minimum in USD", network: currency.AED, modify: []quotaChange{minimums(number(367.25), nil), set(limitsInUSDOf, i, 100), set(usedInUSDOf, i, 100)}},
		} {
			run(tc)
		}
	}
}

func TestGetFiatTransactionQuota(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same method
	t.Parallel()
	_, err := e.GetFiatTransactionQuota(t.Context(), "")
	require.ErrorIs(t, err, errPaymentNetworkRequired, "GetFiatTransactionQuota must refuse an empty payment network")

	ex, sent := newSignedRecorder(t, "private/fiat/fiat-transaction-quota", `{"details":{}}`)
	_, err = ex.GetFiatTransactionQuota(t.Context(), PaymentNetworkUSDSWIFT)
	require.NoError(t, err, "GetFiatTransactionQuota must not error")
	params := sent()
	require.Len(t, params, 1, "GetFiatTransactionQuota must send one request")
	assert.JSONEq(t, `{"payment_network":"usd_swift"}`, params[0], "GetFiatTransactionQuota should send the payment network")

	// Serial, so the cases still run before the GetFiatTransactionQuota calls below rather than after them
	for _, tc := range []struct {
		name, result string
	}{
		{"a null result", `null`},
		{"null details", `{"details":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newResponseServerExchange(t, `{"id":1,"method":"private/fiat/fiat-transaction-quota","code":0,"result":`+tc.result+`}`).GetFiatTransactionQuota(t.Context(), PaymentNetworkUSDSWIFT)
			assert.ErrorIsf(t, err, common.ErrNoResponse, "GetFiatTransactionQuota should error for the result %s", tc.result)
		})
	}
	_, err = newUnavailableServerExchange(t).GetFiatTransactionQuota(t.Context(), PaymentNetworkUSDSWIFT)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFiatTransactionQuota should return the request's failure")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFiatTransactionQuota(t.Context(), PaymentNetworkOpenPaydSEPA)
	require.NoError(t, err, "GetFiatTransactionQuota must not error")
	if mockTests {
		exp := &FiatTransactionQuotaResponse{
			Currency:                                currency.EUR,
			PaymentNetwork:                          PaymentNetworkOpenPaydSEPA,
			NetworkName:                             "SEPA",
			MonthlyQuotaInUSD:                       FiatCurrencyAmount{Currency: currency.USD},
			DailyQuotaInUSD:                         FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(5000000))},
			UsedMonthlyQuotaInUSD:                   FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(6200))},
			UsedDailyQuotaInUSD:                     FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(1500))},
			RemainingMonthlyQuotaInUSD:              FiatCurrencyAmount{Currency: currency.USD},
			RemainingDailyQuotaInUSD:                FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(4998500))},
			MinimumWithdrawalAmountInUSD:            FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(500))},
			MonthlyQuota:                            FiatCurrencyAmount{Currency: currency.EUR},
			DailyQuota:                              FiatCurrencyAmount{Currency: currency.EUR, Amount: new(types.Number(4600000))},
			UsedMonthlyQuota:                        FiatCurrencyAmount{Currency: currency.EUR, Amount: new(types.Number(5704))},
			UsedDailyQuota:                          FiatCurrencyAmount{Currency: currency.EUR, Amount: new(types.Number(1380))},
			RemainingMonthlyQuota:                   FiatCurrencyAmount{Currency: currency.EUR},
			RemainingDailyQuota:                     FiatCurrencyAmount{Currency: currency.EUR, Amount: new(types.Number(4598620))},
			MinimumWithdrawalAmount:                 FiatCurrencyAmount{Currency: currency.EUR, Amount: new(types.Number(460))},
			CurrencyDailyQuota:                      FiatCurrencyAmount{Currency: currency.EUR, Amount: new(types.Number(9200000))},
			CurrencyMonthlyQuota:                    FiatCurrencyAmount{Currency: currency.EUR},
			CurrencyUsedDailyQuota:                  FiatCurrencyAmount{Currency: currency.EUR, Amount: new(types.Number(2300))},
			CurrencyUsedMonthlyQuota:                FiatCurrencyAmount{Currency: currency.EUR, Amount: new(types.Number(9016))},
			CurrencyRemainingDailyQuota:             FiatCurrencyAmount{Currency: currency.EUR, Amount: new(types.Number(9197700))},
			CurrencyRemainingMonthlyQuota:           FiatCurrencyAmount{Currency: currency.EUR},
			TransactionsPerDay:                      new(types.Number(10)),
			TransactionsPerMonth:                    new(types.Number(100)),
			TransactionsDailyCount:                  2,
			TransactionsMonthlyCount:                9,
			RemainingTransactionsDailyCount:         new(types.Number(8)),
			RemainingTransactionsMonthlyCount:       new(types.Number(91)),
			CurrencyTransactionsPerDay:              new(types.Number(20)),
			CurrencyTransactionsDailyCount:          3,
			CurrencyTransactionsMonthlyCount:        11,
			CurrencyRemainingTransactionsDailyCount: new(types.Number(17)),
		}
		assert.Equal(t, exp, result, "GetFiatTransactionQuota should decode every field, unlimited amounts and counts as nil")
	} else {
		assert.Equal(t, PaymentNetworkOpenPaydSEPA, result.PaymentNetwork, "GetFiatTransactionQuota should return the payment network's quota")
	}
}

func TestGetFiatTransactionLimit(t *testing.T) {
	t.Parallel()
	_, err := e.GetFiatTransactionLimit(t.Context(), "")
	require.ErrorIs(t, err, errPaymentNetworkRequired, "GetFiatTransactionLimit must refuse an empty payment network")

	ex, sent := newSignedRecorder(t, "private/fiat/fiat-transaction-limit", `{"deposit":{},"payment":{}}`)
	_, err = ex.GetFiatTransactionLimit(t.Context(), PaymentNetworkUSDSWIFT)
	require.NoError(t, err, "GetFiatTransactionLimit must not error")
	params := sent()
	require.Len(t, params, 1, "GetFiatTransactionLimit must send one request")
	assert.JSONEq(t, `{"payment_network":"usd_swift"}`, params[0], "GetFiatTransactionLimit should send the payment network")

	_, err = newResponseServerExchange(t, `{"id":1,"method":"private/fiat/fiat-transaction-limit","code":0,"result":null}`).GetFiatTransactionLimit(t.Context(), PaymentNetworkUSDSWIFT)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetFiatTransactionLimit should error for a null result")
	_, err = newUnavailableServerExchange(t).GetFiatTransactionLimit(t.Context(), PaymentNetworkUSDSWIFT)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFiatTransactionLimit should return the request's failure")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFiatTransactionLimit(t.Context(), PaymentNetworkUSDCubix)
	require.NoError(t, err, "GetFiatTransactionLimit must not error")
	if mockTests {
		exp := &FiatTransactionLimitResponse{
			Deposit: FiatDepositLimits{
				MinimumDepositAmount:                   FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(500))},
				DailyMaximumDepositAmount:              FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(1000000))},
				MonthlyMaximumDepositAmount:            FiatCurrencyAmount{Currency: currency.USD},
				CurrencyDailyMaximumDepositAmount:      FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(2000000))},
				CurrencyMonthlyMaximumDepositAmount:    FiatCurrencyAmount{Currency: currency.USD},
				DailyQuota:                             5,
				MonthlyQuota:                           60,
				DailyTransactionCount:                  1,
				MonthlyTransactionCount:                4,
				CurrencyDailyTransactionCount:          2,
				CurrencyMonthlyTransactionCount:        6,
				FeeAmount:                              FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(0))},
				DailyMaximumTransactionCount:           10,
				MonthlyMaximumTransactionCount:         100,
				CurrencyDailyMaximumTransactionCount:   20,
				CurrencyMonthlyMaximumTransactionCount: 200,
			},
			Payment: FiatPaymentLimits{
				Name:                                   "CUBIX",
				FullName:                               "CUBIX",
				ReviewTimeDescription:                  "1-2 working days",
				ReviewTime:                             FiatDurationRange{Minimum: 1, Maximum: 2, Unit: "working days"},
				BankTransferTimeDescription:            "1-4 working days",
				BankTransferTime:                       FiatDurationRange{Minimum: 1, Maximum: 4, Unit: "working days"},
				MinimumPaymentAmount:                   FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(500))},
				DailyMaximumPaymentAmount:              FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(5000000))},
				MonthlyMaximumPaymentAmount:            FiatCurrencyAmount{Currency: currency.USD},
				AutoApproveMaximumPaymentAmount:        FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(250000))},
				CurrencyDailyMaximumPaymentAmount:      FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(10000000))},
				CurrencyMonthlyMaximumPaymentAmount:    FiatCurrencyAmount{Currency: currency.USD},
				FeeAmount:                              FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(0))},
				RefundFeeAmount:                        FiatCurrencyAmount{Currency: currency.USD, Amount: new(types.Number(25))},
				DailyTransactionCount:                  3,
				MonthlyTransactionCount:                8,
				CurrencyDailyTransactionCount:          7,
				CurrencyMonthlyTransactionCount:        12,
				DailyMaximumTransactionCount:           15,
				MonthlyMaximumTransactionCount:         150,
				CurrencyDailyMaximumTransactionCount:   30,
				CurrencyMonthlyMaximumTransactionCount: 300,
			},
		}
		assert.Equal(t, exp, result, "GetFiatTransactionLimit should decode every field, unlimited amounts as nil")
	} else {
		assert.NotEmpty(t, result.Payment.Name, "GetFiatTransactionLimit should name the payment network")
	}
}

func TestCreateFiatBankAccount(t *testing.T) {
	t.Parallel()
	// The cases run in order on e, before the CreateFiatBankAccount calls below, so each also checks that a refusal
	// leaves nothing behind
	for _, tc := range []struct {
		name string
		req  *FiatBankAccountRequest
		err  error
	}{
		{name: "a nil request", req: nil, err: common.ErrNilPointer},
		{name: "a request without a Plaid account ID", req: &FiatBankAccountRequest{PlaidPublicToken: "p", Currency: currency.USD}, err: errPlaidAccountIDRequired},
		{name: "a request without a Plaid public token", req: &FiatBankAccountRequest{PlaidAccountID: "a", Currency: currency.USD}, err: errPlaidPublicTokenRequired},
		{name: "a request without a currency", req: &FiatBankAccountRequest{PlaidAccountID: "a", PlaidPublicToken: "p"}, err: currency.ErrCurrencyCodeEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.CreateFiatBankAccount(t.Context(), tc.req)
			require.ErrorIsf(t, err, tc.err, "CreateFiatBankAccount must refuse %+v", tc.req)
		})
	}

	ex, sent := newSignedRecorder(t, "private/fiat/fiat-create-bank-account", `{"bank_accounts_list":[]}`)
	_, err := ex.CreateFiatBankAccount(t.Context(), &FiatBankAccountRequest{PlaidAccountID: "a1", PlaidPublicToken: "public-sandbox-1", Currency: currency.NewCode("usd"), BankAccountID: "b1"})
	require.NoError(t, err, "CreateFiatBankAccount must not error with every param")
	_, err = ex.CreateFiatBankAccount(t.Context(), &FiatBankAccountRequest{PlaidAccountID: "a2", PlaidPublicToken: "public-sandbox-2", Currency: currency.USD})
	require.NoError(t, err, "CreateFiatBankAccount must not error with only the required params")
	params := sent()
	require.Len(t, params, 2, "CreateFiatBankAccount must send two requests")
	assert.JSONEq(t, `{"plaid_account_id":"a1","plaid_public_token":"public-sandbox-1","currency":"USD","bank_account_id":"b1"}`, params[0], "CreateFiatBankAccount should send every param, the currency in upper case")
	assert.JSONEq(t, `{"plaid_account_id":"a2","plaid_public_token":"public-sandbox-2","currency":"USD"}`, params[1], "CreateFiatBankAccount should send only the required params when the others are unset")

	t.Run("broker account is in the request envelope", func(t *testing.T) {
		t.Parallel()
		ex, sent := newEnvelopeRecorder(t, "private/fiat/fiat-create-bank-account", `{"bank_accounts_list":[]}`)
		_, err := ex.CreateFiatBankAccount(t.Context(), &FiatBankAccountRequest{PlaidAccountID: "a1", PlaidPublicToken: "public-sandbox-1", Currency: currency.USD, OnBehalfOfAccountUUID: "52e7c00f-1324-5a6a-bf6e-de445bde21a5"})
		require.NoError(t, err, "CreateFiatBankAccount must not error for a broker's user")
		_, err = ex.CreateFiatBankAccount(t.Context(), &FiatBankAccountRequest{PlaidAccountID: "a2", PlaidPublicToken: "public-sandbox-2", Currency: currency.USD})
		require.NoError(t, err, "CreateFiatBankAccount must not error for the account itself")
		raws, bodies := sent()
		require.Len(t, bodies, 2, "CreateFiatBankAccount must send two requests")
		assert.Equal(t, "52e7c00f-1324-5a6a-bf6e-de445bde21a5", bodies[0].OnBehalfOfAccountUUID, "the broker's user should be named beside the params")
		assert.JSONEq(t, `{"plaid_account_id":"a1","plaid_public_token":"public-sandbox-1","currency":"USD"}`, string(bodies[0].Params), "the params should not hold the broker's user")
		assert.Contains(t, raws[0], `"on_behalf_of_account_uuid":"52e7c00f-1324-5a6a-bf6e-de445bde21a5"`, "the envelope should name the broker's user")
		assert.NotContains(t, raws[1], "on_behalf_of_account_uuid", "no user should be named for the account itself")
	})

	req := &FiatBankAccountRequest{PlaidAccountID: "vzeNDwK7KQIm4yEog683uElbp9GRLEFXGK98D", PlaidPublicToken: "public-sandbox-0a1b2c3d-4e5f-6a7b-8c9d-0e1f2a3b4c5d", Currency: currency.USD}
	_, err = newResponseServerExchange(t, `{"id":1,"method":"private/fiat/fiat-create-bank-account","code":0,"result":null}`).CreateFiatBankAccount(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrNoResponse, "CreateFiatBankAccount should error for a null result")
	_, err = newUnavailableServerExchange(t).CreateFiatBankAccount(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "CreateFiatBankAccount should return the request's failure")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		t.Skip("a Plaid public token only comes from a user completing Plaid Link")
	}
	result, err := e.CreateFiatBankAccount(t.Context(), req)
	require.NoError(t, err, "CreateFiatBankAccount must not error")
	exp := []FiatBankAccountResponse{{
		ID:                       "5b8e2f1a-9c3d-4e7f-a6b5-1c2d3e4f5a6b",
		Status:                   FiatBankAccountStatusCompleted,
		BankName:                 "Chase",
		AccountIdentifierValue:   "****6789",
		AccountHolderName:        "John Doe",
		Currency:                 currency.USD,
		SupportedPaymentNetworks: []string{PaymentNetworkUSACH},
		CreatedAt:                types.Time(time.UnixMilli(1773372503821)),
		UpdatedAt:                types.Time(time.UnixMilli(1773372503821)),
	}}
	assert.Equal(t, exp, result, "CreateFiatBankAccount should decode every field")
}

func TestGetFiatBankAccounts(t *testing.T) {
	t.Parallel()
	_, err := e.GetFiatBankAccounts(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFiatBankAccounts must refuse a nil request")

	ex, sent := newSignedRecorder(t, "private/fiat/fiat-get-bank-accounts", `{"bank_accounts_list":[]}`)
	_, err = ex.GetFiatBankAccounts(t.Context(), &FiatPaymentNetworksRequest{PaymentNetworks: []string{PaymentNetworkUSDCubix, PaymentNetworkUSDFedwire}})
	require.NoError(t, err, "GetFiatBankAccounts must not error with every param")
	_, err = ex.GetFiatBankAccounts(t.Context(), &FiatPaymentNetworksRequest{})
	require.NoError(t, err, "GetFiatBankAccounts must not error without params")
	params := sent()
	require.Len(t, params, 2, "GetFiatBankAccounts must send two requests")
	assert.JSONEq(t, `{"payment_networks":"usd_cubix, usd_fedwire"}`, params[0], "GetFiatBankAccounts should send the payment networks as the docs' example lists them")
	assert.JSONEq(t, `{}`, params[1], "GetFiatBankAccounts should send no params when none are set")

	_, err = newResponseServerExchange(t, `{"id":1,"method":"private/fiat/fiat-get-bank-accounts","code":0,"result":null}`).GetFiatBankAccounts(t.Context(), &FiatPaymentNetworksRequest{})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetFiatBankAccounts should error for a null result")
	_, err = newUnavailableServerExchange(t).GetFiatBankAccounts(t.Context(), &FiatPaymentNetworksRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFiatBankAccounts should return the request's failure")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFiatBankAccounts(t.Context(), &FiatPaymentNetworksRequest{PaymentNetworks: []string{PaymentNetworkUSDCubix}})
	require.NoError(t, err, "GetFiatBankAccounts must not error")
	if mockTests {
		exp := []FiatBankAccountResponse{{
			ID:                            "4c662477-a16d-4c99-a27b-a492b592ed62",
			AccountID:                     "adb80cff-f420-469c-b439-4d90272bf1a1",
			UserUUID:                      "f0857b97-0d47-5897-8b1f-e358725cf49c",
			Status:                        FiatBankAccountStatusCompleted,
			BankName:                      "Customers Bank",
			BankCountry:                   "US",
			BankIdentifierType:            "cubix_account_number_last_4_digits",
			BankIdentifierValue:           "****2565",
			AccountIdentifierType:         "cubix_account_id",
			AccountIdentifierValue:        "****cc63",
			AccountHolderName:             "Smoke Test Co",
			Currency:                      currency.USD,
			VerifiedBy:                    "Cubix",
			Reason:                        "reason",
			SupportedPaymentNetworks:      []string{PaymentNetworkUSDCubix},
			PaymentNetworkIdentifierValue: "dbbb3eda-960f-4406-ae3c-b250010e7bef",
			BankDetails: &FiatBankAccountDetails{
				InstitutionalStreetAddress: "40 General Warren Boulevard, Malvern, Pennsylvania 19355",
				BankStreetAddress:          "701 Reading Avenue, West Reading, Pennsylvania 19611",
				AccountHolderAddress:       "1 Example Street, Sydney NSW 2000",
				BankAccountAddress:         json.RawMessage(`null`),
				IntermediateBank:           json.RawMessage(`null`),
			},
			CreatedAt: types.Time(time.UnixMilli(1751126400000)),
			UpdatedAt: types.Time(time.UnixMilli(1751212800000)),
		}}
		assert.Equal(t, exp, result, "GetFiatBankAccounts should decode every field")
	} else {
		for i := range result {
			assert.NotEmptyf(t, result[i].ID, "GetFiatBankAccounts should return bank account %d's ID", i)
		}
	}
}

func TestNewFiatHistoryParams(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1781126400000), time.UnixMilli(1781127400000)
	now := time.Now()
	for _, tc := range []struct {
		name string
		req  *FiatHistoryRequest
		exp  *fiatHistoryParams
		err  error
	}{
		{
			name: "every field",
			req:  &FiatHistoryRequest{Page: 3, PageSize: 10, StartTime: start, EndTime: end, PaymentNetworks: []string{PaymentNetworkUSDCubix, PaymentNetworkUSDSWIFT}},
			exp:  &fiatHistoryParams{Page: 3, PageSize: 10, StartTime: 1781126400000, EndTime: 1781127400000, PaymentNetworks: "usd_cubix, usd_swift"},
		},
		{name: "only the page size", req: &FiatHistoryRequest{PageSize: 10}, exp: &fiatHistoryParams{PageSize: 10}},
		{name: "one payment network", req: &FiatHistoryRequest{PageSize: 10, PaymentNetworks: []string{PaymentNetworkUSACH}}, exp: &fiatHistoryParams{PageSize: 10, PaymentNetworks: PaymentNetworkUSACH}},
		{name: "a start without an end", req: &FiatHistoryRequest{PageSize: 10, StartTime: start}, exp: &fiatHistoryParams{PageSize: 10, StartTime: 1781126400000}},
		{name: "a start at the Unix epoch without an end", req: &FiatHistoryRequest{PageSize: 10, StartTime: time.UnixMilli(0)}, exp: &fiatHistoryParams{PageSize: 10}},
		{name: "a nil request", err: common.ErrNilPointer},
		{name: "no page size", req: &FiatHistoryRequest{Page: 3, StartTime: start, EndTime: end}, err: errPageSizeRequired},
		{name: "an end without a start", req: &FiatHistoryRequest{PageSize: 10, EndTime: end}, err: common.ErrDateUnset},
		{name: "an end after a start at the Unix epoch", req: &FiatHistoryRequest{PageSize: 10, StartTime: time.UnixMilli(0), EndTime: end}, err: common.ErrDateUnset},
		{name: "a window starting after it ends", req: &FiatHistoryRequest{PageSize: 10, StartTime: end, EndTime: start}, err: common.ErrStartAfterEnd},
		{name: "a window starting as it ends", req: &FiatHistoryRequest{PageSize: 10, StartTime: start, EndTime: start}, err: common.ErrStartEqualsEnd},
		{name: "a window starting in the future", req: &FiatHistoryRequest{PageSize: 10, StartTime: now.Add(time.Hour), EndTime: now.Add(2 * time.Hour)}, err: common.ErrStartAfterTimeNow},
		{name: "a start before the Unix epoch", req: &FiatHistoryRequest{PageSize: 10, StartTime: time.UnixMilli(-1)}, err: common.ErrTimeBeforeUnixEpoch},
		{name: "a window before the Unix epoch", req: &FiatHistoryRequest{PageSize: 10, StartTime: time.UnixMilli(-2), EndTime: time.UnixMilli(-1)}, err: common.ErrTimeBeforeUnixEpoch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := newFiatHistoryParams(tc.req)
			require.ErrorIsf(t, err, tc.err, "newFiatHistoryParams must return the expected error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "newFiatHistoryParams should return the params of %s", tc.name)
		})
	}
}
