package deribit

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// The mock wallet requests use the values of Deribit's documented examples, which the private method fixtures answer
const (
	// mockLegacyAddress is the BTC address of the legacy wallet type address book and beneficiary examples
	mockLegacyAddress = "bc1qar0srrr7xfkvy5l643lydnw9re59gtzzwf0uyj"
	// mockWithdrawalAddress is the BTC address of the legacy withdrawal and deposit clearance examples
	mockWithdrawalAddress = "2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBz"
	// mockCoinbaseAddress, mockEthereumNetwork and mockAddressBookEntryID are the ETH address, network and address book
	// entry of the Coinbase wallet type examples
	mockCoinbaseAddress    = "0x742d35Cc6634C0532925a3b844Bc454e4438f44e"
	mockEthereumNetwork    = "networks/ethereum-mainnet"
	mockAddressBookEntryID = "0190a1b2-7c3d-7e5f-8a9b-0c1d2e3f4a5b"
	// mockCounterpartyID is the Coinbase Transfer Network counterparty of the Coinbase wallet type examples
	mockCounterpartyID = "cp-8f3e2a1b9c4d"
	// mockBitcoinNetwork is the network of the withdrawal fee estimate example
	mockBitcoinNetwork = "networks/bitcoin-mainnet"
	// mockTransferID and mockWithdrawalID are the transfer and withdrawal the cancellation examples cancel
	mockTransferID   = 2
	mockWithdrawalID = 1
	// mockDestinationSubaccountID and mockSourceSubaccountID are the subaccounts of the subaccount transfer examples
	mockDestinationSubaccountID = 20
	mockSourceSubaccountID      = 10
	// mockUserTransferDestination is the address book address the example transfer to another user is sent to
	mockUserTransferDestination = "0x4aa0753d798d668056920094d65321a8e8913e26"
	// mockIdempotencyNonce is the nonce example, which the mock transfer between subaccounts and withdrawal send
	mockIdempotencyNonce = "bF1_gfgcsd"
	// mockDepositUserID and mockDepositTransactionHash identify the deposit the clearance example sets the originator
	// of
	mockDepositUserID          = 123
	mockDepositTransactionHash = "230669110fdaf0a0dbcdc079b6b8b43d5af29cc73683835b9bc6b3406c065fda"
	// mockBeneficiariesCreatedAfter and mockBeneficiariesUpdatedBefore bound the mock beneficiary listing around the
	// example beneficiary, in Unix milliseconds
	mockBeneficiariesCreatedAfter  = 1536569522000
	mockBeneficiariesUpdatedBefore = 1536569523000
)

// testLegacyAddToAddressBookRequest is the documented legacy wallet type request adding a withdrawal address
func testLegacyAddToAddressBookRequest() *AddToAddressBookRequest {
	return &AddToAddressBookRequest{
		Currency:             currency.BTC,
		Type:                 AddressBookTypeWithdrawal,
		Address:              mockLegacyAddress,
		Label:                "Main address",
		BeneficiaryVASPName:  "Money`s Gone",
		BeneficiaryVASPDID:   "did:example:123456789abcdefghi",
		BeneficiaryFirstName: "John",
		BeneficiaryLastName:  "Doe",
		BeneficiaryAddress:   "NL, Amsterdam, Street, 1",
		Agreed:               new(true),
		Personal:             new(false),
	}
}

// testCoinbaseAddToAddressBookRequest is the documented Coinbase wallet type request adding an on-chain address
func testCoinbaseAddToAddressBookRequest() *AddToAddressBookRequest {
	return &AddToAddressBookRequest{
		Currency: currency.ETH,
		Type:     AddressBookTypeWithdrawal,
		Address:  mockCoinbaseAddress,
		Network:  mockEthereumNetwork,
		Label:    "Main address",
		Name:     "Alice Smith",
		Country:  "NL",
	}
}

// testCounterpartyAddToAddressBookRequest is the documented Coinbase wallet type request adding a Coinbase Transfer
// Network counterparty, which leaves the currency out
func testCounterpartyAddToAddressBookRequest() *AddToAddressBookRequest {
	return &AddToAddressBookRequest{Type: AddressBookTypeWithdrawal, CounterpartyID: mockCounterpartyID, Label: "CTN Partner"}
}

// testCounterpartyAddressBookEntry is the documented Coinbase Transfer Network counterparty entry, which carries the
// currency "all" as it applies to every currency
func testCounterpartyAddressBookEntry() *AddressBookEntryResponse {
	return &AddressBookEntryResponse{
		ID:                  "0190a1b2-7c3d-7e5f-8a9b-0c1d2e3f4a5c",
		Currency:            currency.NewCode("all"),
		Address:             mockCounterpartyID,
		Type:                AddressBookTypeWithdrawal,
		Kind:                "ctn",
		Label:               "CTN Partner",
		CreationTimestamp:   types.Time(time.UnixMilli(1719993032041)),
		UpdatedTimestamp:    types.Time(time.UnixMilli(1719993032041)),
		Status:              "ready",
		RequiresSecurityKey: true,
		InfoRequired:        true,
	}
}

// testLegacyAddressBookEntry is the documented legacy wallet type address book entry the mock adds
func testLegacyAddressBookEntry() *AddressBookEntryResponse {
	return &AddressBookEntryResponse{
		Currency:             currency.BTC,
		Address:              mockLegacyAddress,
		Type:                 AddressBookTypeWithdrawal,
		Label:                "Main address",
		CreationTimestamp:    types.Time(time.UnixMilli(1536569522277)),
		BeneficiaryVASPName:  "Money`s Gone",
		BeneficiaryVASPDID:   "did:example:123456789abcdefghi",
		BeneficiaryFirstName: "John",
		BeneficiaryLastName:  "Doe",
		BeneficiaryAddress:   "NL, Amsterdam, Street, 1",
		Agreed:               true,
	}
}

// testCoinbaseAddressBookEntry is the documented Coinbase wallet type address book entry the mock adds; the fixture
// recorder blanks every name field, so the beneficiary's name is empty
func testCoinbaseAddressBookEntry() *AddressBookEntryResponse {
	return &AddressBookEntryResponse{
		ID:                          mockAddressBookEntryID,
		Currency:                    currency.ETH,
		Address:                     mockCoinbaseAddress,
		Type:                        AddressBookTypeWithdrawal,
		Kind:                        "onchain",
		Label:                       "Main address",
		CreationTimestamp:           types.Time(time.UnixMilli(1719993033041)),
		UpdatedTimestamp:            types.Time(time.UnixMilli(1719993033041)),
		Status:                      "waiting",
		WaitingTimestamp:            AddressWaitingTime(time.UnixMilli(1720252232860)),
		RequiresSecurityKey:         true,
		Network:                     mockEthereumNetwork,
		NetworkDisplayName:          "Ethereum",
		Country:                     "NL",
		BeneficiaryCreatedTimestamp: types.Time(time.UnixMilli(1719993033041)),
		BeneficiaryUpdatedTimestamp: types.Time(time.UnixMilli(1719993033041)),
	}
}

func TestAddToAddressBook(t *testing.T) {
	t.Parallel()
	_, err := e.AddToAddressBook(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "AddToAddressBook must reject a nil request")
	_, err = e.AddToAddressBook(t.Context(), &AddToAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeDeposit, Address: mockLegacyAddress, Label: "label"})
	require.ErrorIs(t, err, errInvalidAddressBookType, "AddToAddressBook must reject an address book type it cannot add")
	for _, tc := range []struct {
		name  string
		unset func(*AddToAddressBookRequest)
		err   error
	}{
		{"an address without a currency", func(arg *AddToAddressBookRequest) { arg.Currency = currency.EMPTYCODE }, currency.ErrCurrencyCodeEmpty},
		{"no address or counterparty", func(arg *AddToAddressBookRequest) { arg.Address = "" }, errAddressOrCounterpartyRequired},
		{"no label", func(arg *AddToAddressBookRequest) { arg.Label = "" }, errLabelRequired},
	} {
		t.Run(tc.name+" with an address's other text fields", func(t *testing.T) {
			t.Parallel()
			arg := &AddToAddressBookRequest{
				Currency: currency.XRP, Type: AddressBookTypeWithdrawal, Address: "address", Network: "networks/xrp-mainnet", Tag: "1234", Label: "label",
				BeneficiaryVASPName: "vasp", BeneficiaryVASPDID: "did:web:vasp", BeneficiaryVASPWebsite: "https://vasp.example", BeneficiaryFirstName: "Alice",
				BeneficiaryLastName: "Smith", BeneficiaryCompanyName: "company", BeneficiaryAddress: "street", Name: "Alice Smith", Country: "NL",
				FinancialInstitution: "institution", Account: "account", AccountLocation: "DE", EntityType: BeneficiaryEntityTypeIndividual, WalletType: BeneficiaryWalletTypeExchange,
			}
			tc.unset(arg)
			_, err := e.AddToAddressBook(t.Context(), arg)
			assert.ErrorIsf(t, err, tc.err, "AddToAddressBook should reject %s", tc.name)
		})
	}
	t.Run("a counterparty without a label", func(t *testing.T) {
		t.Parallel()
		_, err := e.AddToAddressBook(t.Context(), &AddToAddressBookRequest{Type: AddressBookTypeWithdrawal, CounterpartyID: mockCounterpartyID, Name: "Alice Smith"})
		assert.ErrorIs(t, err, errLabelRequired, "AddToAddressBook should reject a counterparty without a label")
	})
	_, err = e.AddToAddressBook(t.Context(), &AddToAddressBookRequest{Type: AddressBookTypeWithdrawal, CounterpartyID: mockCounterpartyID, Label: "label", EntityType: "company"})
	require.ErrorIs(t, err, errInvalidBeneficiaryEntityType, "AddToAddressBook must reject an undocumented beneficiary entity type")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.AddToAddressBook(t.Context(), &AddToAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeWithdrawal, Address: liveForeignAddress, Label: "gct live test"})
		requireRefusedOnMerits(t, err, "AddToAddressBook")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.AddToAddressBook(t.Context(), testLegacyAddToAddressBookRequest())
		require.NoError(t, err, "AddToAddressBook must not error")
		assert.Equal(t, testLegacyAddressBookEntry(), result, "AddToAddressBook should decode every field")

		result, err = e.AddToAddressBook(t.Context(), testCoinbaseAddToAddressBookRequest())
		require.NoError(t, err, "AddToAddressBook must not error for a Coinbase wallet type address")
		assert.Equal(t, testCoinbaseAddressBookEntry(), result, "AddToAddressBook should decode a Coinbase wallet type entry")

		// The fixture is recorded without a currency, so it only matches a request leaving the counterparty's currency out
		result, err = e.AddToAddressBook(t.Context(), testCounterpartyAddToAddressBookRequest())
		require.NoError(t, err, "AddToAddressBook must not error for a counterparty")
		assert.Equal(t, testCounterpartyAddressBookEntry(), result, "AddToAddressBook should decode a counterparty entry")
	})

	testSentRequests(t, (*Exchange).AddToAddressBook, WebsocketAPI.AddToAddressBook, "{}", []sentRequest[AddToAddressBookRequest]{
		{
			"every parameter of a Coinbase wallet type account's address",
			&AddToAddressBookRequest{
				Currency: currency.XRP, Type: AddressBookTypeWithdrawal, Address: "address", Network: "networks/xrp-mainnet", Tag: "1234", Label: "label",
				Name: "Alice Smith", Country: "NL", FinancialInstitution: "institution", Account: "account", AccountLocation: "DE",
				EntityType: BeneficiaryEntityTypeIndividual, WalletType: BeneficiaryWalletTypeExchange, IsSelf: new(false),
			},
			`private/add_to_address_book {"currency":"XRP","type":"withdrawal","address":"address","network":"networks/xrp-mainnet","tag":"1234","label":"label","name":"Alice Smith","country":"NL","financial_institution":"institution","account":"account","account_location":"DE","entity_type":"individual","wallet_type":"exchange","is_self":false}`,
		},
		{
			"every parameter of a legacy wallet type account's address",
			&AddToAddressBookRequest{
				Currency: currency.USDC, Type: AddressBookTypeWithdrawal, Address: "address", Label: "label", BeneficiaryVASPName: "vasp", BeneficiaryVASPDID: "did:web:vasp",
				BeneficiaryVASPWebsite: "https://vasp.example", BeneficiaryFirstName: "Alice", BeneficiaryLastName: "Smith", BeneficiaryCompanyName: "company",
				BeneficiaryAddress: "street", Agreed: new(true), Personal: new(false), ExtraCurrencies: []currency.Code{currency.USDT, currency.EURR},
			},
			`private/add_to_address_book {"currency":"USDC","type":"withdrawal","address":"address","label":"label","beneficiary_vasp_name":"vasp","beneficiary_vasp_did":"did:web:vasp","beneficiary_vasp_website":"https://vasp.example","beneficiary_first_name":"Alice","beneficiary_last_name":"Smith","beneficiary_company_name":"company","beneficiary_address":"street","agreed":true,"personal":false,"extra_currencies":["USDT","EURR"]}`,
		},
		{"a counterparty", &AddToAddressBookRequest{Type: AddressBookTypeWithdrawal, CounterpartyID: mockCounterpartyID, Label: "label"}, `private/add_to_address_book {"type":"withdrawal","counterparty_id":"` + mockCounterpartyID + `","label":"label"}`},
		{"a transfer address", &AddToAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeTransfer, Address: "address", Label: "label"}, `private/add_to_address_book {"currency":"BTC","type":"transfer","address":"address","label":"label"}`},
		{"a deposit source", &AddToAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeDepositSource, Address: "address", Label: "label"}, `private/add_to_address_book {"currency":"BTC","type":"deposit_source","address":"address","label":"label"}`},
	})

	// The fixture recorder blanks name fields, so the documented entry is served whole to show its name decodes
	result, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"id":"0190a1b2-7c3d-7e5f-8a9b-0c1d2e3f4a5b","currency":"ETH","address":"0x742d35Cc6634C0532925a3b844Bc454e4438f44e","type":"withdrawal","kind":"onchain","label":"Main address","creation_timestamp":1719993033041,"updated_timestamp":1719993033041,"status":"waiting","waiting_timestamp":1720252232860,"requires_confirmation":false,"requires_confirmation_change":false,"requires_security_key":true,"info_required":false,"network":"networks/ethereum-mainnet","network_display_name":"Ethereum","name":"Alice Smith","country":"NL","beneficiary_created":1719993033041,"beneficiary_updated":1719993033041}}`).AddToAddressBook(t.Context(), testCoinbaseAddToAddressBookRequest())
	require.NoError(t, err, "AddToAddressBook must not error for the documented Coinbase wallet type entry")
	exp := testCoinbaseAddressBookEntry()
	exp.Name = "Alice Smith"
	assert.Equal(t, exp, result, "AddToAddressBook should decode the beneficiary's name")

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).AddToAddressBook(t.Context(), testLegacyAddToAddressBookRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "AddToAddressBook should reject a null result")
	_, err = newUnavailableServerExchange(t).AddToAddressBook(t.Context(), testLegacyAddToAddressBookRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "AddToAddressBook should return the request failure")
}

// testTransfer is the documented transfer the mock transfer methods return
func testTransfer() *TransferResponse {
	return &TransferResponse{
		ID:               mockTransferID,
		Type:             "user",
		Currency:         currency.BTC,
		Amount:           0.2,
		OtherSide:        "2MzyQc5Tkik61kJbEpJV5D5H9VfWHZK9Sgy",
		State:            "cancelled",
		Direction:        "payment",
		CreatedTimestamp: types.Time(time.UnixMilli(1550579457727)),
		UpdatedTimestamp: types.Time(time.UnixMilli(1550579457727)),
	}
}

func TestCancelTransferByID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelTransferByID(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelTransferByID must reject a nil request")
	_, err = e.CancelTransferByID(t.Context(), &CancelTransferByIDRequest{ID: mockTransferID})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "CancelTransferByID must reject an empty currency")
	_, err = e.CancelTransferByID(t.Context(), &CancelTransferByIDRequest{Currency: currency.BTC})
	require.ErrorIs(t, err, errTransferIDRequired, "CancelTransferByID must reject an empty transfer ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.CancelTransferByID(t.Context(), &CancelTransferByIDRequest{Currency: currency.BTC, ID: liveForeignID})
		requireRefusedOnMerits(t, err, "CancelTransferByID")
	})

	arg := &CancelTransferByIDRequest{Currency: currency.BTC, ID: mockTransferID}
	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CancelTransferByID(t.Context(), arg)
		require.NoError(t, err, "CancelTransferByID must not error")
		assert.Equal(t, testTransfer(), result, "CancelTransferByID should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelTransferByID(t.Context(), arg)
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelTransferByID should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelTransferByID(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelTransferByID should return the request failure")
}

// testLegacyWithdrawal is the documented legacy wallet type withdrawal the mock cancels
func testLegacyWithdrawal() *WithdrawalResponse {
	return &WithdrawalResponse{
		ID:               "1",
		Currency:         currency.BTC,
		State:            "cancelled",
		Amount:           0.5,
		Address:          mockWithdrawalAddress,
		Fee:              0.0001,
		Priority:         0.15,
		CreatedTimestamp: types.Time(time.UnixMilli(1550571443070)),
		UpdatedTimestamp: types.Time(time.UnixMilli(1550571443070)),
	}
}

func TestCancelWithdrawal(t *testing.T) {
	t.Parallel()
	_, err := e.CancelWithdrawal(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelWithdrawal must reject a nil request")
	_, err = e.CancelWithdrawal(t.Context(), &CancelWithdrawalRequest{ID: mockWithdrawalID})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "CancelWithdrawal must reject an empty currency")
	_, err = e.CancelWithdrawal(t.Context(), &CancelWithdrawalRequest{Currency: currency.BTC})
	require.ErrorIs(t, err, errWithdrawalIDRequired, "CancelWithdrawal must reject an empty withdrawal ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.CancelWithdrawal(t.Context(), &CancelWithdrawalRequest{Currency: currency.BTC, ID: liveForeignID})
		requireRefusedOnMerits(t, err, "CancelWithdrawal")
	})

	arg := &CancelWithdrawalRequest{Currency: currency.BTC, ID: mockWithdrawalID}
	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CancelWithdrawal(t.Context(), arg)
		require.NoError(t, err, "CancelWithdrawal must not error")
		assert.Equal(t, testLegacyWithdrawal(), result, "CancelWithdrawal should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelWithdrawal(t.Context(), arg)
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelWithdrawal should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelWithdrawal(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelWithdrawal should return the request failure")
}

// testWithdrawalFeeEstimate is the documented withdrawal fee estimate the mock returns
func testWithdrawalFeeEstimate(t *testing.T) *WithdrawalFeeEstimateResponse {
	t.Helper()
	expiry, err := time.Parse(time.RFC3339, "2026-04-06T12:00:00Z")
	require.NoError(t, err, "Parse must not error")
	return &WithdrawalFeeEstimateResponse{EstimatedFee: 0.0005, EstimatedFeeBeforeSubsidy: 0.001, ExpiresAt: expiry}
}

func TestCoinbaseEstimateWithdrawalFee(t *testing.T) {
	t.Parallel()
	_, err := e.CoinbaseEstimateWithdrawalFee(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CoinbaseEstimateWithdrawalFee must reject a nil request")
	_, err = e.CoinbaseEstimateWithdrawalFee(t.Context(), &CoinbaseEstimateWithdrawalFeeRequest{NetworkName: mockBitcoinNetwork})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "CoinbaseEstimateWithdrawalFee must reject an empty currency")
	_, err = e.CoinbaseEstimateWithdrawalFee(t.Context(), &CoinbaseEstimateWithdrawalFeeRequest{Currency: currency.BTC})
	require.ErrorIs(t, err, errNetworkNameRequired, "CoinbaseEstimateWithdrawalFee must reject an empty network name")

	arg := &CoinbaseEstimateWithdrawalFeeRequest{Currency: currency.BTC, NetworkName: mockBitcoinNetwork}
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.CoinbaseEstimateWithdrawalFee(t.Context(), arg)
		if requireAnsweredOnMerits(t, err, "CoinbaseEstimateWithdrawalFee") {
			assert.NotNil(t, result, "CoinbaseEstimateWithdrawalFee should return the estimate")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.CoinbaseEstimateWithdrawalFee(t.Context(), arg)
		require.NoError(t, err, "CoinbaseEstimateWithdrawalFee must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testWithdrawalFeeEstimate(t), result, "CoinbaseEstimateWithdrawalFee should decode every field")
	})

	result, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"estimated_fee":"0.0005","estimated_fee_before_subsidy":"0.0005","expires_at":null}}`).CoinbaseEstimateWithdrawalFee(t.Context(), arg)
	require.NoError(t, err, "CoinbaseEstimateWithdrawalFee must not error without an expiry")
	assert.Equal(t, &WithdrawalFeeEstimateResponse{EstimatedFee: 0.0005, EstimatedFeeBeforeSubsidy: 0.0005}, result, "CoinbaseEstimateWithdrawalFee should decode a null expiry as the zero time")

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CoinbaseEstimateWithdrawalFee(t.Context(), arg)
	assert.ErrorIs(t, err, common.ErrNoResponse, "CoinbaseEstimateWithdrawalFee should reject a null result")
	_, err = newUnavailableServerExchange(t).CoinbaseEstimateWithdrawalFee(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "CoinbaseEstimateWithdrawalFee should return the request failure")
}

// testLegacyDepositAddress is the documented legacy wallet type deposit address the mock creates and returns
func testLegacyDepositAddress() *AddressBookEntryResponse {
	return &AddressBookEntryResponse{
		Currency:          currency.BTC,
		Address:           "2N8udZGBc1hLRCFsU9kGwMPpmYUwMFTuCwB",
		Type:              AddressBookTypeDeposit,
		CreationTimestamp: types.Time(time.UnixMilli(1550575165170)),
	}
}

// testCoinbaseDepositAddress is the documented Coinbase wallet type deposit address the mock creates and returns
func testCoinbaseDepositAddress() *AddressBookEntryResponse {
	return &AddressBookEntryResponse{
		ID:                 mockAddressBookEntryID,
		Currency:           currency.ETH,
		Address:            mockCoinbaseAddress,
		Type:               AddressBookTypeDeposit,
		Kind:               "onchain",
		Label:              "deposit address",
		CreationTimestamp:  types.Time(time.UnixMilli(1719993033041)),
		UpdatedTimestamp:   types.Time(time.UnixMilli(1719993033041)),
		Status:             "active",
		InfoRequired:       true,
		Network:            mockEthereumNetwork,
		NetworkDisplayName: "Ethereum",
	}
}

func TestCreateDepositAddress(t *testing.T) {
	t.Parallel()
	_, err := e.CreateDepositAddress(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CreateDepositAddress must reject a nil request")
	_, err = e.CreateDepositAddress(t.Context(), &CreateDepositAddressRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "CreateDepositAddress must reject an empty currency")

	arg := &CreateDepositAddressRequest{Currency: currency.BTC}
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		result, err := e.CreateDepositAddress(t.Context(), arg)
		if errors.Is(err, common.ErrNoResponse) {
			t.Skip("Deribit creates at most one BTC deposit address a day")
		}
		require.NoError(t, err, "CreateDepositAddress must not error")
		assert.Equal(t, currency.BTC, result.Currency, "CreateDepositAddress should return a BTC address")
		assert.NotEmpty(t, result.Address, "CreateDepositAddress should return the address")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CreateDepositAddress(t.Context(), arg)
		require.NoError(t, err, "CreateDepositAddress must not error")
		assert.Equal(t, testLegacyDepositAddress(), result, "CreateDepositAddress should decode every field")

		result, err = e.CreateDepositAddress(t.Context(), &CreateDepositAddressRequest{Currency: currency.ETH, Network: mockEthereumNetwork})
		require.NoError(t, err, "CreateDepositAddress must not error for a Coinbase wallet type network")
		assert.Equal(t, testCoinbaseDepositAddress(), result, "CreateDepositAddress should decode a Coinbase wallet type deposit address")
	})

	testSentRequests(t, (*Exchange).CreateDepositAddress, WebsocketAPI.CreateDepositAddress, "{}", []sentRequest[CreateDepositAddressRequest]{
		{"every parameter", &CreateDepositAddressRequest{Currency: currency.BTC, Network: "networks/bitcoin-mainnet", Label: "label"}, `private/create_deposit_address {"currency":"BTC","network":"networks/bitcoin-mainnet","label":"label"}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CreateDepositAddress(t.Context(), arg)
	assert.ErrorIs(t, err, common.ErrNoResponse, "CreateDepositAddress should report that no address was created")
	_, err = newUnavailableServerExchange(t).CreateDepositAddress(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "CreateDepositAddress should return the request failure")
}

func TestDeleteAddressBeneficiary(t *testing.T) {
	t.Parallel()
	err := e.DeleteAddressBeneficiary(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "DeleteAddressBeneficiary must reject a nil request")
	err = e.DeleteAddressBeneficiary(t.Context(), &AddressBeneficiaryRequest{Currency: currency.BTC})
	require.ErrorIs(t, err, errAddressRequired, "DeleteAddressBeneficiary must reject an empty address")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		err := e.DeleteAddressBeneficiary(t.Context(), &AddressBeneficiaryRequest{Currency: currency.BTC, Address: liveForeignAddress})
		requireRefusedOnMerits(t, err, "DeleteAddressBeneficiary")
	})

	arg := &AddressBeneficiaryRequest{Currency: currency.BTC, Address: mockLegacyAddress}
	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.DeleteAddressBeneficiary(t.Context(), arg), "DeleteAddressBeneficiary must not error")
	})

	testSentRequests(t, withoutResult((*Exchange).DeleteAddressBeneficiary), withoutResult(WebsocketAPI.DeleteAddressBeneficiary), `"ok"`, []sentRequest[AddressBeneficiaryRequest]{
		{"every parameter", &AddressBeneficiaryRequest{Currency: currency.XRP, Address: "address", Tag: "1234"}, `private/delete_address_beneficiary {"currency":"XRP","address":"address","tag":"1234"}`},
	})

	err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":"failed"}`).DeleteAddressBeneficiary(t.Context(), arg)
	assert.ErrorIs(t, err, errUnexpectedResult, "DeleteAddressBeneficiary should reject a result other than ok")
	err = newUnavailableServerExchange(t).DeleteAddressBeneficiary(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "DeleteAddressBeneficiary should return the request failure")
}

// testAddressBeneficiary is the documented address beneficiary the mock saves and returns
func testAddressBeneficiary() *AddressBeneficiaryResponse {
	return &AddressBeneficiaryResponse{
		Currency:               currency.BTC,
		Address:                mockLegacyAddress,
		UserID:                 1016,
		Agreed:                 true,
		BeneficiaryVASPName:    "Money's Gone",
		BeneficiaryVASPDID:     "did:example:123456789abcdefghi",
		BeneficiaryVASPWebsite: "https://example.com",
		BeneficiaryFirstName:   "John",
		BeneficiaryLastName:    "Doe",
		BeneficiaryCompanyName: "Example Corp",
		BeneficiaryAddress:     "NL, Amsterdam, Street, 1",
		CreatedTimestamp:       types.Time(time.UnixMilli(1536569522277)),
		UpdatedTimestamp:       types.Time(time.UnixMilli(1536569522277)),
	}
}

// testAddressBeneficiaryRequest selects the mock beneficiary or, live, the account's first BTC address beneficiary,
// skipping the test when it has none
func testAddressBeneficiaryRequest(t *testing.T) *AddressBeneficiaryRequest {
	t.Helper()
	if mockTests {
		return &AddressBeneficiaryRequest{Currency: currency.BTC, Address: mockLegacyAddress}
	}
	result, err := e.ListAddressBeneficiaries(t.Context(), &ListAddressBeneficiariesRequest{Currency: currency.BTC, Limit: 1})
	require.NoError(t, err, "ListAddressBeneficiaries must not error")
	if len(result.Beneficiaries) == 0 {
		t.Skip("the account has no BTC address beneficiary to read")
	}
	return &AddressBeneficiaryRequest{Currency: currency.BTC, Address: result.Beneficiaries[0].Address, Tag: result.Beneficiaries[0].Tag}
}

func TestGetAddressBeneficiary(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]AddressBeneficiaryResponse{
		`"created":1536569522277`: {CreatedTimestamp: types.Time(time.UnixMilli(1536569522277))},
		`"personal":true`:         {Personal: true},
		`"tag":"30"`:              {Tag: "30"},
		`"unhosted":true`:         {Unhosted: true},
		`"updated":1536569522278`: {UpdatedTimestamp: types.Time(time.UnixMilli(1536569522278))},
	})
	_, err := e.GetAddressBeneficiary(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAddressBeneficiary must reject a nil request")
	_, err = e.GetAddressBeneficiary(t.Context(), &AddressBeneficiaryRequest{Currency: currency.BTC})
	require.ErrorIs(t, err, errAddressRequired, "GetAddressBeneficiary must reject an empty address")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		arg := testAddressBeneficiaryRequest(t)
		result, err := e.GetAddressBeneficiary(t.Context(), arg)
		require.NoError(t, err, "GetAddressBeneficiary must not error")
		assert.Equal(t, arg.Address, result.Address, "GetAddressBeneficiary should return the address's beneficiary")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAddressBeneficiary(t.Context(), testAddressBeneficiaryRequest(t))
		require.NoError(t, err, "GetAddressBeneficiary must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testAddressBeneficiary(), result, "GetAddressBeneficiary should decode every field")
	})

	arg := &AddressBeneficiaryRequest{Currency: currency.BTC, Address: mockLegacyAddress}
	testSentRequests(t, (*Exchange).GetAddressBeneficiary, WebsocketAPI.GetAddressBeneficiary, "{}", []sentRequest[AddressBeneficiaryRequest]{
		{"every parameter", &AddressBeneficiaryRequest{Currency: currency.XRP, Address: "address", Tag: "1234"}, `private/get_address_beneficiary {"currency":"XRP","address":"address","tag":"1234"}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetAddressBeneficiary(t.Context(), arg)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetAddressBeneficiary should reject a null result")
	_, err = newUnavailableServerExchange(t).GetAddressBeneficiary(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAddressBeneficiary should return the request failure")
}

func TestAddressBeneficiaryRequestValidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arg  *AddressBeneficiaryRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "empty currency", arg: &AddressBeneficiaryRequest{Address: mockLegacyAddress}, err: currency.ErrCurrencyCodeEmpty},
		{name: "empty address", arg: &AddressBeneficiaryRequest{Currency: currency.XRP, Tag: "12345"}, err: errAddressRequired},
		{name: "address", arg: &AddressBeneficiaryRequest{Currency: currency.BTC, Address: mockLegacyAddress}},
		{name: "tagged address", arg: &AddressBeneficiaryRequest{Currency: currency.XRP, Address: "rDsbeomae4FXwgQTJp9Rs64Qg9vDiTCdBv", Tag: "12345"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, tc.arg.validate(), tc.err, "validate should return the expected error for %s", tc.name)
		})
	}
}

// testLegacyAddressBook is the documented legacy wallet type address book the mock returns
func testLegacyAddressBook() []AddressBookEntryResponse {
	return []AddressBookEntryResponse{
		{
			Currency:             currency.BTC,
			Address:              mockWithdrawalAddress,
			Type:                 AddressBookTypeWithdrawal,
			Label:                "Main Address",
			CreationTimestamp:    types.Time(time.UnixMilli(1719993033041)),
			Status:               "waiting",
			WaitingTimestamp:     AddressWaitingTime(time.UnixMilli(1720252232860)),
			RequiresConfirmation: true,
			BeneficiaryFirstName: "John",
			BeneficiaryLastName:  "Doe",
			BeneficiaryAddress:   "NL, Amsterdam, Street, 1",
			Agreed:               true,
			Personal:             true,
		},
		{
			Currency:               currency.BTC,
			Address:                mockLegacyAddress,
			Type:                   AddressBookTypeWithdrawal,
			Label:                  "One More Address",
			CreationTimestamp:      types.Time(time.UnixMilli(1719993032041)),
			Status:                 "waiting",
			WaitingTimestamp:       AddressWaitingTime(time.UnixMilli(1720252232760)),
			BeneficiaryCompanyName: "MyCompany",
			BeneficiaryAddress:     "NL, Haarlem, Street, 5",
			Agreed:                 true,
			Personal:               true,
		},
	}
}

func TestGetAddressBook(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]AddressBookEntryResponse{
		`"account":"account"`:                              {Account: "account"},
		`"account_location":"location"`:                    {AccountLocation: "location"},
		`"beneficiary_vasp_website":"https://example.com"`: {BeneficiaryVASPWebsite: "https://example.com"},
		`"entity_type":"individual"`:                       {EntityType: "individual"},
		`"financial_institution":"institution"`:            {FinancialInstitution: "institution"},
		`"is_self":true`:                                   {IsSelf: true},
		`"requires_confirmation_change":true`:              {RequiresConfirmationChange: true},
		`"wallet_type":"self_hosted"`:                      {WalletType: "self_hosted"},
	})
	_, err := e.GetAddressBook(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAddressBook must reject a nil request")
	_, err = e.GetAddressBook(t.Context(), &GetAddressBookRequest{Type: AddressBookTypeWithdrawal})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetAddressBook must reject an empty currency")
	_, err = e.GetAddressBook(t.Context(), &GetAddressBookRequest{Currency: currency.BTC, Type: "deposits"})
	require.ErrorIs(t, err, errInvalidAddressBookType, "GetAddressBook must reject an undocumented address book type")

	arg := &GetAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeWithdrawal}
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAddressBook(t.Context(), arg)
		require.NoError(t, err, "GetAddressBook must not error")
		for i := range result {
			assert.Equal(t, AddressBookTypeWithdrawal, result[i].Type, "GetAddressBook should return withdrawal entries")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAddressBook(t.Context(), arg)
		require.NoError(t, err, "GetAddressBook must not error")
		coinbaseResult, err := e.GetAddressBook(t.Context(), &GetAddressBookRequest{Currency: currency.ETH, Type: AddressBookTypeWithdrawal})
		require.NoError(t, err, "GetAddressBook must not error for a Coinbase wallet type account")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testLegacyAddressBook(), result, "GetAddressBook should decode every field")
		assert.Equal(t, []AddressBookEntryResponse{*testCoinbaseAddressBookEntry()}, coinbaseResult, "GetAddressBook should decode a Coinbase wallet type entry")
	})

	t.Run("Coinbase wallet type counterparties", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("only a Coinbase wallet type account lists \"all\", so the documented reply is checked in mock mode rather than recorded")
		}
		result, err := e.GetAddressBook(t.Context(), &GetAddressBookRequest{Currency: currency.NewCode("all"), Type: AddressBookTypeWithdrawal})
		require.NoError(t, err, "GetAddressBook must not error for a Coinbase wallet type account's counterparties")
		assert.Equal(t, []AddressBookEntryResponse{*testCounterpartyAddressBookEntry()}, result, "GetAddressBook should decode the counterparties listed under \"all\"")
	})

	testSentRequests(t, (*Exchange).GetAddressBook, WebsocketAPI.GetAddressBook, "[]", []sentRequest[GetAddressBookRequest]{
		{"transfer addresses", &GetAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeTransfer}, `private/get_address_book {"currency":"BTC","type":"transfer"}`},
		{"withdrawal addresses", &GetAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeWithdrawal}, `private/get_address_book {"currency":"BTC","type":"withdrawal"}`},
		{"deposit sources", &GetAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeDepositSource}, `private/get_address_book {"currency":"BTC","type":"deposit_source"}`},
		{"deposit addresses", &GetAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeDeposit}, `private/get_address_book {"currency":"BTC","type":"deposit"}`},
	})

	_, err = newUnavailableServerExchange(t).GetAddressBook(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAddressBook should return the request failure")
}

// testCoinbaseTransferNetworkID is the documented Coinbase Transfer Network ID the mock returns
func testCoinbaseTransferNetworkID() *CoinbaseTransferNetworkIDResponse {
	return &CoinbaseTransferNetworkIDResponse{CoinbaseTransferNetworkID: "6a1f2c3d-4b5e-4f60-8a71-9b0c1d2e3f40"}
}

func TestGetCoinbaseTransferNetworkID(t *testing.T) {
	t.Parallel()
	const reply = `{"jsonrpc":"2.0","result":{"ctn_id":"6a1f2c3d-4b5e-4f60-8a71-9b0c1d2e3f40"}}`

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetCoinbaseTransferNetworkID(t.Context())
		if requireAnsweredOnMerits(t, err, "GetCoinbaseTransferNetworkID") {
			assert.NotEmpty(t, result.CoinbaseTransferNetworkID, "GetCoinbaseTransferNetworkID should return the account's ID")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetCoinbaseTransferNetworkID(t.Context())
		require.NoError(t, err, "GetCoinbaseTransferNetworkID must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testCoinbaseTransferNetworkID(), result, "GetCoinbaseTransferNetworkID should decode the ID")
	})

	t.Run("non-matching engine rate limit", func(t *testing.T) {
		t.Parallel()
		limited, noDelay := newRateLimitedServerExchange(t, reply)
		_, err := limited.GetCoinbaseTransferNetworkID(noDelay)
		assert.NoError(t, err, "GetCoinbaseTransferNetworkID should be limited as a non-matching engine request")
	})

	t.Run("null result", func(t *testing.T) {
		t.Parallel()
		_, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetCoinbaseTransferNetworkID(t.Context())
		assert.ErrorIs(t, err, common.ErrNoResponse, "GetCoinbaseTransferNetworkID should reject a null result")
	})

	t.Run("failed request", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).GetCoinbaseTransferNetworkID(t.Context())
		assert.ErrorIs(t, err, request.ErrBadStatus, "GetCoinbaseTransferNetworkID should return the request failure")
	})

	t.Run("refusal", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","error":{"code":13021,"message":"forbidden"}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		result, err := ex.GetCoinbaseTransferNetworkID(t.Context())
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "GetCoinbaseTransferNetworkID must return Deribit's error")
		assert.Equal(t, &APIError{Code: 13021, Message: "forbidden"}, apiErr, "GetCoinbaseTransferNetworkID should return Deribit's error code and message")
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "GetCoinbaseTransferNetworkID should report Deribit's error as an authenticated request failure")
		assert.Nil(t, result, "GetCoinbaseTransferNetworkID should return no ID with Deribit's error")
	})

	t.Run("REST beside an authenticated websocket", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue's requests are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		require.True(t, ex.websocketForWrapper(true), "websocketForWrapper must send private requests over the authenticated mock websocket")
		var (
			mu   sync.Mutex
			sent []string
		)
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			sent = append(sent, r.Method+" "+r.URL.Path)
			mu.Unlock()
			_, err := w.Write([]byte(reply))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
		require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), server.URL), "SetRunningURL must not error")
		requests := venue.requestCount()
		result, err := ex.GetCoinbaseTransferNetworkID(t.Context())
		require.NoError(t, err, "GetCoinbaseTransferNetworkID must not error")
		assert.Equal(t, testCoinbaseTransferNetworkID(), result, "GetCoinbaseTransferNetworkID should decode the ID from the REST reply")
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{http.MethodPost + " /api/v2/private/get_ctn_id"}, sent, "GetCoinbaseTransferNetworkID should send one REST request")
		assert.Equal(t, requests, venue.requestCount(), "GetCoinbaseTransferNetworkID should send no request over the websocket")
	})
}

func TestGetCurrentDepositAddress(t *testing.T) {
	t.Parallel()
	_, err := e.GetCurrentDepositAddress(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCurrentDepositAddress must reject a nil request")
	_, err = e.GetCurrentDepositAddress(t.Context(), &GetCurrentDepositAddressRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetCurrentDepositAddress must reject an empty currency")

	arg := &GetCurrentDepositAddressRequest{Currency: currency.BTC}
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetCurrentDepositAddress(t.Context(), arg)
		if errors.Is(err, common.ErrNoResponse) {
			t.Skip("the account has no BTC deposit address")
		}
		require.NoError(t, err, "GetCurrentDepositAddress must not error")
		assert.Equal(t, currency.BTC, result.Currency, "GetCurrentDepositAddress should return a BTC address")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetCurrentDepositAddress(t.Context(), arg)
		require.NoError(t, err, "GetCurrentDepositAddress must not error")
		coinbaseResult, err := e.GetCurrentDepositAddress(t.Context(), &GetCurrentDepositAddressRequest{Currency: currency.ETH, Network: mockEthereumNetwork})
		require.NoError(t, err, "GetCurrentDepositAddress must not error for a Coinbase wallet type network")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testLegacyDepositAddress(), result, "GetCurrentDepositAddress should decode every field")
		assert.Equal(t, testCoinbaseDepositAddress(), coinbaseResult, "GetCurrentDepositAddress should decode a Coinbase wallet type deposit address")
	})

	testSentRequests(t, (*Exchange).GetCurrentDepositAddress, WebsocketAPI.GetCurrentDepositAddress, "{}", []sentRequest[GetCurrentDepositAddressRequest]{
		{"an address on a network", &GetCurrentDepositAddressRequest{Currency: currency.ETH, Network: mockEthereumNetwork}, `private/get_current_deposit_address {"currency":"ETH","network":"` + mockEthereumNetwork + `"}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetCurrentDepositAddress(t.Context(), arg)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetCurrentDepositAddress should report that no address exists")
	_, err = newUnavailableServerExchange(t).GetCurrentDepositAddress(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetCurrentDepositAddress should return the request failure")
}

// testWalletHistoryRequest requests the documented page of BTC wallet history
func testWalletHistoryRequest() *WalletHistoryRequest {
	return &WalletHistoryRequest{Currency: currency.BTC, Count: 10}
}

// testDeposits is the documented page of deposits the mock returns
func testDeposits() *DepositsResponse {
	return &DepositsResponse{
		Deposits: []DepositResponse{{
			Currency:          currency.BTC,
			Address:           "2N35qDKDY22zmJq9eSyiAerMD4enJ1xx6ax",
			Amount:            5,
			State:             "completed",
			TransactionID:     mockDepositTransactionHash,
			ReceivedTimestamp: types.Time(time.UnixMilli(1549295017670)),
			UpdatedTimestamp:  types.Time(time.UnixMilli(1549295130159)),
		}},
		Count: 1,
	}
}

func TestGetDeposits(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]DepositResponse{
		`"refund_transaction_id":"refund"`: {RefundTransactionID: "refund"},
	})
	_, err := e.GetDeposits(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetDeposits must reject a nil request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetDeposits(t.Context(), testWalletHistoryRequest())
		require.NoError(t, err, "GetDeposits must not error")
		assert.LessOrEqual(t, len(result.Deposits), 10, "GetDeposits should return at most the requested count")
		for i := range result.Deposits {
			assert.Equal(t, currency.BTC, result.Deposits[i].Currency, "GetDeposits should return BTC deposits")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetDeposits(t.Context(), testWalletHistoryRequest())
		require.NoError(t, err, "GetDeposits must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testDeposits(), result, "GetDeposits should decode every field")
	})

	testSentRequests(t, (*Exchange).GetDeposits, WebsocketAPI.GetDeposits, "{}", []sentRequest[WalletHistoryRequest]{
		{"every parameter", &WalletHistoryRequest{Currency: currency.BTC, Count: 5, Offset: 10}, `private/get_deposits {"currency":"BTC","count":5,"offset":10}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetDeposits(t.Context(), testWalletHistoryRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetDeposits should reject a null result")
	_, err = newUnavailableServerExchange(t).GetDeposits(t.Context(), testWalletHistoryRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetDeposits should return the request failure")
}

func TestWalletHistoryRequestValidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arg  *WalletHistoryRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "empty currency", arg: &WalletHistoryRequest{Count: 10}, err: currency.ErrCurrencyCodeEmpty},
		{name: "count over 1000", arg: &WalletHistoryRequest{Currency: currency.BTC, Count: 1001}, err: errInvalidCount},
		{name: "default count", arg: &WalletHistoryRequest{Currency: currency.BTC, Offset: 2000}},
		{name: "maximum count", arg: &WalletHistoryRequest{Currency: currency.BTC, Count: 1000, Offset: 10}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, tc.arg.validate(), tc.err, "validate should return the expected error for %s", tc.name)
		})
	}
}

// testRewardEligibility is the documented reward eligibility the mock returns
func testRewardEligibility() RewardEligibilityResponse {
	return RewardEligibilityResponse{
		currency.USDC:  {EligibilityStatus: "non_eligible", APRSimpleMovingAverage7Day: 4},
		currency.USDE:  {EligibilityStatus: "eligible", APRSimpleMovingAverage7Day: 7},
		currency.BUIDL: {EligibilityStatus: "eligible", APRSimpleMovingAverage7Day: 3.943606},
		currency.STETH: {EligibilityStatus: "eligible", APRSimpleMovingAverage7Day: 2.692285714285714},
	}
}

func TestGetRewardEligibility(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetRewardEligibility(t.Context())
		require.NoError(t, err, "GetRewardEligibility must not error")
		assert.NotEmpty(t, result, "GetRewardEligibility should return the reward bearing currencies")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetRewardEligibility(t.Context())
		require.NoError(t, err, "GetRewardEligibility must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testRewardEligibility(), result, "GetRewardEligibility should decode every currency's eligibility")
	})

	_, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetRewardEligibility(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetRewardEligibility should reject a null result")
	_, err = newUnavailableServerExchange(t).GetRewardEligibility(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetRewardEligibility should return the request failure")
}

// testTransfers is the documented page of transfers the mock returns
func testTransfers() *TransfersResponse {
	return &TransfersResponse{
		Transfers: []TransferResponse{
			{
				ID:               2,
				Type:             "user",
				Currency:         currency.BTC,
				Amount:           0.2,
				OtherSide:        "2MzyQc5Tkik61kJbEpJV5D5H9VfWHZK9Sgy",
				State:            "prepared",
				Direction:        "payment",
				CreatedTimestamp: types.Time(time.UnixMilli(1550579457727)),
				UpdatedTimestamp: types.Time(time.UnixMilli(1550579457727)),
			},
			{
				ID:               1,
				Type:             "subaccount",
				Currency:         currency.BTC,
				Amount:           0.3,
				OtherSide:        "new_user_1_1",
				State:            "confirmed",
				Direction:        "payment",
				CreatedTimestamp: types.Time(time.UnixMilli(1550579255800)),
				UpdatedTimestamp: types.Time(time.UnixMilli(1550579255800)),
			},
		},
		Count: 2,
	}
}

func TestGetTransfers(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]TransferResponse{
		`"created_timestamp":1550579457727`: {CreatedTimestamp: types.Time(time.UnixMilli(1550579457727))},
		`"note":"note"`:                     {Note: "note"},
		`"source":57874`:                    {SourceAccountID: 57874},
		`"updated_timestamp":1550579457728`: {UpdatedTimestamp: types.Time(time.UnixMilli(1550579457728))},
	})
	_, err := e.GetTransfers(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetTransfers must reject a nil request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetTransfers(t.Context(), testWalletHistoryRequest())
		require.NoError(t, err, "GetTransfers must not error")
		assert.LessOrEqual(t, len(result.Transfers), 10, "GetTransfers should return at most the requested count")
		for i := range result.Transfers {
			assert.Equal(t, currency.BTC, result.Transfers[i].Currency, "GetTransfers should return BTC transfers")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetTransfers(t.Context(), testWalletHistoryRequest())
		require.NoError(t, err, "GetTransfers must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testTransfers(), result, "GetTransfers should decode every field")
	})

	testSentRequests(t, (*Exchange).GetTransfers, WebsocketAPI.GetTransfers, "{}", []sentRequest[WalletHistoryRequest]{
		{"every parameter", &WalletHistoryRequest{Currency: currency.BTC, Count: 5, Offset: 10}, `private/get_transfers {"currency":"BTC","count":5,"offset":10}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetTransfers(t.Context(), testWalletHistoryRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetTransfers should reject a null result")
	_, err = newUnavailableServerExchange(t).GetTransfers(t.Context(), testWalletHistoryRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetTransfers should return the request failure")
}

// testWithdrawals is the documented page of withdrawals the mock returns
func testWithdrawals() *WithdrawalsResponse {
	withdrawal := testLegacyWithdrawal()
	withdrawal.State = "unconfirmed"
	return &WithdrawalsResponse{Withdrawals: []WithdrawalResponse{*withdrawal}, Count: 1}
}

func TestGetWithdrawals(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]WithdrawalResponse{
		`"completed":3`:                       {CompletedWithdrawals: 3},
		`"execution_timestamp":1792107442822`: {ExecutionTimestamp: types.Time(time.UnixMilli(1792107442822))},
		`"clearance_state":"in_progress"`:     {ClearanceState: "in_progress"},
		`"confirmed_timestamp":1792107442821`: {ConfirmedTimestamp: types.Time(time.UnixMilli(1792107442821))},
		`"destination_ctn_id":"destination"`:  {DestinationCoinbaseTransferNetworkID: "destination"},
		`"destination_tag":"31"`:              {DestinationTag: "31"},
		`"note":"note"`:                       {Note: "note"},
		`"payment_id":"payment"`:              {PaymentID: "payment"},
		`"source_ctn_id":"source"`:            {SourceCoinbaseTransferNetworkID: "source"},
	})
	_, err := e.GetWithdrawals(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetWithdrawals must reject a nil request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetWithdrawals(t.Context(), testWalletHistoryRequest())
		require.NoError(t, err, "GetWithdrawals must not error")
		assert.LessOrEqual(t, len(result.Withdrawals), 10, "GetWithdrawals should return at most the requested count")
		for i := range result.Withdrawals {
			assert.Equal(t, currency.BTC, result.Withdrawals[i].Currency, "GetWithdrawals should return BTC withdrawals")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetWithdrawals(t.Context(), testWalletHistoryRequest())
		require.NoError(t, err, "GetWithdrawals must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testWithdrawals(), result, "GetWithdrawals should decode every field")
	})

	testSentRequests(t, (*Exchange).GetWithdrawals, WebsocketAPI.GetWithdrawals, "{}", []sentRequest[WalletHistoryRequest]{
		{"every parameter", &WalletHistoryRequest{Currency: currency.BTC, Count: 5, Offset: 10}, `private/get_withdrawals {"currency":"BTC","count":5,"offset":10}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetWithdrawals(t.Context(), testWalletHistoryRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetWithdrawals should reject a null result")
	_, err = newUnavailableServerExchange(t).GetWithdrawals(t.Context(), testWalletHistoryRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetWithdrawals should return the request failure")
}

// mockListAddressBeneficiariesRequest filters the mock beneficiaries by currency, creation and update times and a flag
func mockListAddressBeneficiariesRequest() *ListAddressBeneficiariesRequest {
	return &ListAddressBeneficiariesRequest{
		Currency:      currency.BTC,
		CreatedAfter:  time.UnixMilli(mockBeneficiariesCreatedAfter),
		UpdatedBefore: time.UnixMilli(mockBeneficiariesUpdatedBefore),
		Unhosted:      new(false),
		Limit:         10,
	}
}

// testListAddressBeneficiariesRequest filters the mock beneficiaries or, live, lists the account's BTC beneficiaries
func testListAddressBeneficiariesRequest() *ListAddressBeneficiariesRequest {
	if mockTests {
		return mockListAddressBeneficiariesRequest()
	}
	return &ListAddressBeneficiariesRequest{Currency: currency.BTC, Limit: 10}
}

// testAddressBeneficiaries is the documented page of address beneficiaries the mock returns
func testAddressBeneficiaries() *AddressBeneficiariesResponse {
	beneficiary := testAddressBeneficiary()
	beneficiary.UserID = 1026
	return &AddressBeneficiariesResponse{
		Beneficiaries: []AddressBeneficiaryResponse{*beneficiary},
		Continuation:  "xY7T6cutS3t2B9YtaDkE6TS379oKnkzTvmEDUnEUP2Msa9xKWNNaT",
		Count:         1,
	}
}

func TestListAddressBeneficiaries(t *testing.T) {
	t.Parallel()
	_, err := e.ListAddressBeneficiaries(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ListAddressBeneficiaries must reject a nil request")
	_, err = e.ListAddressBeneficiaries(t.Context(), &ListAddressBeneficiariesRequest{Limit: 1001})
	require.ErrorIs(t, err, errInvalidAddressBeneficiariesLimit, "ListAddressBeneficiaries must reject a limit over 1000")
	now := time.Now()
	_, err = e.ListAddressBeneficiaries(t.Context(), &ListAddressBeneficiariesRequest{CreatedAfter: now, CreatedBefore: now.Add(-time.Hour)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "ListAddressBeneficiaries must reject a creation range ending before it starts")
	_, err = e.ListAddressBeneficiaries(t.Context(), &ListAddressBeneficiariesRequest{UpdatedAfter: now, UpdatedBefore: now.Add(-time.Hour)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "ListAddressBeneficiaries must reject an update range ending before it starts")
	// The creation range lies after the update range in the first case and before it in the second, so a check comparing
	// one range's start with the other range's times fails
	earlier, later := time.UnixMilli(1700000001000), time.UnixMilli(1700000002000)
	for _, tc := range []struct {
		name                                                     string
		createdAfter, createdBefore, updatedAfter, updatedBefore time.Time
		err                                                      error
		sent                                                     string
	}{
		{
			name:          "ranges ending as they start",
			createdAfter:  later,
			createdBefore: later,
			updatedAfter:  earlier,
			updatedBefore: earlier,
			sent:          `{"created_before":1700000002000,"created_after":1700000002000,"updated_before":1700000001000,"updated_after":1700000001000}`,
		},
		{
			name:          "ranges a nanosecond long",
			createdAfter:  earlier.Add(time.Nanosecond),
			createdBefore: earlier.Add(2 * time.Nanosecond),
			updatedAfter:  later.Add(time.Nanosecond),
			updatedBefore: later.Add(2 * time.Nanosecond),
			sent:          `{"created_before":1700000001000,"created_after":1700000001000,"updated_before":1700000002000,"updated_after":1700000002000}`,
		},
		{name: "an update range without an end", updatedAfter: earlier, sent: `{"updated_after":1700000001000}`},
		{name: "a creation range ending a nanosecond before it starts", createdAfter: later.Add(2 * time.Nanosecond), createdBefore: later.Add(time.Nanosecond), err: common.ErrStartAfterEnd},
		{name: "an update range ending a nanosecond before it starts", updatedAfter: later.Add(2 * time.Nanosecond), updatedBefore: later.Add(time.Nanosecond), err: common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{"data":[],"continuation":"","count":0}}`)
			_, err := ex.ListAddressBeneficiaries(t.Context(), &ListAddressBeneficiariesRequest{CreatedAfter: tc.createdAfter, CreatedBefore: tc.createdBefore, UpdatedAfter: tc.updatedAfter, UpdatedBefore: tc.updatedBefore})
			require.ErrorIsf(t, err, tc.err, "ListAddressBeneficiaries must return the expected error for %s", tc.name)
			if tc.err != nil {
				assert.Emptyf(t, lastParams(), "ListAddressBeneficiaries should send nothing for %s", tc.name)
				return
			}
			assert.JSONEqf(t, tc.sent, lastParams(), "ListAddressBeneficiaries should send %s", tc.name)
		})
	}

	ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{"data":[],"continuation":"","count":0}}`)
	_, err = ex.ListAddressBeneficiaries(t.Context(), &ListAddressBeneficiariesRequest{
		Currency:      currency.BTC,
		CreatedBefore: time.UnixMilli(1700000003000),
		CreatedAfter:  time.UnixMilli(1700000000000),
		UpdatedBefore: time.UnixMilli(1700000004000),
		UpdatedAfter:  time.UnixMilli(1700000001000),
	})
	require.NoError(t, err, "ListAddressBeneficiaries must not error for a request with every time set")
	assert.JSONEq(t, `{"currency":"BTC","created_before":1700000003000,"created_after":1700000000000,"updated_before":1700000004000,"updated_after":1700000001000}`, lastParams(), "ListAddressBeneficiaries should send each time in Unix milliseconds")

	t.Run("limit of 1000", func(t *testing.T) {
		t.Parallel()
		ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{"data":[],"continuation":"","count":0}}`)
		_, err := ex.ListAddressBeneficiaries(t.Context(), &ListAddressBeneficiariesRequest{Limit: 1000})
		require.NoError(t, err, "ListAddressBeneficiaries must not error for a limit of 1000")
		assert.JSONEq(t, `{"limit":1000}`, lastParams(), "ListAddressBeneficiaries should send a limit of 1000")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.ListAddressBeneficiaries(t.Context(), testListAddressBeneficiariesRequest())
		require.NoError(t, err, "ListAddressBeneficiaries must not error")
		assert.LessOrEqual(t, len(result.Beneficiaries), 10, "ListAddressBeneficiaries should return at most the requested limit")
		for i := range result.Beneficiaries {
			assert.Equal(t, currency.BTC, result.Beneficiaries[i].Currency, "ListAddressBeneficiaries should return BTC beneficiaries")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.ListAddressBeneficiaries(t.Context(), testListAddressBeneficiariesRequest())
		require.NoError(t, err, "ListAddressBeneficiaries must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testAddressBeneficiaries(), result, "ListAddressBeneficiaries should decode every field")
	})

	testSentRequests(t, (*Exchange).ListAddressBeneficiaries, WebsocketAPI.ListAddressBeneficiaries, "{}", []sentRequest[ListAddressBeneficiariesRequest]{
		{
			"every parameter",
			&ListAddressBeneficiariesRequest{
				Currency: currency.XRP, Address: "address", Tag: "1234", CreatedBefore: time.UnixMilli(1700000003078), CreatedAfter: time.UnixMilli(1700000000123),
				UpdatedBefore: time.UnixMilli(1700000004009), UpdatedAfter: time.UnixMilli(1700000001456), Personal: new(true), Unhosted: new(false),
				BeneficiaryVASPName: "vasp", BeneficiaryVASPDID: "did:web:vasp", BeneficiaryVASPWebsite: "https://vasp.example", Limit: 5, Continuation: "token",
			},
			`private/list_address_beneficiaries {"currency":"XRP","address":"address","tag":"1234","personal":true,"unhosted":false,"beneficiary_vasp_name":"vasp","beneficiary_vasp_did":"did:web:vasp","beneficiary_vasp_website":"https://vasp.example","limit":5,"continuation":"token","created_before":1700000003078,"created_after":1700000000123,"updated_before":1700000004009,"updated_after":1700000001456}`,
		},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).ListAddressBeneficiaries(t.Context(), testListAddressBeneficiariesRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "ListAddressBeneficiaries should reject a null result")
	_, err = newUnavailableServerExchange(t).ListAddressBeneficiaries(t.Context(), testListAddressBeneficiariesRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "ListAddressBeneficiaries should return the request failure")
}

func TestListAddressBeneficiariesParamsMarshalJSON(t *testing.T) {
	t.Parallel()
	arg := &ListAddressBeneficiariesRequest{
		Currency:      currency.BTC,
		CreatedBefore: time.UnixMilli(1700000003000),
		CreatedAfter:  time.UnixMilli(1700000000000),
		UpdatedBefore: time.UnixMilli(1700000004000),
		UpdatedAfter:  time.UnixMilli(1700000001000),
		Personal:      new(false),
	}
	encoded, err := json.Marshal(&ListAddressBeneficiariesParams{
		ListAddressBeneficiariesRequest: arg,
		CreatedBefore:                   unixMilli(arg.CreatedBefore),
		CreatedAfter:                    unixMilli(arg.CreatedAfter),
		UpdatedBefore:                   unixMilli(arg.UpdatedBefore),
		UpdatedAfter:                    unixMilli(arg.UpdatedAfter),
	})
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{"currency":"BTC","created_before":1700000003000,"created_after":1700000000000,"updated_before":1700000004000,"updated_after":1700000001000,"personal":false}`, string(encoded), "ListAddressBeneficiariesParams should send each time once in Unix milliseconds and a false filter")

	encoded, err = json.Marshal(&ListAddressBeneficiariesParams{ListAddressBeneficiariesRequest: &ListAddressBeneficiariesRequest{}})
	require.NoError(t, err, "Marshal must not error for an empty request")
	assert.JSONEq(t, `{}`, string(encoded), "ListAddressBeneficiariesParams should leave out every unset filter")
}

func TestRemoveFromAddressBook(t *testing.T) {
	t.Parallel()
	err := e.RemoveFromAddressBook(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "RemoveFromAddressBook must reject a nil request")
	for _, addressBookType := range []string{AddressBookTypeDepositSource, AddressBookTypeDeposit} {
		t.Run("type "+addressBookType, func(t *testing.T) {
			t.Parallel()
			err := e.RemoveFromAddressBook(t.Context(), &RemoveFromAddressBookRequest{Currency: currency.BTC, Type: addressBookType, Address: mockLegacyAddress})
			assert.ErrorIsf(t, err, errInvalidAddressBookType, "RemoveFromAddressBook should reject address book type %s, which it cannot remove", addressBookType)
		})
	}
	err = e.RemoveFromAddressBook(t.Context(), &RemoveFromAddressBookRequest{Currency: currency.XRP, Type: AddressBookTypeTransfer, Network: "networks/xrp-mainnet", Tag: "1234"})
	require.ErrorIs(t, err, errAddressOrEntryIDRequired, "RemoveFromAddressBook must reject a request without an address or entry ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		err := e.RemoveFromAddressBook(t.Context(), &RemoveFromAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeWithdrawal, Address: liveForeignAddress})
		requireRefusedOnMerits(t, err, "RemoveFromAddressBook")
	})

	arg := &RemoveFromAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeTransfer, Address: mockLegacyAddress}
	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.RemoveFromAddressBook(t.Context(), arg), "RemoveFromAddressBook must not error")
	})

	testSentRequests(t, withoutResult((*Exchange).RemoveFromAddressBook), withoutResult(WebsocketAPI.RemoveFromAddressBook), `"ok"`, []sentRequest[RemoveFromAddressBookRequest]{
		{"an address", &RemoveFromAddressBookRequest{Currency: currency.XRP, Type: AddressBookTypeWithdrawal, Address: "address", Network: "networks/xrp-mainnet", Tag: "1234"}, `private/remove_from_address_book {"currency":"XRP","type":"withdrawal","address":"address","network":"networks/xrp-mainnet","tag":"1234"}`},
		{"an entry's ID", &RemoveFromAddressBookRequest{Currency: currency.ETH, Type: AddressBookTypeTransfer, EntryID: mockAddressBookEntryID}, `private/remove_from_address_book {"currency":"ETH","type":"transfer","id":"` + mockAddressBookEntryID + `"}`},
	})

	err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":"failed"}`).RemoveFromAddressBook(t.Context(), arg)
	assert.ErrorIs(t, err, errUnexpectedResult, "RemoveFromAddressBook should reject a result other than ok")
	err = newUnavailableServerExchange(t).RemoveFromAddressBook(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "RemoveFromAddressBook should return the request failure")
}

// testSaveAddressBeneficiaryRequest is the documented request saving an address's beneficiary information
func testSaveAddressBeneficiaryRequest() *SaveAddressBeneficiaryRequest {
	return &SaveAddressBeneficiaryRequest{
		Currency:               currency.BTC,
		Address:                mockLegacyAddress,
		Agreed:                 true,
		BeneficiaryVASPName:    "Money's Gone",
		BeneficiaryVASPDID:     "did:example:123456789abcdefghi",
		BeneficiaryVASPWebsite: "https://example.com",
		BeneficiaryFirstName:   "John",
		BeneficiaryLastName:    "Doe",
		BeneficiaryCompanyName: "Example Corp",
		BeneficiaryAddress:     "NL, Amsterdam, Street, 1",
	}
}

func TestSaveAddressBeneficiary(t *testing.T) {
	t.Parallel()
	_, err := e.SaveAddressBeneficiary(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SaveAddressBeneficiary must reject a nil request")
	for _, tc := range []struct {
		name  string
		unset func(*SaveAddressBeneficiaryRequest)
		err   error
	}{
		{"currency", func(arg *SaveAddressBeneficiaryRequest) { arg.Currency = currency.EMPTYCODE }, currency.ErrCurrencyCodeEmpty},
		{"address", func(arg *SaveAddressBeneficiaryRequest) { arg.Address = "" }, errAddressRequired},
		{"VASP name", func(arg *SaveAddressBeneficiaryRequest) { arg.BeneficiaryVASPName = "" }, errBeneficiaryVASPNameRequired},
		{"VASP DID", func(arg *SaveAddressBeneficiaryRequest) { arg.BeneficiaryVASPDID = "" }, errBeneficiaryVASPDIDRequired},
		{"beneficiary address", func(arg *SaveAddressBeneficiaryRequest) { arg.BeneficiaryAddress = "" }, errBeneficiaryAddressRequired},
	} {
		t.Run("no "+tc.name+" with every other text field", func(t *testing.T) {
			t.Parallel()
			arg := testSaveAddressBeneficiaryRequest()
			arg.Tag = "1234"
			tc.unset(arg)
			_, err := e.SaveAddressBeneficiary(t.Context(), arg)
			assert.ErrorIsf(t, err, tc.err, "SaveAddressBeneficiary should reject an empty %s", tc.name)
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := testSaveAddressBeneficiaryRequest()
		arg.Address = liveForeignAddress
		_, err := e.SaveAddressBeneficiary(t.Context(), arg)
		requireRefusedOnMerits(t, err, "SaveAddressBeneficiary")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.SaveAddressBeneficiary(t.Context(), testSaveAddressBeneficiaryRequest())
		require.NoError(t, err, "SaveAddressBeneficiary must not error")
		assert.Equal(t, testAddressBeneficiary(), result, "SaveAddressBeneficiary should decode every field")
	})

	testSentRequests(t, (*Exchange).SaveAddressBeneficiary, WebsocketAPI.SaveAddressBeneficiary, "{}", []sentRequest[SaveAddressBeneficiaryRequest]{
		{
			"every parameter",
			&SaveAddressBeneficiaryRequest{
				Currency: currency.XRP, Address: "address", Tag: "1234", Agreed: true, Unhosted: true, BeneficiaryVASPName: "vasp", BeneficiaryVASPDID: "did:web:vasp",
				BeneficiaryVASPWebsite: "https://vasp.example", BeneficiaryFirstName: "Alice", BeneficiaryLastName: "Smith", BeneficiaryCompanyName: "company", BeneficiaryAddress: "street",
			},
			`private/save_address_beneficiary {"currency":"XRP","address":"address","tag":"1234","agreed":true,"personal":false,"unhosted":true,"beneficiary_vasp_name":"vasp","beneficiary_vasp_did":"did:web:vasp","beneficiary_vasp_website":"https://vasp.example","beneficiary_first_name":"Alice","beneficiary_last_name":"Smith","beneficiary_company_name":"company","beneficiary_address":"street"}`,
		},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).SaveAddressBeneficiary(t.Context(), testSaveAddressBeneficiaryRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "SaveAddressBeneficiary should reject a null result")
	_, err = newUnavailableServerExchange(t).SaveAddressBeneficiary(t.Context(), testSaveAddressBeneficiaryRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "SaveAddressBeneficiary should return the request failure")
}

// testLegacySecurityKeyRequest is the documented legacy wallet type request making withdrawals to an address need a
// security key
func testLegacySecurityKeyRequest() *SetAddressRequiresSecurityKeyRequest {
	return &SetAddressRequiresSecurityKeyRequest{Currency: currency.BTC, Type: AddressBookTypeWithdrawal, Address: mockLegacyAddress, RequiresSecurityKey: true}
}

// testLegacySecurityKeyEntry is the documented legacy wallet type entry the mock sets the security key requirement of
func testLegacySecurityKeyEntry() *AddressBookEntryResponse {
	return &AddressBookEntryResponse{
		Currency:             currency.BTC,
		Address:              mockLegacyAddress,
		Type:                 AddressBookTypeWithdrawal,
		Label:                "Main address",
		CreationTimestamp:    types.Time(time.UnixMilli(1536569522277)),
		Status:               "ready",
		RequiresConfirmation: true,
		RequiresSecurityKey:  true,
	}
}

func TestSetAddressRequiresSecurityKey(t *testing.T) {
	t.Parallel()
	_, err := e.SetAddressRequiresSecurityKey(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SetAddressRequiresSecurityKey must reject a nil request")
	_, err = e.SetAddressRequiresSecurityKey(t.Context(), &SetAddressRequiresSecurityKeyRequest{Type: AddressBookTypeWithdrawal, Address: mockLegacyAddress})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "SetAddressRequiresSecurityKey must reject an empty currency")
	for _, addressBookType := range []string{AddressBookTypeDepositSource, AddressBookTypeDeposit} {
		t.Run("type "+addressBookType, func(t *testing.T) {
			t.Parallel()
			_, err := e.SetAddressRequiresSecurityKey(t.Context(), &SetAddressRequiresSecurityKeyRequest{Currency: currency.BTC, Type: addressBookType, Address: mockLegacyAddress})
			assert.ErrorIsf(t, err, errInvalidAddressBookType, "SetAddressRequiresSecurityKey should reject address book type %s, which it cannot set", addressBookType)
		})
	}
	_, err = e.SetAddressRequiresSecurityKey(t.Context(), &SetAddressRequiresSecurityKeyRequest{Currency: currency.XRP, Type: AddressBookTypeWithdrawal, Network: "networks/xrp-mainnet", Tag: "1234"})
	require.ErrorIs(t, err, errAddressOrEntryIDRequired, "SetAddressRequiresSecurityKey must reject a request without an address or entry ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.SetAddressRequiresSecurityKey(t.Context(), &SetAddressRequiresSecurityKeyRequest{Currency: currency.BTC, Type: AddressBookTypeWithdrawal, Address: liveForeignAddress, RequiresSecurityKey: true})
		requireRefusedOnMerits(t, err, "SetAddressRequiresSecurityKey")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.SetAddressRequiresSecurityKey(t.Context(), testLegacySecurityKeyRequest())
		require.NoError(t, err, "SetAddressRequiresSecurityKey must not error")
		assert.Equal(t, testLegacySecurityKeyEntry(), result, "SetAddressRequiresSecurityKey should decode every field")

		result, err = e.SetAddressRequiresSecurityKey(t.Context(), &SetAddressRequiresSecurityKeyRequest{Currency: currency.ETH, Type: AddressBookTypeWithdrawal, EntryID: mockAddressBookEntryID, RequiresSecurityKey: true})
		require.NoError(t, err, "SetAddressRequiresSecurityKey must not error for a Coinbase wallet type entry")
		exp := &AddressBookEntryResponse{
			ID:                  mockAddressBookEntryID,
			Currency:            currency.ETH,
			Address:             mockCoinbaseAddress,
			Type:                AddressBookTypeWithdrawal,
			Kind:                "onchain",
			Label:               "Main address",
			CreationTimestamp:   types.Time(time.UnixMilli(1719993033041)),
			UpdatedTimestamp:    types.Time(time.UnixMilli(1720252232860)),
			Status:              "ready",
			RequiresSecurityKey: true,
			Network:             mockEthereumNetwork,
			NetworkDisplayName:  "Ethereum",
		}
		assert.Equal(t, exp, result, "SetAddressRequiresSecurityKey should decode a Coinbase wallet type entry")
	})

	testSentRequests(t, (*Exchange).SetAddressRequiresSecurityKey, WebsocketAPI.SetAddressRequiresSecurityKey, "{}", []sentRequest[SetAddressRequiresSecurityKeyRequest]{
		{"an address on a network", &SetAddressRequiresSecurityKeyRequest{Currency: currency.XRP, Type: AddressBookTypeTransfer, Address: "address", Network: "networks/xrp-mainnet", Tag: "1234", RequiresSecurityKey: true}, `private/set_address_requires_security_key {"currency":"XRP","type":"transfer","address":"address","network":"networks/xrp-mainnet","tag":"1234","value":true}`},
		{"an entry's ID", &SetAddressRequiresSecurityKeyRequest{Currency: currency.ETH, Type: AddressBookTypeWithdrawal, EntryID: mockAddressBookEntryID}, `private/set_address_requires_security_key {"currency":"ETH","type":"withdrawal","id":"` + mockAddressBookEntryID + `","value":false}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).SetAddressRequiresSecurityKey(t.Context(), testLegacySecurityKeyRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "SetAddressRequiresSecurityKey should reject a null result")
	_, err = newUnavailableServerExchange(t).SetAddressRequiresSecurityKey(t.Context(), testLegacySecurityKeyRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "SetAddressRequiresSecurityKey should return the request failure")
}

// testSetClearanceOriginatorRequest is the documented request setting a deposit's originator
func testSetClearanceOriginatorRequest() *SetClearanceOriginatorRequest {
	return &SetClearanceOriginatorRequest{
		Deposit: ClearanceDepositID{
			Currency:        currency.BTC,
			UserID:          mockDepositUserID,
			Address:         mockWithdrawalAddress,
			TransactionHash: mockDepositTransactionHash,
		},
		Originator: ClearanceOriginator{
			FirstName:   "First",
			LastName:    "Last",
			CompanyName: "Company Name",
			Address:     "NL, Amsterdam, Street, 1",
		},
	}
}

// testClearedDeposit is the documented deposit the mock sets the originator of
func testClearedDeposit() *DepositResponse {
	return &DepositResponse{
		Currency:          currency.BTC,
		UserID:            mockDepositUserID,
		Address:           mockWithdrawalAddress,
		Amount:            0.4,
		State:             "completed",
		TransactionID:     mockDepositTransactionHash,
		SourceAddress:     "A3BqqD5GRJ8wHy1PYyCXTe9ke5226Fha123",
		ReceivedTimestamp: types.Time(time.UnixMilli(1550574558607)),
		UpdatedTimestamp:  types.Time(time.UnixMilli(1550574558807)),
		Note:              "Note",
		ClearanceState:    "in_progress",
	}
}

func TestSetClearanceOriginator(t *testing.T) {
	t.Parallel()
	_, err := e.SetClearanceOriginator(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SetClearanceOriginator must reject a nil request")
	arg := testSetClearanceOriginatorRequest()
	arg.Deposit.Currency = currency.EMPTYCODE
	_, err = e.SetClearanceOriginator(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "SetClearanceOriginator must reject a deposit without a currency")
	arg = testSetClearanceOriginatorRequest()
	arg.Deposit.UserID = 0
	_, err = e.SetClearanceOriginator(t.Context(), arg)
	require.ErrorIs(t, err, errDepositUserIDRequired, "SetClearanceOriginator must reject a deposit without a user ID")
	arg = testSetClearanceOriginatorRequest()
	arg.Deposit.Address = ""
	_, err = e.SetClearanceOriginator(t.Context(), arg)
	require.ErrorIs(t, err, errAddressRequired, "SetClearanceOriginator must reject a deposit without an address")
	arg = testSetClearanceOriginatorRequest()
	arg.Deposit.TransactionHash = ""
	_, err = e.SetClearanceOriginator(t.Context(), arg)
	require.ErrorIs(t, err, errTransactionHashRequired, "SetClearanceOriginator must reject a deposit without a transaction hash")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := testSetClearanceOriginatorRequest()
		arg.Deposit.UserID = liveForeignID
		_, err := e.SetClearanceOriginator(t.Context(), arg)
		requireRefusedOnMerits(t, err, "SetClearanceOriginator")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.SetClearanceOriginator(t.Context(), testSetClearanceOriginatorRequest())
		require.NoError(t, err, "SetClearanceOriginator must not error")
		assert.Equal(t, testClearedDeposit(), result, "SetClearanceOriginator should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).SetClearanceOriginator(t.Context(), testSetClearanceOriginatorRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "SetClearanceOriginator should reject a null result")
	_, err = newUnavailableServerExchange(t).SetClearanceOriginator(t.Context(), testSetClearanceOriginatorRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "SetClearanceOriginator should return the request failure")
}

func TestSetCoinbaseSubaccountWithdrawalsAllowed(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		// false is Deribit's default, as nothing reads the setting back to restore
		result, err := e.SetCoinbaseSubaccountWithdrawalsAllowed(t.Context(), false)
		if requireAnsweredOnMerits(t, err, "SetCoinbaseSubaccountWithdrawalsAllowed") {
			assert.False(t, result.Enabled, "SetCoinbaseSubaccountWithdrawalsAllowed should forbid subaccount withdrawals")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.SetCoinbaseSubaccountWithdrawalsAllowed(t.Context(), true)
		require.NoError(t, err, "SetCoinbaseSubaccountWithdrawalsAllowed must not error")
		assert.Equal(t, &CoinbaseSubaccountWithdrawalsResponse{Enabled: true}, result, "SetCoinbaseSubaccountWithdrawalsAllowed should decode the setting")
		result, err = e.SetCoinbaseSubaccountWithdrawalsAllowed(t.Context(), false)
		require.NoError(t, err, "SetCoinbaseSubaccountWithdrawalsAllowed must not error when forbidding withdrawals")
		assert.Equal(t, &CoinbaseSubaccountWithdrawalsResponse{}, result, "SetCoinbaseSubaccountWithdrawalsAllowed should send and decode a false setting")
	})

	_, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).SetCoinbaseSubaccountWithdrawalsAllowed(t.Context(), true)
	assert.ErrorIs(t, err, common.ErrNoResponse, "SetCoinbaseSubaccountWithdrawalsAllowed should reject a null result")
	_, err = newUnavailableServerExchange(t).SetCoinbaseSubaccountWithdrawalsAllowed(t.Context(), true)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SetCoinbaseSubaccountWithdrawalsAllowed should return the request failure")
}

// testSubmitTransferBetweenSubaccountsRequest is the documented transfer between subaccounts, with the nonce example
func testSubmitTransferBetweenSubaccountsRequest() *SubmitTransferBetweenSubaccountsRequest {
	return &SubmitTransferBetweenSubaccountsRequest{
		Currency:    currency.ETH,
		Amount:      12.1234,
		Destination: mockDestinationSubaccountID,
		Source:      mockSourceSubaccountID,
		Nonce:       mockIdempotencyNonce,
	}
}

// testTransferBetweenSubaccounts is the documented transfer the mock transfer between subaccounts returns, with the
// nonce it was requested with
func testTransferBetweenSubaccounts() *TransferResponse {
	transfer := testTransfer()
	transfer.Nonce = mockIdempotencyNonce
	return transfer
}

func TestSubmitTransferBetweenSubaccounts(t *testing.T) {
	t.Parallel()
	_, err := e.SubmitTransferBetweenSubaccounts(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SubmitTransferBetweenSubaccounts must reject a nil request")
	arg := testSubmitTransferBetweenSubaccountsRequest()
	arg.Currency = currency.EMPTYCODE
	_, err = e.SubmitTransferBetweenSubaccounts(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "SubmitTransferBetweenSubaccounts must reject an empty currency")
	arg = testSubmitTransferBetweenSubaccountsRequest()
	arg.Amount = 0
	_, err = e.SubmitTransferBetweenSubaccounts(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidAmount, "SubmitTransferBetweenSubaccounts must reject a zero amount")
	t.Run("a negative amount", func(t *testing.T) {
		t.Parallel()
		negative := testSubmitTransferBetweenSubaccountsRequest()
		negative.Amount = -1
		_, err := e.SubmitTransferBetweenSubaccounts(t.Context(), negative)
		assert.ErrorIs(t, err, errInvalidAmount, "SubmitTransferBetweenSubaccounts should reject a negative amount")
	})
	t.Run("amount below one", func(t *testing.T) {
		t.Parallel()
		ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{}}`)
		_, err := ex.SubmitTransferBetweenSubaccounts(t.Context(), &SubmitTransferBetweenSubaccountsRequest{Currency: currency.ETH, Amount: 0.5, Destination: mockDestinationSubaccountID})
		require.NoError(t, err, "SubmitTransferBetweenSubaccounts must not error for an amount below one")
		assert.JSONEq(t, `{"currency":"ETH","amount":0.5,"destination":20}`, lastParams(), "SubmitTransferBetweenSubaccounts should send an amount below one")
	})
	arg = testSubmitTransferBetweenSubaccountsRequest()
	arg.Destination = 0
	_, err = e.SubmitTransferBetweenSubaccounts(t.Context(), arg)
	require.ErrorIs(t, err, errTransferDestinationRequired, "SubmitTransferBetweenSubaccounts must reject an empty destination")
	arg = testSubmitTransferBetweenSubaccountsRequest()
	arg.Nonce = "short"
	_, err = e.SubmitTransferBetweenSubaccounts(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidIdempotencyNonce, "SubmitTransferBetweenSubaccounts must reject a nonce under 8 characters")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.SubmitTransferBetweenSubaccounts(t.Context(), &SubmitTransferBetweenSubaccountsRequest{Currency: currency.BTC, Amount: 0.0001, Destination: liveForeignID})
		requireRefusedOnMerits(t, err, "SubmitTransferBetweenSubaccounts")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.SubmitTransferBetweenSubaccounts(t.Context(), testSubmitTransferBetweenSubaccountsRequest())
		require.NoError(t, err, "SubmitTransferBetweenSubaccounts must not error")
		assert.Equal(t, testTransferBetweenSubaccounts(), result, "SubmitTransferBetweenSubaccounts should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).SubmitTransferBetweenSubaccounts(t.Context(), testSubmitTransferBetweenSubaccountsRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "SubmitTransferBetweenSubaccounts should reject a null result")
	_, err = newUnavailableServerExchange(t).SubmitTransferBetweenSubaccounts(t.Context(), testSubmitTransferBetweenSubaccountsRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "SubmitTransferBetweenSubaccounts should return the request failure")
}

// testSubmitTransferToSubaccountRequest is the documented transfer to a subaccount
func testSubmitTransferToSubaccountRequest() *SubmitTransferToSubaccountRequest {
	return &SubmitTransferToSubaccountRequest{Currency: currency.ETH, Amount: 12.1234, Destination: mockDestinationSubaccountID}
}

func TestSubmitTransferToSubaccount(t *testing.T) {
	t.Parallel()
	_, err := e.SubmitTransferToSubaccount(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SubmitTransferToSubaccount must reject a nil request")
	_, err = e.SubmitTransferToSubaccount(t.Context(), &SubmitTransferToSubaccountRequest{Amount: 1, Destination: mockDestinationSubaccountID})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "SubmitTransferToSubaccount must reject an empty currency")
	_, err = e.SubmitTransferToSubaccount(t.Context(), &SubmitTransferToSubaccountRequest{Currency: currency.ETH, Amount: -1, Destination: mockDestinationSubaccountID})
	require.ErrorIs(t, err, errInvalidAmount, "SubmitTransferToSubaccount must reject a negative amount")
	t.Run("zero amount", func(t *testing.T) {
		t.Parallel()
		_, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{}}`).SubmitTransferToSubaccount(t.Context(), &SubmitTransferToSubaccountRequest{Currency: currency.ETH, Destination: mockDestinationSubaccountID})
		assert.ErrorIs(t, err, errInvalidAmount, "SubmitTransferToSubaccount should reject a zero amount")
	})
	t.Run("amount below one", func(t *testing.T) {
		t.Parallel()
		ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{}}`)
		_, err := ex.SubmitTransferToSubaccount(t.Context(), &SubmitTransferToSubaccountRequest{Currency: currency.ETH, Amount: 0.5, Destination: mockDestinationSubaccountID})
		require.NoError(t, err, "SubmitTransferToSubaccount must not error for an amount below one")
		assert.JSONEq(t, `{"currency":"ETH","amount":0.5,"destination":20}`, lastParams(), "SubmitTransferToSubaccount should send an amount below one")
	})
	_, err = e.SubmitTransferToSubaccount(t.Context(), &SubmitTransferToSubaccountRequest{Currency: currency.ETH, Amount: 1})
	require.ErrorIs(t, err, errTransferDestinationRequired, "SubmitTransferToSubaccount must reject an empty destination")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.SubmitTransferToSubaccount(t.Context(), &SubmitTransferToSubaccountRequest{Currency: currency.BTC, Amount: 0.0001, Destination: liveForeignID})
		requireRefusedOnMerits(t, err, "SubmitTransferToSubaccount")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.SubmitTransferToSubaccount(t.Context(), testSubmitTransferToSubaccountRequest())
		require.NoError(t, err, "SubmitTransferToSubaccount must not error")
		assert.Equal(t, testTransfer(), result, "SubmitTransferToSubaccount should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).SubmitTransferToSubaccount(t.Context(), testSubmitTransferToSubaccountRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "SubmitTransferToSubaccount should reject a null result")
	_, err = newUnavailableServerExchange(t).SubmitTransferToSubaccount(t.Context(), testSubmitTransferToSubaccountRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "SubmitTransferToSubaccount should return the request failure")
}

// testSubmitTransferToUserRequest is the documented transfer to another user
func testSubmitTransferToUserRequest() *SubmitTransferToUserRequest {
	return &SubmitTransferToUserRequest{Currency: currency.ETH, Amount: 13.456, Destination: mockUserTransferDestination}
}

func TestSubmitTransferToUser(t *testing.T) {
	t.Parallel()
	_, err := e.SubmitTransferToUser(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SubmitTransferToUser must reject a nil request")
	_, err = e.SubmitTransferToUser(t.Context(), &SubmitTransferToUserRequest{Amount: 1, Destination: mockUserTransferDestination})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "SubmitTransferToUser must reject an empty currency")
	_, err = e.SubmitTransferToUser(t.Context(), &SubmitTransferToUserRequest{Currency: currency.ETH, Destination: mockUserTransferDestination})
	require.ErrorIs(t, err, errInvalidAmount, "SubmitTransferToUser must reject a zero amount")
	t.Run("a negative amount", func(t *testing.T) {
		t.Parallel()
		_, err := e.SubmitTransferToUser(t.Context(), &SubmitTransferToUserRequest{Currency: currency.ETH, Amount: -1, Destination: mockUserTransferDestination})
		assert.ErrorIs(t, err, errInvalidAmount, "SubmitTransferToUser should reject a negative amount")
	})
	t.Run("amount below one", func(t *testing.T) {
		t.Parallel()
		ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{}}`)
		_, err := ex.SubmitTransferToUser(t.Context(), &SubmitTransferToUserRequest{Currency: currency.ETH, Amount: 0.5, Destination: mockUserTransferDestination})
		require.NoError(t, err, "SubmitTransferToUser must not error for an amount below one")
		assert.JSONEq(t, `{"currency":"ETH","amount":0.5,"destination":"`+mockUserTransferDestination+`"}`, lastParams(), "SubmitTransferToUser should send an amount below one")
	})
	_, err = e.SubmitTransferToUser(t.Context(), &SubmitTransferToUserRequest{Currency: currency.ETH, Amount: 1})
	require.ErrorIs(t, err, errTransferDestinationRequired, "SubmitTransferToUser must reject an empty destination")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.SubmitTransferToUser(t.Context(), &SubmitTransferToUserRequest{Currency: currency.BTC, Amount: 0.0001, Destination: liveForeignAddress})
		requireRefusedOnMerits(t, err, "SubmitTransferToUser")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.SubmitTransferToUser(t.Context(), testSubmitTransferToUserRequest())
		require.NoError(t, err, "SubmitTransferToUser must not error")
		assert.Equal(t, testTransfer(), result, "SubmitTransferToUser should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).SubmitTransferToUser(t.Context(), testSubmitTransferToUserRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "SubmitTransferToUser should reject a null result")
	_, err = newUnavailableServerExchange(t).SubmitTransferToUser(t.Context(), testSubmitTransferToUserRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "SubmitTransferToUser should return the request failure")
}

// testLegacyUpdateInAddressBookRequest is the documented legacy wallet type request updating a withdrawal address
func testLegacyUpdateInAddressBookRequest() *UpdateInAddressBookRequest {
	return &UpdateInAddressBookRequest{
		Currency:             currency.BTC,
		Type:                 AddressBookTypeWithdrawal,
		Address:              mockLegacyAddress,
		Label:                "Main address",
		BeneficiaryVASPName:  "Money`s Gone",
		BeneficiaryVASPDID:   "did:example:123456789abcdefghi",
		BeneficiaryFirstName: "John",
		BeneficiaryLastName:  "Doe",
		BeneficiaryAddress:   "NL, Amsterdam, Street, 1",
		Agreed:               new(true),
		Personal:             new(false),
	}
}

// testCoinbaseUpdateInAddressBookRequest is the documented Coinbase wallet type request relabelling an entry
func testCoinbaseUpdateInAddressBookRequest() *UpdateInAddressBookRequest {
	return &UpdateInAddressBookRequest{Currency: currency.ETH, Type: AddressBookTypeWithdrawal, EntryID: mockAddressBookEntryID, Label: "Updated label"}
}

func TestUpdateInAddressBook(t *testing.T) {
	t.Parallel()
	_, err := e.UpdateInAddressBook(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "UpdateInAddressBook must reject a nil request")
	_, err = e.UpdateInAddressBook(t.Context(), &UpdateInAddressBookRequest{Type: AddressBookTypeWithdrawal, Address: mockLegacyAddress})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "UpdateInAddressBook must reject an empty currency")
	_, err = e.UpdateInAddressBook(t.Context(), &UpdateInAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeDeposit, Address: mockLegacyAddress})
	require.ErrorIs(t, err, errInvalidAddressBookType, "UpdateInAddressBook must reject an address book type it cannot update")
	_, err = e.UpdateInAddressBook(t.Context(), &UpdateInAddressBookRequest{
		Currency: currency.XRP, Type: AddressBookTypeWithdrawal, Network: "networks/xrp-mainnet", Tag: "1234", Label: "label",
		BeneficiaryVASPName: "vasp", BeneficiaryVASPDID: "did:web:vasp", BeneficiaryVASPWebsite: "https://vasp.example", BeneficiaryFirstName: "Alice",
		BeneficiaryLastName: "Smith", BeneficiaryCompanyName: "company", BeneficiaryAddress: "street", Name: "Alice Smith", Country: "NL",
		FinancialInstitution: "institution", Account: "account", AccountLocation: "DE", EntityType: BeneficiaryEntityTypeIndividual, WalletType: BeneficiaryWalletTypeExchange,
	})
	require.ErrorIs(t, err, errAddressOrEntryIDRequired, "UpdateInAddressBook must reject a request without an address or entry ID")
	_, err = e.UpdateInAddressBook(t.Context(), &UpdateInAddressBookRequest{Currency: currency.ETH, Type: AddressBookTypeWithdrawal, EntryID: mockAddressBookEntryID, WalletType: "custodial"})
	require.ErrorIs(t, err, errInvalidBeneficiaryWalletType, "UpdateInAddressBook must reject an undocumented beneficiary wallet type")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := testLegacyUpdateInAddressBookRequest()
		arg.Address = liveForeignAddress
		_, err := e.UpdateInAddressBook(t.Context(), arg)
		requireRefusedOnMerits(t, err, "UpdateInAddressBook")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.UpdateInAddressBook(t.Context(), testLegacyUpdateInAddressBookRequest())
		require.NoError(t, err, "UpdateInAddressBook must not error")
		assert.Equal(t, &UpdateInAddressBookResponse{}, result, "UpdateInAddressBook should accept a legacy wallet type acknowledgement")

		result, err = e.UpdateInAddressBook(t.Context(), testCoinbaseUpdateInAddressBookRequest())
		require.NoError(t, err, "UpdateInAddressBook must not error for a Coinbase wallet type entry")
		exp := testCoinbaseAddressBookEntry()
		exp.Label = "Updated label"
		exp.UpdatedTimestamp = types.Time(time.UnixMilli(1720252232860))
		exp.Status = "ready"
		exp.WaitingTimestamp = AddressWaitingTime{}
		exp.BeneficiaryUpdatedTimestamp = types.Time(time.UnixMilli(1720252232860))
		assert.Equal(t, &UpdateInAddressBookResponse{Entry: exp}, result, "UpdateInAddressBook should decode a Coinbase wallet type entry")
	})

	testSentRequests(t, (*Exchange).UpdateInAddressBook, WebsocketAPI.UpdateInAddressBook, `"ok"`, []sentRequest[UpdateInAddressBookRequest]{
		{
			"every parameter of a Coinbase wallet type account's entry",
			&UpdateInAddressBookRequest{
				Currency: currency.XRP, Type: AddressBookTypeWithdrawal, Address: "address", Network: "networks/xrp-mainnet", Tag: "1234", Label: "label",
				Name: "Alice Smith", Country: "NL", FinancialInstitution: "institution", Account: "account", AccountLocation: "DE",
				EntityType: BeneficiaryEntityTypeIndividual, WalletType: BeneficiaryWalletTypeExchange, IsSelf: new(false),
			},
			`private/update_in_address_book {"currency":"XRP","type":"withdrawal","address":"address","network":"networks/xrp-mainnet","tag":"1234","label":"label","name":"Alice Smith","country":"NL","financial_institution":"institution","account":"account","account_location":"DE","entity_type":"individual","wallet_type":"exchange","is_self":false}`,
		},
		{
			"every parameter of a legacy wallet type account's entry",
			&UpdateInAddressBookRequest{
				Currency: currency.USDC, Type: AddressBookTypeWithdrawal, Address: "address", Label: "label", BeneficiaryVASPName: "vasp", BeneficiaryVASPDID: "did:web:vasp",
				BeneficiaryVASPWebsite: "https://vasp.example", BeneficiaryFirstName: "Alice", BeneficiaryLastName: "Smith", BeneficiaryCompanyName: "company",
				BeneficiaryAddress: "street", Agreed: new(true), Personal: new(false),
			},
			`private/update_in_address_book {"currency":"USDC","type":"withdrawal","address":"address","label":"label","beneficiary_vasp_name":"vasp","beneficiary_vasp_did":"did:web:vasp","beneficiary_vasp_website":"https://vasp.example","beneficiary_first_name":"Alice","beneficiary_last_name":"Smith","beneficiary_company_name":"company","beneficiary_address":"street","agreed":true,"personal":false}`,
		},
		{"an entry's ID", &UpdateInAddressBookRequest{Currency: currency.ETH, Type: AddressBookTypeWithdrawal, EntryID: mockAddressBookEntryID, Label: "label"}, `private/update_in_address_book {"currency":"ETH","type":"withdrawal","id":"` + mockAddressBookEntryID + `","label":"label"}`},
		{"a transfer address", &UpdateInAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeTransfer, Address: "address", Label: "label"}, `private/update_in_address_book {"currency":"BTC","type":"transfer","address":"address","label":"label"}`},
		{"a deposit source", &UpdateInAddressBookRequest{Currency: currency.BTC, Type: AddressBookTypeDepositSource, Address: "address", Label: "label"}, `private/update_in_address_book {"currency":"BTC","type":"deposit_source","address":"address","label":"label"}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).UpdateInAddressBook(t.Context(), testLegacyUpdateInAddressBookRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "UpdateInAddressBook should reject a null result")
	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":"failed"}`).UpdateInAddressBook(t.Context(), testLegacyUpdateInAddressBookRequest())
	assert.ErrorIs(t, err, errUnexpectedResult, "UpdateInAddressBook should reject an acknowledgement other than ok")
	_, err = newUnavailableServerExchange(t).UpdateInAddressBook(t.Context(), testLegacyUpdateInAddressBookRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "UpdateInAddressBook should return the request failure")
}

// testLegacyWithdrawRequest is the documented legacy wallet type withdrawal, with the nonce example
func testLegacyWithdrawRequest() *WithdrawRequest {
	return &WithdrawRequest{
		Currency: currency.BTC,
		Amount:   0.4,
		Address:  mockWithdrawalAddress,
		Priority: WithdrawalPriorityMid,
		Nonce:    mockIdempotencyNonce,
	}
}

// testRequestedLegacyWithdrawal is the documented legacy wallet type withdrawal the mock withdrawal returns, with the
// nonce it was requested with
func testRequestedLegacyWithdrawal() *WithdrawalResponse {
	withdrawal := testLegacyWithdrawal()
	withdrawal.Nonce = mockIdempotencyNonce
	return withdrawal
}

func TestWithdraw(t *testing.T) {
	t.Parallel()
	_, err := e.Withdraw(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "Withdraw must reject a nil request")
	arg := testLegacyWithdrawRequest()
	arg.Currency = currency.EMPTYCODE
	_, err = e.Withdraw(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "Withdraw must reject an empty currency")
	arg = testLegacyWithdrawRequest()
	arg.Amount = 0
	_, err = e.Withdraw(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidAmount, "Withdraw must reject a zero amount")
	t.Run("a negative amount", func(t *testing.T) {
		t.Parallel()
		negative := testLegacyWithdrawRequest()
		negative.Amount = -0.4
		_, err := e.Withdraw(t.Context(), negative)
		assert.ErrorIs(t, err, errInvalidAmount, "Withdraw should reject a negative amount")
	})
	arg = testLegacyWithdrawRequest()
	arg.Address, arg.Network, arg.Tag = "", "networks/bitcoin-mainnet", "1234"
	_, err = e.Withdraw(t.Context(), arg)
	require.ErrorIs(t, err, errAddressOrEntryIDRequired, "Withdraw must reject a request without an address or entry ID")
	arg = testLegacyWithdrawRequest()
	arg.Priority = "urgent"
	_, err = e.Withdraw(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidWithdrawalPriority, "Withdraw must reject an undocumented priority")
	for _, tc := range []struct{ name, priority string }{
		{name: "capitalised", priority: "Normal"},
		{name: "trailing space", priority: "normal "},
		{name: "leading space", priority: " normal"},
		{name: "first letters", priority: "norm"},
		{name: "last letters", priority: "mal"},
		{name: "extra prefix", priority: "xnormal"},
		{name: "hyphenated", priority: "very-low"},
		{name: "space separated", priority: "very low"},
		{name: "medium for mid", priority: "medium"},
		{name: "undocumented default", priority: "default"},
	} {
		t.Run(tc.name+" priority", func(t *testing.T) {
			t.Parallel()
			ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":null}`)
			withdrawRequest := testLegacyWithdrawRequest()
			withdrawRequest.Priority = tc.priority
			_, err := ex.Withdraw(t.Context(), withdrawRequest)
			assert.ErrorIsf(t, err, errInvalidWithdrawalPriority, "Withdraw should reject the undocumented priority %q", tc.priority)
			assert.Emptyf(t, lastParams(), "Withdraw should send nothing for the undocumented priority %q", tc.priority)
		})
	}
	for _, priority := range []string{"insane", "extreme_high", "very_high", "high", "normal", "mid", "low", "very_low"} {
		t.Run("priority "+priority, func(t *testing.T) {
			t.Parallel()
			ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{"address":"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBz","amount":0.4,"created_timestamp":1550571443070,"currency":"BTC","fee":0.0001,"id":1,"priority":0.15,"state":"unconfirmed","updated_timestamp":1550571443070}}`)
			withdrawRequest := testLegacyWithdrawRequest()
			withdrawRequest.Priority = priority
			_, err := ex.Withdraw(t.Context(), withdrawRequest)
			require.NoErrorf(t, err, "Withdraw must not error for the documented priority %s", priority)
			assert.JSONEqf(t, `{"currency":"BTC","amount":0.4,"address":"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBz","priority":"`+priority+`","nonce":"bF1_gfgcsd"}`, lastParams(), "Withdraw should send the priority %s", priority)
		})
	}
	arg = testLegacyWithdrawRequest()
	arg.Nonce = strings.Repeat("n", 129)
	_, err = e.Withdraw(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidIdempotencyNonce, "Withdraw must reject a nonce over 128 characters")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := testLegacyWithdrawRequest()
		arg.Address = liveForeignAddress
		arg.Amount = 0.0001
		arg.Nonce = ""
		_, err := e.Withdraw(t.Context(), arg)
		requireRefusedOnMerits(t, err, "Withdraw")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.Withdraw(t.Context(), testLegacyWithdrawRequest())
		require.NoError(t, err, "Withdraw must not error")
		assert.Equal(t, testRequestedLegacyWithdrawal(), result, "Withdraw should decode every field")

		result, err = e.Withdraw(t.Context(), &WithdrawRequest{Currency: currency.ETH, Amount: 0.5, EntryID: mockAddressBookEntryID})
		require.NoError(t, err, "Withdraw must not error for a Coinbase wallet type entry")
		exp := &WithdrawalResponse{
			ID:                     mockAddressBookEntryID,
			TransferIdempotencyKey: "a1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d",
			Currency:               currency.ETH,
			State:                  "unconfirmed",
			Amount:                 0.5,
			Address:                mockCoinbaseAddress,
			Network:                mockEthereumNetwork,
			NetworkDisplayName:     "Ethereum",
			CreatedTimestamp:       types.Time(time.UnixMilli(1719993033041)),
			UpdatedTimestamp:       types.Time(time.UnixMilli(1719993033041)),
		}
		assert.Equal(t, exp, result, "Withdraw should decode a Coinbase wallet type withdrawal")
	})

	testSentRequests(t, (*Exchange).Withdraw, WebsocketAPI.Withdraw, "{}", []sentRequest[WithdrawRequest]{
		{"every parameter of a Coinbase wallet type account's withdrawal to an address", &WithdrawRequest{Currency: currency.XRP, Amount: 1.5, Address: "address", Network: "networks/xrp-mainnet", Tag: "1234"}, `private/withdraw {"currency":"XRP","amount":1.5,"address":"address","network":"networks/xrp-mainnet","tag":"1234"}`},
		{"a Coinbase wallet type account's withdrawal to an entry", &WithdrawRequest{Currency: currency.ETH, Amount: 0.5, EntryID: mockAddressBookEntryID}, `private/withdraw {"currency":"ETH","amount":0.5,"id":"` + mockAddressBookEntryID + `"}`},
		{"every parameter of a legacy wallet type account's withdrawal", &WithdrawRequest{Currency: currency.BTC, Amount: 0.4, Address: "address", Priority: WithdrawalPriorityMid, Nonce: "nonce-1234"}, `private/withdraw {"currency":"BTC","amount":0.4,"address":"address","priority":"mid","nonce":"nonce-1234"}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).Withdraw(t.Context(), testLegacyWithdrawRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "Withdraw should reject a null result")
	_, err = newUnavailableServerExchange(t).Withdraw(t.Context(), testLegacyWithdrawRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "Withdraw should return the request failure")
}

func TestValidateAddressBookType(t *testing.T) {
	t.Parallel()
	assert.NoError(t, validateAddressBookType(AddressBookTypeTransfer, AddressBookTypeTransfer, AddressBookTypeWithdrawal), "validateAddressBookType should accept an accepted type")
	for _, addressBookType := range []string{"", "Withdrawal", AddressBookTypeDepositSource} {
		t.Run(subtestName(addressBookType), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateAddressBookType(addressBookType, AddressBookTypeTransfer, AddressBookTypeWithdrawal), errInvalidAddressBookType, "validateAddressBookType should reject type %q", addressBookType)
		})
	}
}

func TestValidateAddressBookEntry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		currency currency.Code
		addrType string
		address  string
		entryID  string
		err      error
	}{
		{name: "empty currency", addrType: AddressBookTypeWithdrawal, address: mockLegacyAddress, err: currency.ErrCurrencyCodeEmpty},
		{name: "unaccepted type", currency: currency.BTC, addrType: AddressBookTypeDeposit, address: mockLegacyAddress, err: errInvalidAddressBookType},
		{name: "no address or entry ID", currency: currency.BTC, addrType: AddressBookTypeWithdrawal, err: errAddressOrEntryIDRequired},
		{name: "address", currency: currency.BTC, addrType: AddressBookTypeWithdrawal, address: mockLegacyAddress},
		{name: "entry ID", currency: currency.NewCode("all"), addrType: AddressBookTypeTransfer, entryID: mockAddressBookEntryID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateAddressBookEntry(tc.currency, tc.addrType, tc.address, tc.entryID, AddressBookTypeTransfer, AddressBookTypeWithdrawal)
			assert.ErrorIsf(t, err, tc.err, "validateAddressBookEntry should return the expected error for %s", tc.name)
		})
	}
}

func TestValidateBeneficiaryTypes(t *testing.T) {
	t.Parallel()
	for _, entityType := range []string{"", "organization", "individual"} {
		t.Run(subtestName(entityType), func(t *testing.T) {
			t.Parallel()
			for _, walletType := range []string{"", "exchange", "self_hosted"} {
				t.Run(subtestName(walletType), func(t *testing.T) {
					t.Parallel()
					assert.NoErrorf(t, validateBeneficiaryTypes(entityType, walletType), "validateBeneficiaryTypes should accept entity type %q and wallet type %q", entityType, walletType)
				})
			}
			for _, walletType := range []string{"hosted", "Exchange"} {
				t.Run("undocumented wallet type "+walletType, func(t *testing.T) {
					t.Parallel()
					assert.ErrorIsf(t, validateBeneficiaryTypes(entityType, walletType), errInvalidBeneficiaryWalletType, "validateBeneficiaryTypes should reject entity type %q with the undocumented wallet type %q", entityType, walletType)
				})
			}
		})
	}
	for _, entityType := range []string{"organisation", "Individual"} {
		t.Run("undocumented entity type "+entityType, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateBeneficiaryTypes(entityType, ""), errInvalidBeneficiaryEntityType, "validateBeneficiaryTypes should reject the undocumented entity type %q", entityType)
		})
	}
}

func TestValidateIdempotencyNonce(t *testing.T) {
	t.Parallel()
	for _, nonce := range []string{"", strings.Repeat("n", 8), strings.Repeat("n", 128), strings.Repeat("é", 8)} {
		t.Run(subtestName(nonce), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateIdempotencyNonce(nonce), "validateIdempotencyNonce should accept a nonce of %d characters", utf8.RuneCountInString(nonce))
		})
	}
	for _, nonce := range []string{strings.Repeat("n", 7), strings.Repeat("n", 129), strings.Repeat("é", 7)} {
		t.Run(subtestName(nonce), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateIdempotencyNonce(nonce), errInvalidIdempotencyNonce, "validateIdempotencyNonce should reject a nonce of %d characters", utf8.RuneCountInString(nonce))
		})
	}
}

func TestAddressWaitingTimeUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input string
		exp   time.Time
	}{
		{input: `1720252232861`, exp: time.UnixMilli(1720252232861)},
		{input: `null`, exp: time.UnixMilli(1720252232860)},
		{input: `true`},
		{input: `false`},
	} {
		t.Run(subtestName(tc.input), func(t *testing.T) {
			t.Parallel()
			waiting := AddressWaitingTime(time.UnixMilli(1720252232860))
			require.NoErrorf(t, json.Unmarshal([]byte(tc.input), &waiting), "Unmarshal must not error for %s", tc.input)
			assert.Equalf(t, tc.exp, waiting.Time(), "UnmarshalJSON should replace the time held before with %s, or keep it for null", tc.input)
		})
	}
	var waiting AddressWaitingTime
	assert.Error(t, json.Unmarshal([]byte(`"soon"`), &waiting), "UnmarshalJSON should reject a value that is not a timestamp or boolean")
}

func TestAddressWaitingTimeTime(t *testing.T) {
	t.Parallel()
	assert.True(t, AddressWaitingTime{}.Time().IsZero(), "Time should return the zero time for an entry not waiting")
	usable := time.UnixMilli(1720252232860)
	assert.Equal(t, usable, AddressWaitingTime(types.Time(usable)).Time(), "Time should return when the entry becomes usable")
}

func TestWithdrawalIDUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input string
		exp   WithdrawalID
	}{
		{input: `1`, exp: "1"},
		{input: `12345678901234`, exp: "12345678901234"},
		{input: `"0190a1b2-7c3d-7e5f-8a9b-0c1d2e3f4a5b"`, exp: "0190a1b2-7c3d-7e5f-8a9b-0c1d2e3f4a5b"},
		{input: `null`, exp: "7"},
	} {
		t.Run(subtestName(tc.input), func(t *testing.T) {
			t.Parallel()
			id := WithdrawalID("7")
			require.NoErrorf(t, json.Unmarshal([]byte(tc.input), &id), "Unmarshal must not error for %s", tc.input)
			assert.Equalf(t, tc.exp, id, "UnmarshalJSON should replace the ID held before with %s, or keep it for null", tc.input)
		})
	}
	for _, input := range []string{`-1`, `1.5`, `true`, `{}`} {
		t.Run(subtestName(input), func(t *testing.T) {
			t.Parallel()
			var id WithdrawalID
			assert.ErrorIsf(t, json.Unmarshal([]byte(input), &id), errInvalidWithdrawalID, "UnmarshalJSON should reject %s", input)
		})
	}
	t.Run("a string cut short", func(t *testing.T) {
		t.Parallel()
		var id WithdrawalID
		assert.ErrorIs(t, id.UnmarshalJSON([]byte(`"0190a1b2`)), errInvalidWithdrawalID, "UnmarshalJSON should reject a string cut short")
	})
}

func TestRewardEligibilityResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var result RewardEligibilityResponse
	require.NoError(t, json.Unmarshal([]byte(`{"usdc":{"eligibility_status":"partially_eligible","apr_sma7":4.156},"steth":{"eligibility_status":"eligible","apr_sma7":2.5}}`), &result), "Unmarshal must not error")
	exp := RewardEligibilityResponse{
		currency.USDC:  {EligibilityStatus: "partially_eligible", APRSimpleMovingAverage7Day: 4.156},
		currency.STETH: {EligibilityStatus: "eligible", APRSimpleMovingAverage7Day: 2.5},
	}
	assert.Equal(t, exp, result, "UnmarshalJSON should key each eligibility by its upper case currency code, so the package's currency codes find it")

	result = nil
	require.NoError(t, json.Unmarshal([]byte(`null`), &result), "Unmarshal must not error for null")
	assert.Nil(t, result, "UnmarshalJSON should leave a null result nil")
	require.NoError(t, json.Unmarshal([]byte(`{}`), &result), "Unmarshal must not error for an empty object")
	assert.Equal(t, RewardEligibilityResponse{}, result, "UnmarshalJSON should decode an empty object as an empty map")
	assert.Error(t, json.Unmarshal([]byte(`[]`), &result), "UnmarshalJSON should reject a result that is not an object")
}

func TestUpdateInAddressBookResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var result UpdateInAddressBookResponse
	require.NoError(t, json.Unmarshal([]byte(`"ok"`), &result), "Unmarshal must not error for an acknowledgement")
	assert.Nil(t, result.Entry, "UnmarshalJSON should leave Entry nil for an acknowledgement")

	require.NoError(t, json.Unmarshal([]byte(`{"id":"0190a1b2-7c3d-7e5f-8a9b-0c1d2e3f4a5b","currency":"ETH","label":"Updated label"}`), &result), "Unmarshal must not error for an entry")
	assert.Equal(t, UpdateInAddressBookResponse{Entry: &AddressBookEntryResponse{ID: mockAddressBookEntryID, Currency: currency.ETH, Label: "Updated label"}}, result, "UnmarshalJSON should decode the updated entry")

	require.NoError(t, json.Unmarshal([]byte(`"ok"`), &result), "Unmarshal must not error for an acknowledgement after an entry")
	assert.Nil(t, result.Entry, "UnmarshalJSON should clear a previously decoded entry for an acknowledgement")

	for _, acknowledgement := range []string{"", "failed", "OK"} {
		t.Run("acknowledgement "+subtestName(acknowledgement), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, json.Unmarshal([]byte(`"`+acknowledgement+`"`), new(UpdateInAddressBookResponse)), errUnexpectedResult, "UnmarshalJSON should reject the acknowledgement %q", acknowledgement)
		})
	}
	assert.Error(t, json.Unmarshal([]byte(`[]`), &result), "UnmarshalJSON should reject a result that is neither an acknowledgement nor an entry")
	t.Run("an acknowledgement cut short", func(t *testing.T) {
		t.Parallel()
		assert.Error(t, new(UpdateInAddressBookResponse).UnmarshalJSON([]byte(`"ok`)), "UnmarshalJSON should reject an acknowledgement cut short")
	})
}
