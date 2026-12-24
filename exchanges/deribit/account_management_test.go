package deribit

import (
	"context"
	"net/http"
	"strings"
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

const (
	// mockAPIKeyID is the API key the mock API key requests act on; mockAPIKeyName and mockEditedAPIKeyName are the
	// names the mock rename and edit give it
	mockAPIKeyID         = 3
	mockAPIKeyName       = "KeyName3"
	mockEditedAPIKeyName = "NewKeyName"
	// mockCreatedAPIKeyName and mockCreatedAPIKeyPublicKey create the mock asymmetric API key
	mockCreatedAPIKeyName      = "Public key 1"
	mockCreatedAPIKeyPublicKey = "-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEAM7FWhKquNqLmTOV4hfYT5r3AjrYiORTT6Tn5HIfFNV8=\n-----END PUBLIC KEY-----"
	// mockAccountUserID is the account whose margin model the mock dry run changes
	mockAccountUserID = 3
	// mockAccountSubaccountID is the subaccount the mock subaccount requests act on, with mockSubaccountName and
	// mockSubaccountEmail
	mockAccountSubaccountID = 7
	mockSubaccountName      = "new_user_1_1"
	mockSubaccountEmail     = "user_1_1@email.com"
	// mockMemberID is the Direct Access member the mock member requests act on, which may trade on
	// mockMemberAccountID
	mockMemberID        = 195
	mockMemberName      = "Member1"
	mockMemberAccountID = 85867
	// mockAnnouncementID is the announcement the mock request marks read
	mockAnnouncementID = 1550058362418
	// mockAnnouncementsStartTime and mockAnnouncementsCount select the announcement the announcements request returns,
	// which is recorded live and still returned live
	mockAnnouncementsStartTime = 1791800000000
	mockAnnouncementsCount     = 1
	// mockAccessLogCount is the number of access log entries the access log requests ask for
	mockAccessLogCount = 3
	// mockPositionInstrument is the instrument of the position requests and simulated positions
	mockPositionInstrument = "BTC-PERPETUAL"
	// mockTransactionLogStartTime and mockTransactionLogEndTime, in Unix milliseconds, bound the mock transaction log
	// request, which asks for mockTransactionLogCount entries
	mockTransactionLogStartTime = 1613657734000
	mockTransactionLogEndTime   = 1613660407000
	mockTransactionLogCount     = 5
	// mockEmailLanguage is the language the mock request sets
	mockEmailLanguage = "en"
)

// testAPIKeyScopes returns the maximum scope the mock API key requests set
func testAPIKeyScopes() APIKeyScopes {
	return APIKeyScopes{"account:read_write", "wallet:read_write", "block_trade:read", "trade:read_write"}
}

// testCreateAPIKeyRequest returns the mock request creating an asymmetric API key
func testCreateAPIKeyRequest() *CreateAPIKeyRequest {
	return &CreateAPIKeyRequest{
		MaxScope:  APIKeyScopes{"account:read", "trade:read", "block_trade:read_write", "wallet:none"},
		Name:      mockCreatedAPIKeyName,
		PublicKey: mockCreatedAPIKeyPublicKey,
	}
}

// testSetMemberRequest returns the mock request editing a Direct Access member
func testSetMemberRequest() *SetMemberRequest {
	active := true
	return &SetMemberRequest{ID: mockMemberID, Name: mockMemberName, IsActive: &active, Accounts: []uint64{mockMemberAccountID}}
}

// testSetSelfTradingConfigRequest returns the mock request configuring self trading prevention
func testSetSelfTradingConfigRequest() *SetSelfTradingConfigRequest {
	prevention := true
	return &SetSelfTradingConfigRequest{Mode: SelfTradingModeCancelMaker, ExtendedToSubaccounts: true, BlockRFQSelfMatchPrevention: &prevention}
}

// testSimulatePortfolioRequest returns the request simulating a perpetual position added to the portfolio
func testSimulatePortfolioRequest() *SimulatePortfolioRequest {
	addPositions := true
	return &SimulatePortfolioRequest{Currency: currency.BTC, AddPositions: &addPositions, SimulatedPositions: map[string]float64{mockPositionInstrument: 1}}
}

// liveTestAPIKeyRequest returns the request creating the API keys live tests act on, with the narrowest scope
func liveTestAPIKeyRequest() *CreateAPIKeyRequest {
	return &CreateAPIKeyRequest{MaxScope: APIKeyScopes{"account:read"}, Name: "gct_test"}
}

// liveTestAPIKey creates an API key for a live test to act on, and removes it once the test ends
func liveTestAPIKey(t *testing.T) *APIKeyResponse {
	t.Helper()
	key, err := e.CreateAPIKey(t.Context(), liveTestAPIKeyRequest())
	skipLiveIfSecurityKeyChallenged(t, err)
	require.NoError(t, err, "CreateAPIKey must create an API key to test with")
	t.Cleanup(func() {
		assert.NoError(t, e.RemoveAPIKey(context.WithoutCancel(t.Context()), key.ID), "RemoveAPIKey should remove the test's API key")
	})
	return key
}

// testAPIKeyID returns the mock API key or, live, an API key created for the test
func testAPIKeyID(t *testing.T) uint64 {
	t.Helper()
	if mockTests {
		return mockAPIKeyID
	}
	return liveTestAPIKey(t).ID
}

// skipLiveIfSecurityKeysEnabled skips a live case creating a subaccount when Deribit would ask for a security key to
// remove it, which the case's cleanup cannot give: when the account has security keys enabled, or when Deribit
// challenges listing the API keys, which it marks TFA required like removing a subaccount
func skipLiveIfSecurityKeysEnabled(t *testing.T) {
	t.Helper()
	summary, err := e.GetAccountSummary(t.Context(), &GetAccountSummaryRequest{Currency: currency.BTC, Extended: true})
	require.NoError(t, err, "GetAccountSummary must not error")
	if summary.SecurityKeysEnabled {
		t.Skip("removing a subaccount needs a security key on this account")
	}
	_, err = e.ListAPIKeys(t.Context())
	skipLiveIfSecurityKeyChallenged(t, err)
	requireAnsweredOnMerits(t, err, "ListAPIKeys")
}

// liveTestSubaccount returns a subaccount of the live account, skipping the test when it has none
func liveTestSubaccount(t *testing.T) *SubaccountResponse {
	t.Helper()
	accounts, err := e.GetSubaccounts(t.Context(), false)
	require.NoError(t, err, "GetSubaccounts must not error")
	for i := range accounts {
		if accounts[i].Type == "subaccount" {
			return &accounts[i]
		}
	}
	t.Skip("the live account has no subaccount to test with")
	return nil
}

// testChangeAPIKeyNameRequest returns the mock rename or, live, a rename of an API key created for the test
func testChangeAPIKeyNameRequest(t *testing.T) *ChangeAPIKeyNameRequest {
	t.Helper()
	if mockTests {
		return &ChangeAPIKeyNameRequest{ID: mockAPIKeyID, Name: mockAPIKeyName}
	}
	return &ChangeAPIKeyNameRequest{ID: liveTestAPIKey(t).ID, Name: "gct_renamed"}
}

// testChangeMarginModelRequest returns the mock dry run or, live, a dry run of the account's margin model change,
// which changes nothing
func testChangeMarginModelRequest() *ChangeMarginModelRequest {
	if mockTests {
		return &ChangeMarginModelRequest{UserID: mockAccountUserID, MarginModel: MarginModelCrossPortfolio, DryRun: true}
	}
	return &ChangeMarginModelRequest{MarginModel: MarginModelCrossStandard, DryRun: true}
}

// testChangeScopeInAPIKeyRequest returns the mock scope change or, live, a scope change of an API key created for the
// test
func testChangeScopeInAPIKeyRequest(t *testing.T) *ChangeScopeInAPIKeyRequest {
	t.Helper()
	if mockTests {
		return &ChangeScopeInAPIKeyRequest{ID: mockAPIKeyID, MaxScope: testAPIKeyScopes()}
	}
	return &ChangeScopeInAPIKeyRequest{ID: liveTestAPIKey(t).ID, MaxScope: APIKeyScopes{"account:read", "trade:read"}}
}

// testChangeSubaccountNameRequest returns the mock rename or, live, a rename of a subaccount to its own name, which
// changes nothing and leaves concurrent tests unaffected
func testChangeSubaccountNameRequest(t *testing.T) *ChangeSubaccountNameRequest {
	t.Helper()
	if mockTests {
		return &ChangeSubaccountNameRequest{SubaccountID: mockAccountSubaccountID, Name: mockSubaccountName}
	}
	subaccount := liveTestSubaccount(t)
	return &ChangeSubaccountNameRequest{SubaccountID: subaccount.ID, Name: subaccount.Username}
}

// testEditAPIKeyRequest returns the mock edit or, live, an edit of an API key created for the test
func testEditAPIKeyRequest(t *testing.T) *EditAPIKeyRequest {
	t.Helper()
	if mockTests {
		return &EditAPIKeyRequest{ID: mockAPIKeyID, MaxScope: testAPIKeyScopes(), Name: mockEditedAPIKeyName}
	}
	return &EditAPIKeyRequest{ID: liveTestAPIKey(t).ID, MaxScope: APIKeyScopes{"account:read"}, Name: "gct_edited"}
}

// testTransactionLogRequest returns the mock transaction log request or, live, one for the past week
func testTransactionLogRequest() *GetTransactionLogRequest {
	if mockTests {
		return &GetTransactionLogRequest{
			Currency:  currency.BTC,
			StartTime: time.UnixMilli(mockTransactionLogStartTime),
			EndTime:   time.UnixMilli(mockTransactionLogEndTime),
			Count:     mockTransactionLogCount,
		}
	}
	return &GetTransactionLogRequest{Currency: currency.BTC, StartTime: time.Now().Add(-7 * 24 * time.Hour), EndTime: time.Now(), Count: mockTransactionLogCount}
}

// testEmailLanguage returns the mock language or, live, the account's language, which setting changes nothing
func testEmailLanguage(t *testing.T) string {
	t.Helper()
	if mockTests {
		return mockEmailLanguage
	}
	return liveEmailLanguage(t)
}

// liveEmailLanguage returns the account's language, which setting changes nothing
func liveEmailLanguage(t *testing.T) string {
	t.Helper()
	language, err := e.GetEmailLanguage(t.Context())
	require.NoError(t, err, "GetEmailLanguage must not error")
	return language
}

// testSetMemberRequestFor returns the mock member edit or, live, an edit of a member to its own settings, which
// changes nothing, skipping the test without Direct Access or a member
func testSetMemberRequestFor(t *testing.T) *SetMemberRequest {
	t.Helper()
	if mockTests {
		return testSetMemberRequest()
	}
	return liveSetMemberRequest(t)
}

// liveSetMemberRequest returns an edit of a member to its own settings, which changes nothing, skipping the test
// without Direct Access or a member
func liveSetMemberRequest(t *testing.T) *SetMemberRequest {
	t.Helper()
	members, err := e.GetMembers(t.Context())
	require.NoError(t, err, "GetMembers must not error")
	if !members.IsDirectAccessAllowed || len(members.Members) == 0 {
		t.Skip("the live account has no Direct Access member to test with")
	}
	member := members.Members[0]
	return &SetMemberRequest{ID: member.ID, Name: member.Name, IsActive: &member.IsActive, Accounts: member.Accounts}
}

// testSetSelfTradingConfigRequestFor returns the mock configuration or, live, the account's configuration, which
// setting changes nothing
func testSetSelfTradingConfigRequestFor(t *testing.T) *SetSelfTradingConfigRequest {
	t.Helper()
	if mockTests {
		return testSetSelfTradingConfigRequest()
	}
	return liveSetSelfTradingConfigRequest(t)
}

// liveSetSelfTradingConfigRequest returns the account's self trading configuration, which setting changes nothing
func liveSetSelfTradingConfigRequest(t *testing.T) *SetSelfTradingConfigRequest {
	t.Helper()
	summary, err := e.GetAccountSummary(t.Context(), &GetAccountSummaryRequest{Currency: currency.BTC, Extended: true})
	require.NoError(t, err, "GetAccountSummary must not error")
	return &SetSelfTradingConfigRequest{
		Mode:                        summary.SelfTradingRejectMode,
		ExtendedToSubaccounts:       summary.SelfTradingExtendedToSubaccounts.Bool(),
		BlockRFQSelfMatchPrevention: &summary.BlockRFQSelfMatchPrevention,
	}
}

// testToggleSubaccountLoginRequest returns the mock request or, live, a request setting a subaccount's login to its
// current state, which changes nothing
func testToggleSubaccountLoginRequest(t *testing.T) *ToggleSubaccountLoginRequest {
	t.Helper()
	if mockTests {
		return &ToggleSubaccountLoginRequest{SubaccountID: mockAccountSubaccountID, State: SubaccountLoginEnable}
	}
	subaccount := liveTestSubaccount(t)
	state := SubaccountLoginDisable
	if subaccount.LoginEnabled {
		state = SubaccountLoginEnable
	}
	return &ToggleSubaccountLoginRequest{SubaccountID: subaccount.ID, State: state}
}

// testAPIKey returns the documented API key the mock API key requests return; the mock recording blanks its name
func testAPIKey() *APIKeyResponse {
	return &APIKeyResponse{
		ID:           mockAPIKeyID,
		Timestamp:    types.Time(time.UnixMilli(1560242482758)),
		ClientID:     "1sXMQBhM",
		ClientSecret: "B6RsF9rrLY5ezEGBQkyLlV-UC7whyPJ34BMA-kKYpes",
		MaxScope:     APIKeyScopes{"account:read_write", "block_trade:read", "trade:read_write", "wallet:read_write"},
		Enabled:      true,
	}
}

// testMarginModelChanges returns the documented margin model changes the mock dry run returns
func testMarginModelChanges() []MarginModelChangeResponse {
	return []MarginModelChangeResponse{
		{Currency: currency.NewCode("eth")},
		{
			Currency: currency.NewCode("btc"),
			OldState: MarginModelState{MaintenanceMarginRate: 0.02862727, InitialMarginRate: 0.45407615, AvailableBalance: 0.553590509},
			NewState: MarginModelState{MaintenanceMarginRate: 0.02710204, InitialMarginRate: 0.03252245, AvailableBalance: 0.98106428},
		},
	}
}

// testCreatedSubaccount returns the documented subaccount the mock creation returns; the mock recording blanks its
// username
func testCreatedSubaccount() *SubaccountResponse {
	return &SubaccountResponse{
		ID:         13,
		Type:       "subaccount",
		SystemName: "user_1_4",
		Email:      "user_AAA@email.com",
		Portfolio: map[string]SubaccountPortfolio{
			"btc": {Currency: currency.NewCode("btc")},
			"eth": {Currency: currency.NewCode("eth")},
		},
	}
}

// testMembers returns the documented members the mock member requests return; the mock recording blanks their names
func testMembers() *MembersResponse {
	return &MembersResponse{
		Members: []Member{{
			ID:                        mockMemberID,
			MainUserID:                57874,
			IsActive:                  true,
			Accounts:                  []uint64{mockMemberAccountID},
			LastModificationTimestamp: types.Time(time.UnixMilli(1690000000000)),
		}},
		IsDirectAccessAllowed: true,
	}
}

// testAccessLog returns the documented access log page the mock request returns
func testAccessLog() *AccessLogResponse {
	return &AccessLogResponse{
		RecordsTotal: 34,
		Entries: []AccessLogEntry{
			{ID: 45, Timestamp: types.Time(time.UnixMilli(1575876682576)), IP: "127.0.0.1", Country: "Local Country", City: "Local Town", Result: "success"},
			{ID: 44, Timestamp: types.Time(time.UnixMilli(1575876459309)), IP: "127.0.0.1", Country: "Local Country", City: "Local Town", Result: "success"},
			{ID: 43, Timestamp: types.Time(time.UnixMilli(1575546252774)), IP: "127.0.0.1", Country: "Local Country", City: "Local Town", Result: "disabled_tfa"},
		},
	}
}

// testAccountLimits returns the documented rate limits every mock account summary returns
func testAccountLimits() AccountLimits {
	return AccountLimits{
		NonMatchingEngine: AccountRateLimit{Rate: 1000, Burst: 1500},
		MatchingEngine: MatchingEngineLimits{
			Spot:      AccountRateLimit{Rate: 200, Burst: 250},
			CancelAll: AccountRateLimit{Rate: 200, Burst: 250},
			MatchingEngineTradingLimits: MatchingEngineTradingLimits{
				Trading:              map[string]AccountRateLimit{"total": {Rate: 200, Burst: 250}},
				MaximumQuotes:        AccountRateLimit{Rate: 500, Burst: 500},
				MaximumMassQuotes:    AccountRateLimit{Rate: 10, Burst: 10},
				GuaranteedMassQuotes: AccountRateLimit{Rate: 2, Burst: 2},
			},
		},
	}
}

// testAccountDetails returns the documented account details the mock extended summaries return; the mock recording
// blanks the username
func testAccountDetails() AccountDetails {
	return AccountDetails{
		ID:                          10,
		Type:                        "main",
		SystemName:                  "user",
		Email:                       "user@example.com",
		CreationTimestamp:           types.Time(time.UnixMilli(1687352432143)),
		SelfTradingRejectMode:       SelfTradingModeCancelMaker,
		BlockRFQSelfMatchPrevention: true,
	}
}

// testBTCAccountSummary returns the documented BTC summary the mock account summary request returns
func testBTCAccountSummary() AccountSummary {
	return AccountSummary{
		Currency:                           currency.BTC,
		Balance:                            302.60065765,
		Equity:                             302.61869214,
		MarginBalance:                      302.62729214,
		AvailableFunds:                     301.38059622,
		AvailableWithdrawalFunds:           301.35396172,
		InitialMargin:                      1.24669592,
		MaintenanceMargin:                  0.8857841,
		ProjectedInitialMargin:             1.01529592,
		ProjectedMaintenanceMargin:         0.7543841,
		TotalProfitLoss:                    -0.33084225,
		SessionRealisedProfitLoss:          -0.03258105,
		SessionUnrealisedProfitLoss:        0.05271555,
		FuturesProfitLoss:                  -0.32434225,
		FuturesSessionRealisedProfitLoss:   -0.03258105,
		FuturesSessionUnrealisedProfitLoss: 0.05921555,
		OptionsProfitLoss:                  -0.0065,
		OptionsSessionUnrealisedProfitLoss: -0.0065,
		OptionsValue:                       -0.0086,
		OptionsDelta:                       -1.01962,
		OptionsGamma:                       0.00001,
		OptionsTheta:                       15.97071,
		OptionsVega:                        0.0858,
		OptionsGammaByIndex:                map[string]float64{"btc_usd": 0.00001},
		OptionsThetaByIndex:                map[string]float64{"btc_usd": 15.97071},
		OptionsVegaByIndex:                 map[string]float64{"btc_usd": 0.0858},
		DeltaTotal:                         31.602958,
		ProjectedDeltaTotal:                32.613978,
		DeltaTotalByIndex:                  map[string]float64{"btc_usd": 31.594357699},
		MarginModel:                        MarginModelSegregatedStandard,
		Limits:                             testAccountLimits(),
		Fees: map[string]map[string]AccountFee{"btc_usd": {
			"future":    {Default: AccountFeeRates{Type: "fixed", Maker: -0.0001, Taker: 0.00035000000000000005}, BlockTrade: 0.3},
			"option":    {Default: AccountFeeRates{Type: "relative", Maker: 0.625, Taker: 0.625}, BlockTrade: 0.625},
			"perpetual": {Default: AccountFeeRates{Type: "fixed", Maker: -0.0001, Taker: 0.00035000000000000005}, BlockTrade: 0.3},
		}},
	}
}

// testAccountSummaries returns the documented summaries the mock account summaries request returns; its BTC summary
// leaves out the options' theta map
func testAccountSummaries() *AccountSummariesResponse {
	btc := testBTCAccountSummary()
	btc.OptionsThetaByIndex = nil
	return &AccountSummariesResponse{
		AccountDetails: testAccountDetails(),
		Summaries: []AccountSummary{
			btc,
			{
				Currency:                 currency.ETH,
				Balance:                  100,
				Equity:                   100,
				MarginBalance:            100,
				AvailableFunds:           99.999598,
				AvailableWithdrawalFunds: 99.999597,
				SpotReserve:              0.0002,
				InitialMargin:            0.000402,
				ProjectedInitialMargin:   0.0002,
				OptionsGammaByIndex:      map[string]float64{},
				OptionsThetaByIndex:      map[string]float64{},
				OptionsVegaByIndex:       map[string]float64{},
				DeltaTotalByIndex:        map[string]float64{"eth_usd": 0},
				MarginModel:              MarginModelSegregatedStandard,
				Limits:                   testAccountLimits(),
				Fees: map[string]map[string]AccountFee{"eth_usd": {
					"future":    {Default: AccountFeeRates{Type: "fixed", Maker: -0.00005, Taker: 0.00025}, BlockTrade: 0.2},
					"option":    {Default: AccountFeeRates{Type: "relative", Maker: 0.5, Taker: 0.5}, BlockTrade: 0.5},
					"perpetual": {Default: AccountFeeRates{Type: "fixed", Maker: -0.00005, Taker: 0.00025}, BlockTrade: 0.2},
				}},
			},
		},
	}
}

// testAffiliateProgramInfo returns the documented affiliate program information the mock request returns
func testAffiliateProgramInfo() *AffiliateProgramInfoResponse {
	return &AffiliateProgramInfoResponse{
		IsEnabled:          true,
		NumberOfAffiliates: 1,
		Link:               "https://www.deribit.com/reg-xxx.zxyq",
		Received:           AffiliateProgramPayouts{BTC: 0.000001, ETH: 0.00004},
	}
}

// testNewAnnouncements returns the documented announcements the mock unread announcements request returns
func testNewAnnouncements() []AnnouncementResponse {
	return []AnnouncementResponse{{
		ID:                   mockAnnouncementID,
		Title:                "Example announcement",
		Body:                 "Lorem ipsum dolor sit amet, consectetur adipiscing elit.",
		PublicationTimestamp: types.Time(time.UnixMilli(1550058362418)),
	}}
}

// testPosition returns the documented position the mock position request returns
func testPosition() *PositionResponse {
	return &PositionResponse{
		InstrumentName:   mockPositionInstrument,
		Kind:             KindFuture,
		UserID:           1234,
		Direction:        DirectionBuy,
		MarkPrice:        3556.62,
		IndexPrice:       3555.86,
		SettlementPrice:  3555.44,
		OpenOrdersMargin: 0.000165889,
		Leverage:         100,
		InterestValue:    1.7362511643080387,
	}
}

// testPositions returns the documented positions the mock positions request returns
func testPositions() []PositionResponse {
	return []PositionResponse{{
		InstrumentName:     mockPositionInstrument,
		Kind:               KindFuture,
		UserID:             1234,
		Direction:          DirectionBuy,
		Size:               50,
		SizeCurrency:       0.006687487,
		AveragePrice:       7440.18,
		MarkPrice:          7476.65,
		IndexPrice:         7466.79,
		SettlementPrice:    7476.65,
		Delta:              0.006687487,
		InitialMargin:      0.000197283,
		MaintenanceMargin:  0.000143783,
		OpenOrdersMargin:   0.000197288,
		Leverage:           35.639422,
		TotalProfitLoss:    0.000032781,
		RealisedProfitLoss: -0.000000009,
		RealisedFunding:    -0.00000001,
		InterestValue:      1.7362511643080387,
	}}
}

// testSubaccounts returns the documented accounts the mock subaccounts request returns; the mock recording blanks
// their usernames
func testSubaccounts() []SubaccountResponse {
	return []SubaccountResponse{
		{
			ID:                      2,
			Type:                    "main",
			SystemName:              "user_1",
			Email:                   "user_AAA@email.com",
			LoginEnabled:            true,
			IsPassword:              true,
			SecurityKeysAssignments: []string{},
			MarginModel:             MarginModelSegregatedStandard,
			Portfolio: map[string]SubaccountPortfolio{
				"btc": {
					Currency:                 currency.NewCode("btc"),
					Balance:                  5.000593987,
					Equity:                   5.000571846,
					MarginBalance:            5.000571846,
					InitialMargin:            0.000158771,
					MaintenanceMargin:        0.000115715,
					AvailableFunds:           5.000413075,
					AvailableWithdrawalFunds: 5.000413075,
				},
				"eth": {
					Currency:                 currency.NewCode("eth"),
					Balance:                  5,
					Equity:                   5,
					MarginBalance:            5,
					AvailableFunds:           5,
					AvailableWithdrawalFunds: 5,
				},
			},
		},
		{
			ID:                      mockAccountSubaccountID,
			Type:                    "subaccount",
			SystemName:              "user_1_1",
			Email:                   "user_AAA@gmail.com",
			IsPassword:              true,
			SecurityKeysAssignments: []string{},
			MarginModel:             MarginModelCrossPortfolio,
			Portfolio: map[string]SubaccountPortfolio{
				"btc": {Currency: currency.NewCode("btc")},
				"eth": {Currency: currency.NewCode("eth")},
			},
		},
	}
}

// testSubaccountsDetails returns the documented accounts' positions the mock subaccounts details request returns, with
// the documented open order the recording added
func testSubaccountsDetails() []SubaccountDetailsResponse {
	return []SubaccountDetailsResponse{
		{
			UserID: 3,
			Positions: []PositionResponse{{
				InstrumentName:     mockPositionInstrument,
				Kind:               KindFuture,
				Direction:          DirectionBuy,
				Size:               200,
				SizeCurrency:       0.004152776,
				AveragePrice:       49571.3,
				MarkPrice:          48160.55,
				IndexPrice:         47897.12,
				SettlementPrice:    48150.36,
				Delta:              0.004152776,
				InitialMargin:      0.000122508,
				MaintenanceMargin:  0.000089286,
				Leverage:           34,
				TotalProfitLoss:    -0.000118183,
				FloatingProfitLoss: -0.00003451,
				RealisedProfitLoss: -0.000000879,
				RealisedFunding:    -0.00000088,
			}},
			OpenOrders: []OrderResponse{{
				OrderID:             "146062",
				OrderState:          "open",
				OrderType:           "limit",
				TimeInForce:         "good_til_cancelled",
				InstrumentName:      "BTC-15FEB19-3250-P",
				CreationTimestamp:   types.Time(time.UnixMilli(1550050597036)),
				LastUpdateTimestamp: types.Time(time.UnixMilli(1550050597036)),
				Direction:           DirectionBuy,
				Price:               OrderPrice{Value: 0.0028},
				Label:               "fooBar",
				API:                 true,
				Amount:              10,
			}},
		},
		{
			UserID: 10,
			Positions: []PositionResponse{{
				InstrumentName:     "BTC-3SEP21",
				Kind:               KindFuture,
				Direction:          DirectionSell,
				Size:               -60,
				SizeCurrency:       -0.001308984,
				AveragePrice:       47182.76,
				MarkPrice:          45837.07,
				IndexPrice:         47897.12,
				SettlementPrice:    47886.98,
				Delta:              -0.001308984,
				InitialMargin:      0.000038615,
				MaintenanceMargin:  0.000028143,
				Leverage:           34,
				TotalProfitLoss:    0.000037333,
				FloatingProfitLoss: 0.000037333,
			}},
		},
	}
}

// testTransactionLog returns the documented transaction log page the mock request returns, trimmed to five entries;
// the mock recording blanks the usernames
func testTransactionLog() *TransactionLogResponse {
	return &TransactionLogResponse{
		Logs: []TransactionLogEntry{
			{
				ID:                        61313,
				UserSequence:              6010,
				UserID:                    7,
				Currency:                  currency.BTC,
				Timestamp:                 types.Time(time.UnixMilli(1613659900000)),
				Type:                      "LSP transfer",
				Role:                      "source",
				Cashflow:                  -2.4,
				Change:                    -2.4,
				Balance:                   2998.82270418,
				Equity:                    2998.5275869,
				InstrumentName:            mockPositionInstrument,
				Side:                      DirectionSell,
				Amount:                    5000,
				Price:                     63481.75,
				PriceCurrency:             currency.USD,
				SessionRealisedProfitLoss: -12.4,
				InterestProfitLoss:        0.00000512,
				TotalInterestProfitLoss:   0.00000512,
			},
			{
				ID:           61312,
				UserSequence: 6009,
				UserID:       7,
				Currency:     currency.BTC,
				Timestamp:    types.Time(time.UnixMilli(1613659830333)),
				Type:         "transfer",
				Info:         map[string]any{"other_user": "Subaccount", "other_user_id": float64(27), "transfer_type": "subaccount"},
				Cashflow:     -2.5,
				Change:       -2.5,
				Balance:      3001.22270418,
				Equity:       3000.9275869,
				Side:         "-",
			},
			{
				ID:                          61311,
				UserSequence:                6008,
				UserID:                      7,
				Currency:                    currency.BTC,
				Timestamp:                   types.Time(time.UnixMilli(1613659544153)),
				Type:                        "settlement",
				Info:                        map[string]any{"floating_pl": 0.00220172, "settlement_price": float64(51807)},
				Cashflow:                    0.00215706,
				Change:                      0.00215706,
				Balance:                     3003.72270418,
				Equity:                      3003.42821428,
				InstrumentName:              mockPositionInstrument,
				Side:                        "long",
				Amount:                      1520,
				Price:                       51807.07,
				PriceCurrency:               currency.USD,
				Position:                    1520,
				SessionRealisedProfitLoss:   -0.00004467,
				SessionUnrealisedProfitLoss: 0.00220172,
				InterestProfitLoss:          0.00000993,
				TotalInterestProfitLoss:     0.00001243,
			},
			{
				ID:           61291,
				UserSequence: 6007,
				UserID:       7,
				Currency:     currency.BTC,
				Timestamp:    types.Time(time.UnixMilli(1613657828414)),
				Type:         "deposit",
				Info: map[string]any{
					"addr":         "2N8prMvpZHr8aYqodX3S4yhz5wMxjY8La3p",
					"deposit_type": "wallet",
					"transaction":  "de6eba075855f32c9510f338d3ca0900376cedcb9f7b142caccfbdc292d3237e",
				},
				Cashflow: 0.65,
				Change:   0.65,
				Balance:  3003.72054712,
				Equity:   3003.4876111,
				Side:     "-",
			},
			{
				ID:             61289,
				UserSequence:   6006,
				UserID:         7,
				Currency:       currency.BTC,
				Timestamp:      types.Time(time.UnixMilli(1613657734620)),
				Type:           "trade",
				Info:           "Source: api",
				Cashflow:       -0.10759,
				Change:         -0.10759,
				Balance:        3003.07054712,
				Equity:         3002.83270455,
				InstrumentName: "BTC-19FEB21-49200-C",
				Side:           "open buy",
				Amount:         0.7,
				Price:          0.1537,
				PriceCurrency:  currency.BTC,
				Position:       0.7,
				MarkPrice:      0.04884653215049635,
				TradeID:        "28349",
				OrderID:        "67546",
				UserRole:       "maker",
				IP:             "11.222.33.44",
			},
		},
		Continuation: 61282,
	}
}

// testUserLocks returns the documented locks the mock request returns
func testUserLocks() []UserLockResponse {
	return []UserLockResponse{
		{Currency: currency.BTC, Locked: true, Message: "locked in one currency"},
		{Currency: currency.ETH},
		{Currency: currency.USDC},
		{Currency: currency.SOL},
	}
}

// testAPIKeys returns the documented API keys the mock list returns; the mock recording blanks their names
func testAPIKeys() []APIKeyResponse {
	return []APIKeyResponse{
		{
			ID:              1,
			Timestamp:       types.Time(time.UnixMilli(1560236001108)),
			ClientID:        "TiA4AyLPq3",
			ClientSecret:    "SjM57m1T2CfXZ4vZ76X1APjqRlJdtzHI8IwVXoQnfoM",
			MaxScope:        APIKeyScopes{"account:read", "block_trade:read", "trade:read_write", "wallet:read"},
			EnabledFeatures: []string{},
		},
		{
			ID:              2,
			Timestamp:       types.Time(time.UnixMilli(1560236287708)),
			ClientID:        "aD-KFx-H",
			ClientSecret:    "mwNOvbUVyQczytQ5IVM8CbzmgqNJ81WvLKfu6MXcJPs",
			MaxScope:        APIKeyScopes{"account:read_write", "block_trade:read_write", "trade:read_write", "wallet:read_write"},
			Enabled:         true,
			Default:         true,
			EnabledFeatures: []string{},
		},
	}
}

// testCustodyAccounts returns the documented custody accounts the mock request returns; the mock recording blanks
// their names
func testCustodyAccounts() []CustodyAccountResponse {
	return []CustodyAccountResponse{{
		Currency:                 currency.BTC,
		ClientID:                 "4KVcFrrzmXBR",
		ExternalID:               "24f97d44-1d72-4641-8527-811268a0bdd3",
		Balance:                  0.5,
		PendingWithdrawalBalance: 0.1,
	}}
}

// testPMESimulation returns the documented portfolio margin simulation the mock request returns
func testPMESimulation() *PMESimulateResponse {
	return &PMESimulateResponse{
		ModelParameters: PMEModelParameters{
			CurrencyPairs: map[string]PMECurrencyPairParameters{"btc_usd": {
				PriceRange:                        0.16,
				ExtendedTableFactor:               1,
				VolatilityRangeUp:                 0.5,
				VolatilityRangeDown:               0.25,
				MinimumVolatilityForShockUp:       0.5,
				ShortTermVegaPower:                0.3,
				LongTermVegaPower:                 0.13,
				MarginIncrement:                   0.00005,
				DeltaTotalLiquidityShockThreshold: 20000000,
				MaximumDeltaShock:                 0.1,
			}},
			Currencies: map[string]PMECurrencyParameters{
				"btc": {AnnualisedMoveRisk: 0.075, MinimumAnnualisedMove: 0.01, ExtendedDampener: 100000, EquitySideImpact: "both"},
				"usd": {AnnualisedMoveRisk: 0.1, MinimumAnnualisedMove: 0.01, ExtendedDampener: 25000, EquitySideImpact: "none"},
			},
			General: PMEGeneralParameters{
				MaintenanceMarginFactor:  0.8,
				BucketsCount:             4,
				VolatilityScenariosCount: 3,
				Timestamp:                types.Time(time.UnixMilli(1718619740501)),
			},
		},
		AggregatedRiskVectors: map[string]PMERiskVectors{"btc_btc": {
			Standard: []float64{-0.05968587238095239, -0.05968587238095239, -0.05968587238095239, -0.04272965863636364, -0.04272965863636364, -0.04272965863636364, -0.02724789826086957, -0.02724789826086957, -0.02724789826086957, -0.013056284583333334, -0.013056284583333334, -0.013056284583333334, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
			Extended: []float64{0, 0, 0, 0, 0, 0, 0, 0},
		}},
		InitialRiskVectors: map[string]PMERiskVectors{
			"BTC-28JUN24": {
				Standard: []float64{0.0002261969523809524, 0.0002261969523809524, 0.0002261969523809524, 0.00016193645454545456, 0.00016193645454545456, 0.00016193645454545456, 0.00010326382608695652, 0.00010326382608695652, 0.00010326382608695652, 4.948058333333334e-05, 4.948058333333334e-05, 4.948058333333334e-05, 0, 0, 0, -4.567438461538462e-05, -4.567438461538462e-05, -4.567438461538462e-05, -8.796548148148148e-05, -8.796548148148148e-05, -8.796548148148148e-05, -0.0001272357857142857, -0.0001272357857142857, -0.0001272357857142857, -0.00016379779310344832, -0.00016379779310344832, -0.00016379779310344832},
				Extended: []float64{0.0002261969523809524, 0.0002261969523809524, -0.0001637977931034483, -0.0001637977931034483, -0.0001637977931034483, -0.0001637977931034483, -0.0001637977931034483, -0.0001637977931034483},
			},
			mockPositionInstrument: {
				Standard: []float64{-0.05991206933333334, -0.05991206933333334, -0.05991206933333334, -0.04289159509090909, -0.04289159509090909, -0.04289159509090909, -0.027351162086956524, -0.027351162086956524, -0.027351162086956524, -0.013105765166666668, -0.013105765166666668, -0.013105765166666668, 0, 0, 0, 0.012097629384615385, 0.012097629384615385, 0.012097629384615385, 0.023299138074074074, 0.023299138074074074, 0.023299138074074074, 0.033700538999999995, 0.033700538999999995, 0.033700538999999995, 0.043384601931034494, 0.043384601931034494, 0.043384601931034494},
				Extended: []float64{-0.05991206933333334, -0.05991206933333334, 0.04338460193103449, 0.04338460193103449, 0.04338460193103449, 0.04338460193103449, 0.04338460193103449, 0.04338460193103449},
			},
		},
		Margins: map[string]PMEMargins{"btc": {
			InitialMargin:     0.122861343,
			MaintenanceMargin: 0.050274504784,
			InitialMarginDetails: PMEInitialMarginDetails{
				RiskMatrixMargin: 0.06284313098,
				RiskMatrixMarginDetails: PMERiskMatrixMarginDetails{
					WorstCaseLoss:   0.05968587238095239,
					WorstCaseBucket: PMEWorstCaseBucket{Source: "standard", Index: 1, Bucket: 1, Side: "left"},
					RollShock:       0.00315725898,
				},
				MarketMakerProtectionMargin: 0.06,
				OpenOrdersMargin:            0.000018212,
			},
		}},
		Portfolio: PMEPortfolio{
			Currencies: map[string]float64{},
			Positions:  map[string]float64{"BTC-28JUN24": -0.001187534, mockPositionInstrument: 0.314538364},
		},
		IndexPrices: map[string]float64{"btc_usd": 65666.19},
		Tickers: map[string]PMETicker{
			"BTC-28JUN24":          {MarkPrice: 67371.75, IndexPrice: 65666.19},
			mockPositionInstrument: {MarkPrice: 65910.57, IndexPrice: 65666.19},
		},
	}
}

// testSimulatedPortfolio returns the documented portfolio simulation the mock request returns
func testSimulatedPortfolio() *SimulatePortfolioResponse {
	return &SimulatePortfolioResponse{
		Currency:                           currency.BTC,
		Balance:                            150076473.4995114,
		Equity:                             150075253.91354558,
		MarginBalance:                      153534213.79481918,
		AvailableFunds:                     115871741.76065847,
		AvailableWithdrawalFunds:           115871741.76065847,
		InitialMargin:                      37662472.03416069,
		MaintenanceMargin:                  30129215.84817124,
		ProjectedInitialMargin:             37662472.03416069,
		ProjectedMaintenanceMargin:         30129215.84817124,
		TotalProfitLoss:                    40419.10179263,
		SessionRealisedProfitLoss:          1.309136,
		SessionUnrealisedProfitLoss:        -339.16214185,
		FuturesProfitLoss:                  39497.54616685,
		FuturesSessionRealisedProfitLoss:   1.309136,
		FuturesSessionUnrealisedProfitLoss: -164.48253509,
		OptionsProfitLoss:                  921.55562578,
		OptionsSessionUnrealisedProfitLoss: -174.67960675,
		OptionsValue:                       -1056.41256672,
		OptionsDelta:                       2883.38481,
		OptionsGamma:                       -0.03907,
		OptionsTheta:                       142583.29246,
		OptionsVega:                        -39322.23046,
		OptionsGammaByIndex:                map[string]float64{"btc_usd": -0.03907},
		OptionsThetaByIndex:                map[string]float64{"btc_usd": 142583.29246},
		OptionsVegaByIndex:                 map[string]float64{"btc_usd": -39322.23046},
		DeltaTotal:                         69080.932029,
		ProjectedDeltaTotal:                69080.932029,
		DeltaTotalByIndex:                  map[string]float64{"btc_usd": 68024.519462366},
		MarginModel:                        MarginModelCrossPortfolio,
		PortfolioMarginingEnabled:          true,
		CrossCollateralEnabled:             true,
		TotalEquityUSD:                     13075634611389.318,
		TotalInitialMarginUSD:              3139528603778.822,
		TotalMaintenanceMarginUSD:          2511559381417.215,
		TotalMarginBalanceUSD:              12798550648250.61,
		TotalDeltaTotalUSD:                 6157454218.3753195,
	}
}

// testAnnouncements returns the announcement the announcements request returned when recorded live
func testAnnouncements() []AnnouncementResponse {
	return []AnnouncementResponse{{
		ID:                   1791813857051,
		Title:                "🚨 New Equity & ETF Perpetuals. Coming to Deribit.",
		Body:                 `On Wednesday, October 14, 2026 at 10:00 AM UTC, Deribit will launch the following USDC-settled equity perpetuals: <br><br>CRWV • ORCL • SOXS • DELL • PLTR • SNXX<br><br>Contract details:<br>🔹 Settlement: USDC<br>🔹&nbsp;<a href="https://support.deribit.com/hc/en-us/articles/38325634622493-RWA-Perpetual" style="font-family: Arial; font-size: 16px;">Full specs </a><br><br><b style="font-family: Arial; font-size: 16px; font-weight: bold;">Deribit. Always Open.</b><div></div>`,
		Important:            true,
		PublicationTimestamp: types.Time(time.UnixMilli(1791713204677)),
	}}
}

// testAnnouncementsRequest returns the request selecting the recorded announcement
func testAnnouncementsRequest() *GetAnnouncementsRequest {
	return &GetAnnouncementsRequest{StartTime: time.UnixMilli(mockAnnouncementsStartTime), Count: mockAnnouncementsCount}
}

func TestChangeAPIKeyName(t *testing.T) {
	t.Parallel()
	_, err := e.ChangeAPIKeyName(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ChangeAPIKeyName must reject a nil request")
	_, err = e.ChangeAPIKeyName(t.Context(), &ChangeAPIKeyNameRequest{Name: mockAPIKeyName})
	require.ErrorIs(t, err, errAPIKeyIDRequired, "ChangeAPIKeyName must reject an empty API key ID")
	_, err = e.ChangeAPIKeyName(t.Context(), &ChangeAPIKeyNameRequest{ID: mockAPIKeyID})
	require.ErrorIs(t, err, errAPIKeyNameRequired, "ChangeAPIKeyName must reject an empty name")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := testChangeAPIKeyNameRequest(t)
		result, err := e.ChangeAPIKeyName(t.Context(), arg)
		require.NoError(t, err, "ChangeAPIKeyName must not error")
		assert.Equal(t, arg.Name, result.Name, "ChangeAPIKeyName should return the new name")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.ChangeAPIKeyName(t.Context(), testChangeAPIKeyNameRequest(t))
		require.NoError(t, err, "ChangeAPIKeyName must not error")
		assert.Equal(t, testAPIKey(), result, "ChangeAPIKeyName should decode every field")
	})

	arg := &ChangeAPIKeyNameRequest{ID: mockAPIKeyID, Name: mockAPIKeyName}
	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).ChangeAPIKeyName(t.Context(), arg)
	assert.ErrorIs(t, err, common.ErrNoResponse, "ChangeAPIKeyName should reject a null result")
	_, err = newUnavailableServerExchange(t).ChangeAPIKeyName(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "ChangeAPIKeyName should return the request failure")
}

func TestChangeMarginModel(t *testing.T) {
	t.Parallel()
	_, err := e.ChangeMarginModel(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ChangeMarginModel must reject a nil request")
	for _, model := range []string{"", "cross", "Cross_pm"} {
		t.Run("margin model "+subtestName(model), func(t *testing.T) {
			t.Parallel()
			_, err := e.ChangeMarginModel(t.Context(), &ChangeMarginModelRequest{MarginModel: model})
			assert.ErrorIsf(t, err, errInvalidMarginModel, "ChangeMarginModel should reject the undocumented margin model %q", model)
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.ChangeMarginModel(t.Context(), testChangeMarginModelRequest())
		require.NoError(t, err, "ChangeMarginModel must not error")
		assert.NotEmpty(t, result, "ChangeMarginModel should return the change's effect on each currency")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.ChangeMarginModel(t.Context(), testChangeMarginModelRequest())
		require.NoError(t, err, "ChangeMarginModel must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testMarginModelChanges(), result, "ChangeMarginModel should decode every field")
	})

	testSentRequests(t, (*Exchange).ChangeMarginModel, WebsocketAPI.ChangeMarginModel, "[]", []sentRequest[ChangeMarginModelRequest]{
		{"every parameter", &ChangeMarginModelRequest{UserID: 23, MarginModel: "cross_pm", DryRun: true}, `private/change_margin_model {"user_id":23,"margin_model":"cross_pm","dry_run":true}`},
		{"cross standard margin", &ChangeMarginModelRequest{MarginModel: "cross_sm"}, `private/change_margin_model {"margin_model":"cross_sm"}`},
		{"segregated portfolio margin", &ChangeMarginModelRequest{MarginModel: "segregated_pm"}, `private/change_margin_model {"margin_model":"segregated_pm"}`},
		{"segregated standard margin", &ChangeMarginModelRequest{MarginModel: "segregated_sm"}, `private/change_margin_model {"margin_model":"segregated_sm"}`},
	})

	_, err = newUnavailableServerExchange(t).ChangeMarginModel(t.Context(), testChangeMarginModelRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "ChangeMarginModel should return the request failure")
}

func TestChangeScopeInAPIKey(t *testing.T) {
	t.Parallel()
	_, err := e.ChangeScopeInAPIKey(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ChangeScopeInAPIKey must reject a nil request")
	_, err = e.ChangeScopeInAPIKey(t.Context(), &ChangeScopeInAPIKeyRequest{MaxScope: testAPIKeyScopes()})
	require.ErrorIs(t, err, errAPIKeyIDRequired, "ChangeScopeInAPIKey must reject an empty API key ID")
	_, err = e.ChangeScopeInAPIKey(t.Context(), &ChangeScopeInAPIKeyRequest{ID: mockAPIKeyID})
	require.ErrorIs(t, err, errAPIKeyMaxScopeRequired, "ChangeScopeInAPIKey must reject an empty scope")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := testChangeScopeInAPIKeyRequest(t)
		result, err := e.ChangeScopeInAPIKey(t.Context(), arg)
		skipLiveIfSecurityKeyChallenged(t, err)
		require.NoError(t, err, "ChangeScopeInAPIKey must not error")
		assert.ElementsMatch(t, arg.MaxScope, result.MaxScope, "ChangeScopeInAPIKey should return the new scope")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.ChangeScopeInAPIKey(t.Context(), testChangeScopeInAPIKeyRequest(t))
		require.NoError(t, err, "ChangeScopeInAPIKey must not error")
		assert.Equal(t, testAPIKey(), result, "ChangeScopeInAPIKey should decode every field")
	})

	arg := &ChangeScopeInAPIKeyRequest{ID: mockAPIKeyID, MaxScope: testAPIKeyScopes()}
	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).ChangeScopeInAPIKey(t.Context(), arg)
	assert.ErrorIs(t, err, common.ErrNoResponse, "ChangeScopeInAPIKey should reject a null result")
	_, err = newUnavailableServerExchange(t).ChangeScopeInAPIKey(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "ChangeScopeInAPIKey should return the request failure")
}

func TestChangeSubaccountName(t *testing.T) {
	t.Parallel()
	err := e.ChangeSubaccountName(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ChangeSubaccountName must reject a nil request")
	err = e.ChangeSubaccountName(t.Context(), &ChangeSubaccountNameRequest{Name: mockSubaccountName})
	require.ErrorIs(t, err, errSubaccountIDRequired, "ChangeSubaccountName must reject an empty subaccount ID")
	err = e.ChangeSubaccountName(t.Context(), &ChangeSubaccountNameRequest{SubaccountID: mockAccountSubaccountID})
	require.ErrorIs(t, err, errSubaccountNameRequired, "ChangeSubaccountName must reject an empty name")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := testChangeSubaccountNameRequest(t)
		require.NoError(t, e.ChangeSubaccountName(t.Context(), arg), "ChangeSubaccountName must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.ChangeSubaccountName(t.Context(), testChangeSubaccountNameRequest(t)), "ChangeSubaccountName must not error")
	})

	arg := &ChangeSubaccountNameRequest{SubaccountID: mockAccountSubaccountID, Name: mockSubaccountName}
	err = newUnavailableServerExchange(t).ChangeSubaccountName(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "ChangeSubaccountName should return the request failure")
}

func TestCreateAPIKey(t *testing.T) {
	t.Parallel()
	_, err := e.CreateAPIKey(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CreateAPIKey must reject a nil request")
	_, err = e.CreateAPIKey(t.Context(), &CreateAPIKeyRequest{Name: mockCreatedAPIKeyName})
	require.ErrorIs(t, err, errAPIKeyMaxScopeRequired, "CreateAPIKey must reject an empty scope")
	_, err = e.CreateAPIKey(t.Context(), &CreateAPIKeyRequest{MaxScope: testAPIKeyScopes(), EnabledFeatures: []string{"bogus"}})
	require.ErrorIs(t, err, errInvalidAPIKeyFeature, "CreateAPIKey must reject an undocumented feature")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		result, err := e.CreateAPIKey(t.Context(), liveTestAPIKeyRequest())
		skipLiveIfSecurityKeyChallenged(t, err)
		require.NoError(t, err, "CreateAPIKey must not error")
		assert.NotEmpty(t, result.ClientSecret, "CreateAPIKey should return the key's secret")
		require.NoError(t, e.RemoveAPIKey(t.Context(), result.ID), "RemoveAPIKey must remove the created API key")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CreateAPIKey(t.Context(), testCreateAPIKeyRequest())
		require.NoError(t, err, "CreateAPIKey must not error")
		assert.Equal(t, testAPIKey(), result, "CreateAPIKey should decode every field")
	})

	testSentRequests(t, (*Exchange).CreateAPIKey, WebsocketAPI.CreateAPIKey, "{}", []sentRequest[CreateAPIKeyRequest]{
		{"every parameter", &CreateAPIKeyRequest{MaxScope: APIKeyScopes{"account:read", "trade:read_write"}, Name: "key", PublicKey: "public", EnabledFeatures: []string{EnabledFeatureRestrictedBlockTrades, EnabledFeatureBlockTradeApproval}}, `private/create_api_key {"max_scope":"account:read trade:read_write","name":"key","public_key":"public","enabled_features":["restricted_block_trades","block_trade_approval"]}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CreateAPIKey(t.Context(), testCreateAPIKeyRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "CreateAPIKey should reject a null result")
	_, err = newUnavailableServerExchange(t).CreateAPIKey(t.Context(), testCreateAPIKeyRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "CreateAPIKey should return the request failure")

	t.Run("security key challenge", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("confirming a security key challenge needs an account with two-factor authentication and its secret")
		}
		testSecurityKeyAuthorisation(t, newTestExchange(t).CreateAPIKey, "CreateAPIKey")
	})
}

func TestValidateAPIKeyFeatures(t *testing.T) {
	t.Parallel()
	for _, features := range [][]string{
		nil,
		{EnabledFeatureRestrictedBlockTrades},
		{EnabledFeatureBlockTradeApproval},
		{EnabledFeatureRestrictedBlockTrades, EnabledFeatureBlockTradeApproval},
		{EnabledFeatureBlockTradeApproval, EnabledFeatureRestrictedBlockTrades},
	} {
		t.Run(subtestName(strings.Join(features, ",")), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateAPIKeyFeatures(features), "validateAPIKeyFeatures should accept features %v", features)
		})
	}
	for name, tc := range map[string]struct {
		features []string
		named    string
	}{
		"undocumented first":                         {features: []string{"Block_Trade_Approval", EnabledFeatureBlockTradeApproval}, named: `"Block_Trade_Approval"`},
		"undocumented last":                          {features: []string{EnabledFeatureBlockTradeApproval, "Block_Trade_Approval"}, named: `"Block_Trade_Approval"`},
		"undocumented after restricted block trades": {features: []string{EnabledFeatureRestrictedBlockTrades, "Block_Trade_Approval"}, named: `"Block_Trade_Approval"`},
		"empty last":                                 {features: []string{EnabledFeatureBlockTradeApproval, ""}, named: `""`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := validateAPIKeyFeatures(tc.features)
			require.ErrorIsf(t, err, errInvalidAPIKeyFeature, "validateAPIKeyFeatures must reject features %q, one of which Deribit does not document", tc.features)
			assert.ErrorContains(t, err, tc.named, "validateAPIKeyFeatures should name the feature Deribit does not document")
		})
	}
}

func TestCreateSubaccount(t *testing.T) {
	t.Parallel()

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		skipLiveIfSecurityKeysEnabled(t)
		result, err := e.CreateSubaccount(t.Context())
		if requireAnsweredOnMerits(t, err, "CreateSubaccount") {
			require.NotZero(t, result.ID, "CreateSubaccount must return the new subaccount's ID")
			t.Cleanup(func() {
				assert.NoError(t, e.RemoveSubaccount(context.WithoutCancel(t.Context()), result.ID), "RemoveSubaccount should remove the test's subaccount")
			})
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CreateSubaccount(t.Context())
		require.NoError(t, err, "CreateSubaccount must not error")
		assert.Equal(t, testCreatedSubaccount(), result, "CreateSubaccount should decode every field")
	})

	_, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CreateSubaccount(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "CreateSubaccount should reject a null result")
	_, err = newUnavailableServerExchange(t).CreateSubaccount(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "CreateSubaccount should return the request failure")
}

func TestDeleteMember(t *testing.T) {
	t.Parallel()
	_, err := e.DeleteMember(t.Context(), 0)
	require.ErrorIs(t, err, errMemberIDRequired, "DeleteMember must reject an empty member ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.DeleteMember(t.Context(), liveForeignID)
		requireRefusedOnMerits(t, err, "DeleteMember")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.DeleteMember(t.Context(), mockMemberID)
		require.NoError(t, err, "DeleteMember must not error")
		assert.Equal(t, &MembersResponse{Members: []Member{}, IsDirectAccessAllowed: true}, result, "DeleteMember should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).DeleteMember(t.Context(), mockMemberID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "DeleteMember should reject a null result")
	_, err = newUnavailableServerExchange(t).DeleteMember(t.Context(), mockMemberID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "DeleteMember should return the request failure")
}

func TestDisableAPIKey(t *testing.T) {
	t.Parallel()
	_, err := e.DisableAPIKey(t.Context(), 0)
	require.ErrorIs(t, err, errAPIKeyIDRequired, "DisableAPIKey must reject an empty API key ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		id := testAPIKeyID(t)
		result, err := e.DisableAPIKey(t.Context(), id)
		skipLiveIfSecurityKeyChallenged(t, err)
		require.NoError(t, err, "DisableAPIKey must not error")
		assert.False(t, result.Enabled, "DisableAPIKey should return the key disabled")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.DisableAPIKey(t.Context(), testAPIKeyID(t))
		require.NoError(t, err, "DisableAPIKey must not error")
		assert.Equal(t, testAPIKey(), result, "DisableAPIKey should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).DisableAPIKey(t.Context(), mockAPIKeyID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "DisableAPIKey should reject a null result")
	_, err = newUnavailableServerExchange(t).DisableAPIKey(t.Context(), mockAPIKeyID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "DisableAPIKey should return the request failure")
}

func TestEditAPIKey(t *testing.T) {
	t.Parallel()
	_, err := e.EditAPIKey(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "EditAPIKey must reject a nil request")
	_, err = e.EditAPIKey(t.Context(), &EditAPIKeyRequest{MaxScope: testAPIKeyScopes()})
	require.ErrorIs(t, err, errAPIKeyIDRequired, "EditAPIKey must reject an empty API key ID")
	_, err = e.EditAPIKey(t.Context(), &EditAPIKeyRequest{ID: mockAPIKeyID})
	require.ErrorIs(t, err, errAPIKeyMaxScopeRequired, "EditAPIKey must reject an empty scope")
	_, err = e.EditAPIKey(t.Context(), &EditAPIKeyRequest{ID: mockAPIKeyID, MaxScope: testAPIKeyScopes(), EnabledFeatures: []string{"bogus"}})
	require.ErrorIs(t, err, errInvalidAPIKeyFeature, "EditAPIKey must reject an undocumented feature")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := testEditAPIKeyRequest(t)
		result, err := e.EditAPIKey(t.Context(), arg)
		skipLiveIfSecurityKeyChallenged(t, err)
		require.NoError(t, err, "EditAPIKey must not error")
		assert.Equal(t, arg.Name, result.Name, "EditAPIKey should return the new name")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.EditAPIKey(t.Context(), testEditAPIKeyRequest(t))
		require.NoError(t, err, "EditAPIKey must not error")
		assert.Equal(t, testAPIKey(), result, "EditAPIKey should decode every field")
	})

	testSentRequests(t, (*Exchange).EditAPIKey, WebsocketAPI.EditAPIKey, "{}", []sentRequest[EditAPIKeyRequest]{
		{"every parameter", &EditAPIKeyRequest{ID: 3, MaxScope: APIKeyScopes{"account:read", "trade:read_write"}, Name: "key", Enabled: new(true), EnabledFeatures: []string{EnabledFeatureRestrictedBlockTrades}, IPWhitelist: []string{"192.0.2.1", "192.0.2.2"}}, `private/edit_api_key {"id":3,"max_scope":"account:read trade:read_write","name":"key","enabled":true,"enabled_features":["restricted_block_trades"],"ip_whitelist":["192.0.2.1","192.0.2.2"]}`},
		{"a disabled key with its lists cleared", &EditAPIKeyRequest{ID: 3, MaxScope: APIKeyScopes{"account:read"}, Enabled: new(false), EnabledFeatures: []string{}, IPWhitelist: []string{}}, `private/edit_api_key {"id":3,"max_scope":"account:read","enabled":false,"enabled_features":[],"ip_whitelist":[]}`},
		{"a scope alone", &EditAPIKeyRequest{ID: 3, MaxScope: APIKeyScopes{"account:read"}}, `private/edit_api_key {"id":3,"max_scope":"account:read"}`},
	})

	arg := &EditAPIKeyRequest{ID: mockAPIKeyID, MaxScope: testAPIKeyScopes(), Name: mockEditedAPIKeyName}
	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).EditAPIKey(t.Context(), arg)
	assert.ErrorIs(t, err, common.ErrNoResponse, "EditAPIKey should reject a null result")
	_, err = newUnavailableServerExchange(t).EditAPIKey(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "EditAPIKey should return the request failure")
}

func TestEditAPIKeyRequestMarshalJSON(t *testing.T) {
	t.Parallel()
	enabled := false
	for _, tc := range []struct {
		name string
		arg  *EditAPIKeyRequest
		exp  string
	}{
		{name: "unset fields left out", arg: &EditAPIKeyRequest{ID: mockAPIKeyID, MaxScope: APIKeyScopes{"account:read"}}, exp: `{"id":3,"max_scope":"account:read"}`},
		{
			name: "false state and empty lists sent",
			arg:  &EditAPIKeyRequest{ID: mockAPIKeyID, MaxScope: APIKeyScopes{"account:read"}, Enabled: &enabled, EnabledFeatures: []string{}, IPWhitelist: []string{}},
			exp:  `{"id":3,"max_scope":"account:read","enabled":false,"enabled_features":[],"ip_whitelist":[]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			encoded, err := json.Marshal(tc.arg)
			require.NoError(t, err, "Marshal must not error")
			assert.JSONEq(t, tc.exp, string(encoded), "EditAPIKeyRequest should send a set false state and empty lists, which clear the key's")
		})
	}
}

func TestEnableAffiliateProgram(t *testing.T) {
	t.Parallel()

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		info, err := e.GetAffiliateProgramInfo(t.Context())
		require.NoError(t, err, "GetAffiliateProgramInfo must not error")
		if !info.IsEnabled {
			t.Skip("enabling the affiliate program cannot be undone, and it is not enabled on the account")
		}
		requireAnsweredOnMerits(t, e.EnableAffiliateProgram(t.Context()), "EnableAffiliateProgram")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.EnableAffiliateProgram(t.Context()), "EnableAffiliateProgram must not error")
	})

	err := newUnavailableServerExchange(t).EnableAffiliateProgram(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "EnableAffiliateProgram should return the request failure")
}

func TestEnableAPIKey(t *testing.T) {
	t.Parallel()
	_, err := e.EnableAPIKey(t.Context(), 0)
	require.ErrorIs(t, err, errAPIKeyIDRequired, "EnableAPIKey must reject an empty API key ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		id := testAPIKeyID(t)
		result, err := e.EnableAPIKey(t.Context(), id)
		require.NoError(t, err, "EnableAPIKey must not error")
		assert.True(t, result.Enabled, "EnableAPIKey should return the key enabled")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.EnableAPIKey(t.Context(), testAPIKeyID(t))
		require.NoError(t, err, "EnableAPIKey must not error")
		assert.Equal(t, testAPIKey(), result, "EnableAPIKey should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).EnableAPIKey(t.Context(), mockAPIKeyID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "EnableAPIKey should reject a null result")
	_, err = newUnavailableServerExchange(t).EnableAPIKey(t.Context(), mockAPIKeyID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "EnableAPIKey should return the request failure")
}

func TestGetAccessLog(t *testing.T) {
	t.Parallel()
	_, err := e.GetAccessLog(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAccessLog must reject a nil request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAccessLog(t.Context(), &GetAccessLogRequest{Count: mockAccessLogCount})
		require.NoError(t, err, "GetAccessLog must not error")
		assert.LessOrEqual(t, len(result.Entries), mockAccessLogCount, "GetAccessLog should return at most the entries asked for")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.GetAccessLog(t.Context(), &GetAccessLogRequest{Count: mockAccessLogCount})
		require.NoError(t, err, "GetAccessLog must not error")
		assert.Equal(t, testAccessLog(), result, "GetAccessLog should decode every field")
	})

	testSentRequests(t, (*Exchange).GetAccessLog, WebsocketAPI.GetAccessLog, "{}", []sentRequest[GetAccessLogRequest]{
		{"every parameter", &GetAccessLogRequest{Offset: 10, Count: 5}, `private/get_access_log {"offset":10,"count":5}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetAccessLog(t.Context(), &GetAccessLogRequest{})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetAccessLog should reject a null result")
	_, err = newUnavailableServerExchange(t).GetAccessLog(t.Context(), &GetAccessLogRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAccessLog should return the request failure")
}

func TestAccessLogResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	entry := AccessLogEntry{ID: 46, Timestamp: types.Time(time.UnixMilli(1575876682576)), IP: "127.0.0.1", Country: "Local Country", City: "Local Town", Log: "new_api_key", Data: "IY2D68DS"}
	for _, tc := range []struct {
		name  string
		input string
		exp   AccessLogResponse
	}{
		{
			name:  "records object",
			input: `{"records_total":1,"data":[{"id":46,"timestamp":1575876682576,"ip":"127.0.0.1","country":"Local Country","city":"Local Town","log":"new_api_key","data":"IY2D68DS"}]}`,
			exp:   AccessLogResponse{RecordsTotal: 1, Entries: []AccessLogEntry{entry}},
		},
		{
			name:  "bare list",
			input: `[{"id":46,"timestamp":1575876682576,"ip":"127.0.0.1","country":"Local Country","city":"Local Town","log":"new_api_key","data":"IY2D68DS"}]`,
			exp:   AccessLogResponse{Entries: []AccessLogEntry{entry}},
		},
		{name: "empty list", input: `[]`, exp: AccessLogResponse{Entries: []AccessLogEntry{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var result AccessLogResponse
			require.NoErrorf(t, json.Unmarshal([]byte(tc.input), &result), "Unmarshal must not error for %s", tc.input)
			assert.Equalf(t, tc.exp, result, "UnmarshalJSON should decode %s", tc.input)
		})
	}
	for _, input := range []string{`"log"`, `[1]`, `{"data":{}}`} {
		t.Run(subtestName(input), func(t *testing.T) {
			t.Parallel()
			var result AccessLogResponse
			assert.ErrorIsf(t, json.Unmarshal([]byte(input), &result), errInvalidAccessLog, "UnmarshalJSON should reject %s", input)
		})
	}
}

func TestGetAccountSummaries(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]AccountSummariesResponse{
		`"affiliate_promotion_fee":0.1`:                    {AffiliatePromotionFee: 0.1},
		`"is_direct_access_allowed":true`:                  {IsDirectAccessAllowed: true},
		`"receive_notifications":true`:                     {ReceiveNotifications: true},
		`"trading_products_details":[{"product":"spots"}]`: {TradingProductsDetails: []TradingProductDetail{{Product: "spots"}}},
	})
	_, err := e.GetAccountSummaries(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAccountSummaries must reject a nil request")
	for name, currencies := range map[string][]currency.Code{
		"an empty currency alone":         {currency.EMPTYCODE},
		"an empty currency after another": {currency.BTC, currency.EMPTYCODE},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetAccountSummaries(t.Context(), &GetAccountSummariesRequest{Currencies: currencies})
			assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetAccountSummaries should reject a list holding an empty currency")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAccountSummaries(t.Context(), &GetAccountSummariesRequest{Extended: true})
		require.NoError(t, err, "GetAccountSummaries must not error")
		assert.NotEmpty(t, result.Summaries, "GetAccountSummaries should return a summary for each currency the account holds")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAccountSummaries(t.Context(), &GetAccountSummariesRequest{Extended: true})
		require.NoError(t, err, "GetAccountSummaries must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testAccountSummaries(), result, "GetAccountSummaries should decode every field")
	})

	testSentRequests(t, (*Exchange).GetAccountSummaries, WebsocketAPI.GetAccountSummaries, "{}", []sentRequest[GetAccountSummariesRequest]{
		{"every parameter", &GetAccountSummariesRequest{SubaccountID: 23, Extended: true, Currencies: []currency.Code{currency.BTC, currency.ETH, currency.USDC}}, `private/get_account_summaries {"subaccount_id":23,"extended":true,"currencies":["BTC","ETH","USDC"]}`},
		{"one currency alone", &GetAccountSummariesRequest{Currencies: []currency.Code{currency.USDC}}, `private/get_account_summaries {"currencies":["USDC"]}`},
		{"a subaccount alone", &GetAccountSummariesRequest{SubaccountID: 23}, `private/get_account_summaries {"subaccount_id":23}`},
		{"extended details alone", &GetAccountSummariesRequest{Extended: true}, `private/get_account_summaries {"extended":true}`},
		{"extended details of a currency", &GetAccountSummariesRequest{Extended: true, Currencies: []currency.Code{currency.BTC}}, `private/get_account_summaries {"extended":true,"currencies":["BTC"]}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetAccountSummaries(t.Context(), &GetAccountSummariesRequest{})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetAccountSummaries should reject a null result")
	_, err = newUnavailableServerExchange(t).GetAccountSummaries(t.Context(), &GetAccountSummariesRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAccountSummaries should return the request failure")
}

func TestGetAccountSummary(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]AccountSummaryResponse{
		`"interuser_transfers_enabled":true`:               {AccountDetails: AccountDetails{InterUserTransfersEnabled: true}},
		`"is_direct_access_allowed":true`:                  {IsDirectAccessAllowed: true},
		`"login_enabled":true`:                             {AccountDetails: AccountDetails{LoginEnabled: true}},
		`"mandatory_tfa":true`:                             {AccountDetails: AccountDetails{MandatoryTwoFactorAuthentication: true}},
		`"mmp_enabled":true`:                               {AccountDetails: AccountDetails{MarketMakerProtectionEnabled: true}},
		`"referrer_id":"517.6035"`:                         {AccountDetails: AccountDetails{ReferrerID: "517.6035"}},
		`"security_keys_enabled":true`:                     {AccountDetails: AccountDetails{SecurityKeysEnabled: true}},
		`"self_trading_extended_across_members":true`:      {AccountDetails: AccountDetails{SelfTradingExtendedAcrossMembers: true}},
		`"self_trading_extended_to_subaccounts":true`:      {AccountDetails: AccountDetails{SelfTradingExtendedToSubaccounts: true}},
		`"user_origin":"coinbase"`:                         {AccountDetails: AccountDetails{UserOrigin: "coinbase"}},
		`"username":"gct"`:                                 {AccountDetails: AccountDetails{Username: "gct"}},
		`"additional_reserve":0.25`:                        {AccountSummary: AccountSummary{AdditionalReserve: 0.25}},
		`"affiliate_promotion_fee":0.1`:                    {AccountSummary: AccountSummary{AffiliatePromotionFee: 0.1}},
		`"available_subaccount_transfer_funds":2.5`:        {AccountSummary: AccountSummary{AvailableSubaccountTransferFunds: 2.5}},
		`"close_out_margin":0.75`:                          {AccountSummary: AccountSummary{CloseOutMargin: 0.75}},
		`"cross_collateral_enabled":true`:                  {AccountSummary: AccountSummary{CrossCollateralEnabled: true}},
		`"deposit_address":"deposit"`:                      {AccountSummary: AccountSummary{DepositAddress: "deposit"}},
		`"fee_balance":0.5`:                                {AccountSummary: AccountSummary{FeeBalance: 0.5}},
		`"fee_group":"Custom"`:                             {AccountSummary: AccountSummary{FeeGroup: "Custom"}},
		`"futures_session_rpl":-0.75`:                      {AccountSummary: AccountSummary{FuturesSessionRealisedProfitLoss: -0.75}},
		`"has_non_block_chain_equity":true`:                {AccountSummary: AccountSummary{HasNonBlockchainEquity: true}},
		`"locked_balance":1.25`:                            {AccountSummary: AccountSummary{LockedBalance: 1.25}},
		`"options_session_rpl":-1.5`:                       {AccountSummary: AccountSummary{OptionsSessionRealisedProfitLoss: -1.5}},
		`"portfolio_margining_enabled":true`:               {AccountSummary: AccountSummary{PortfolioMarginingEnabled: true}},
		`"projected_close_out_margin":1.75`:                {AccountSummary: AccountSummary{ProjectedCloseOutMargin: 1.75}},
		`"receive_notifications":true`:                     {AccountSummary: AccountSummary{ReceiveNotifications: true}},
		`"session_rpl":-2.25`:                              {AccountSummary: AccountSummary{SessionRealisedProfitLoss: -2.25}},
		`"trading_products_details":[{"product":"spots"}]`: {AccountSummary: AccountSummary{TradingProductsDetails: []TradingProductDetail{{Product: "spots"}}}},
	})
	testReplyFields(t, map[string]AccountFee{
		`"settlement":0.00015`: {Settlement: 0.00015},
	})
	testReplyFields(t, map[string]AccountLimits{
		`"limits_per_currency":true`: {LimitsPerCurrency: true},
	})
	_, err := e.GetAccountSummary(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAccountSummary must reject a nil request")
	_, err = e.GetAccountSummary(t.Context(), &GetAccountSummaryRequest{Extended: true})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetAccountSummary must reject an empty currency")

	arg := &GetAccountSummaryRequest{Currency: currency.BTC, Extended: true}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAccountSummary(t.Context(), arg)
		require.NoError(t, err, "GetAccountSummary must not error")
		assert.Equal(t, currency.BTC, result.Currency, "GetAccountSummary should return the summary in the currency asked for")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAccountSummary(t.Context(), arg)
		require.NoError(t, err, "GetAccountSummary must not error")
		if e.HTTPRecording {
			return
		}
		exp := &AccountSummaryResponse{AccountSummary: testBTCAccountSummary(), AccountDetails: testAccountDetails()}
		assert.Equal(t, exp, result, "GetAccountSummary should decode every field")
	})

	testSentRequests(t, (*Exchange).GetAccountSummary, WebsocketAPI.GetAccountSummary, "{}", []sentRequest[GetAccountSummaryRequest]{
		{"every parameter", &GetAccountSummaryRequest{Currency: currency.BTC, SubaccountID: 23, Extended: true}, `private/get_account_summary {"currency":"BTC","subaccount_id":23,"extended":true}`},
		{"a subaccount alone", &GetAccountSummaryRequest{Currency: currency.BTC, SubaccountID: 23}, `private/get_account_summary {"currency":"BTC","subaccount_id":23}`},
		{"extended details alone", &GetAccountSummaryRequest{Currency: currency.BTC, Extended: true}, `private/get_account_summary {"currency":"BTC","extended":true}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetAccountSummary(t.Context(), arg)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetAccountSummary should reject a null result")
	_, err = newUnavailableServerExchange(t).GetAccountSummary(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAccountSummary should return the request failure")
}

func TestMatchingEngineLimitsUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		input string
		exp   MatchingEngineLimits
	}{
		{
			name:  "global limits",
			input: `{"trading":{"total":{"burst":20,"rate":5}},"spot":{"burst":250,"rate":200},"maximum_quotes":{"burst":500,"rate":500},"maximum_mass_quotes":{"burst":10,"rate":10},"guaranteed_mass_quotes":{"burst":2,"rate":2},"cancel_all":{"burst":250,"rate":200}}`,
			exp: MatchingEngineLimits{
				Spot:      AccountRateLimit{Rate: 200, Burst: 250},
				CancelAll: AccountRateLimit{Rate: 200, Burst: 250},
				MatchingEngineTradingLimits: MatchingEngineTradingLimits{
					Trading:              map[string]AccountRateLimit{"total": {Rate: 5, Burst: 20}},
					MaximumQuotes:        AccountRateLimit{Rate: 500, Burst: 500},
					MaximumMassQuotes:    AccountRateLimit{Rate: 10, Burst: 10},
					GuaranteedMassQuotes: AccountRateLimit{Rate: 2, Burst: 2},
				},
			},
		},
		{
			name:  "per currency limits",
			input: `{"cancel_all":{"burst":250,"rate":200},"spot":{"burst":250,"rate":200},"usdt":{"maximum_quotes":{"burst":500,"rate":500},"maximum_mass_quotes":{"burst":10,"rate":10},"guaranteed_mass_quotes":{"burst":2,"rate":2},"trading":{"total":{"burst":250,"rate":200}}},"btc":{"maximum_quotes":{"burst":500,"rate":500},"maximum_mass_quotes":{"burst":10,"rate":10},"guaranteed_mass_quotes":{"burst":2,"rate":2},"trading":{"perpetuals":{"burst":20,"rate":10},"total":{"burst":150,"rate":100}}}}`,
			exp: MatchingEngineLimits{
				Spot:      AccountRateLimit{Rate: 200, Burst: 250},
				CancelAll: AccountRateLimit{Rate: 200, Burst: 250},
				Currencies: map[string]MatchingEngineTradingLimits{
					"usdt": {
						Trading:              map[string]AccountRateLimit{"total": {Rate: 200, Burst: 250}},
						MaximumQuotes:        AccountRateLimit{Rate: 500, Burst: 500},
						MaximumMassQuotes:    AccountRateLimit{Rate: 10, Burst: 10},
						GuaranteedMassQuotes: AccountRateLimit{Rate: 2, Burst: 2},
					},
					"btc": {
						Trading:              map[string]AccountRateLimit{"perpetuals": {Rate: 10, Burst: 20}, "total": {Rate: 100, Burst: 150}},
						MaximumQuotes:        AccountRateLimit{Rate: 500, Burst: 500},
						MaximumMassQuotes:    AccountRateLimit{Rate: 10, Burst: 10},
						GuaranteedMassQuotes: AccountRateLimit{Rate: 2, Burst: 2},
					},
				},
			},
		},
		{
			name:  "documented example names",
			input: `{"quotes":{"burst":500,"rate":500},"max_quotes":{"burst":10,"rate":10},"guaranteed_quotes":{"burst":2,"rate":2}}`,
			exp: MatchingEngineLimits{MatchingEngineTradingLimits: MatchingEngineTradingLimits{
				MaximumQuotes:        AccountRateLimit{Rate: 500, Burst: 500},
				MaximumMassQuotes:    AccountRateLimit{Rate: 10, Burst: 10},
				GuaranteedMassQuotes: AccountRateLimit{Rate: 2, Burst: 2},
			}},
		},
		{name: "spot limit alone", input: `{"spot":{"burst":250,"rate":200}}`, exp: MatchingEngineLimits{Spot: AccountRateLimit{Rate: 200, Burst: 250}}},
		{name: "cancel all limit alone", input: `{"cancel_all":{"burst":250,"rate":200}}`, exp: MatchingEngineLimits{CancelAll: AccountRateLimit{Rate: 200, Burst: 250}}},
		{name: "null", input: `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var result MatchingEngineLimits
			require.NoErrorf(t, json.Unmarshal([]byte(tc.input), &result), "Unmarshal must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, result, "UnmarshalJSON should decode %s", tc.name)
		})
	}
	for _, input := range []string{`[]`, `{"spot":[]}`, `{"btc":{"trading":1}}`} {
		t.Run(subtestName(input), func(t *testing.T) {
			t.Parallel()
			var result MatchingEngineLimits
			assert.ErrorIsf(t, json.Unmarshal([]byte(input), &result), errInvalidMatchingEngineLimits, "UnmarshalJSON should reject %s", input)
		})
	}
}

func TestGetAffiliateProgramInfo(t *testing.T) {
	t.Parallel()

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAffiliateProgramInfo(t.Context())
		require.NoError(t, err, "GetAffiliateProgramInfo must not error")
		assert.NotNil(t, result, "GetAffiliateProgramInfo should return the affiliate program information")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAffiliateProgramInfo(t.Context())
		require.NoError(t, err, "GetAffiliateProgramInfo must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testAffiliateProgramInfo(), result, "GetAffiliateProgramInfo should decode every field")
	})

	_, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetAffiliateProgramInfo(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetAffiliateProgramInfo should reject a null result")
	_, err = newUnavailableServerExchange(t).GetAffiliateProgramInfo(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAffiliateProgramInfo should return the request failure")
}

func TestGetAccountCurrencies(t *testing.T) {
	t.Parallel()

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAccountCurrencies(t.Context())
		require.NoError(t, err, "GetAccountCurrencies must not error")
		assert.NotEmpty(t, result, "GetAccountCurrencies should return the account's currencies")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAccountCurrencies(t.Context())
		require.NoError(t, err, "GetAccountCurrencies must not error")
		if e.HTTPRecording {
			return
		}
		exp := []AccountCurrencyResponse{{Currency: currency.NewCode("btc")}, {Currency: currency.NewCode("eth")}, {Currency: currency.NewCode("usdc")}}
		assert.Equal(t, exp, result, "GetAccountCurrencies should decode every field")
	})

	_, err := newUnavailableServerExchange(t).GetAccountCurrencies(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAccountCurrencies should return the request failure")
}

func TestGetEmailLanguage(t *testing.T) {
	t.Parallel()

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetEmailLanguage(t.Context())
		require.NoError(t, err, "GetEmailLanguage must not error")
		assert.NotEmpty(t, result, "GetEmailLanguage should return the language")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetEmailLanguage(t.Context())
		require.NoError(t, err, "GetEmailLanguage must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, mockEmailLanguage, result, "GetEmailLanguage should decode the language")
	})

	for _, tc := range []struct {
		name  string
		reply string
	}{
		{name: "null result", reply: `{"jsonrpc":"2.0","result":null}`},
		{name: "empty language", reply: `{"jsonrpc":"2.0","result":""}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newResponseServerExchange(t, tc.reply).GetEmailLanguage(t.Context())
			assert.ErrorIsf(t, err, common.ErrNoResponse, "GetEmailLanguage should reject the %s", tc.name)
		})
	}

	t.Run("refusal", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","error":{"code":13021,"message":"forbidden"}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		_, err := ex.GetEmailLanguage(t.Context())
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "GetEmailLanguage must return Deribit's error")
		assert.Equal(t, &APIError{Code: 13021, Message: "forbidden"}, apiErr, "GetEmailLanguage should return Deribit's error code and message")
	})

	_, err := newUnavailableServerExchange(t).GetEmailLanguage(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetEmailLanguage should return the request failure")
}

func TestGetMembers(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]Member{
		`"name":"gct"`: {Name: "gct"},
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetMembers(t.Context())
		require.NoError(t, err, "GetMembers must not error")
		assert.NotNil(t, result, "GetMembers should return the account's members")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetMembers(t.Context())
		require.NoError(t, err, "GetMembers must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testMembers(), result, "GetMembers should decode every field")
	})

	_, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetMembers(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetMembers should reject a null result")
	_, err = newUnavailableServerExchange(t).GetMembers(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetMembers should return the request failure")
}

func TestGetNewAnnouncements(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]AnnouncementResponse{
		`"confirmation":true`: {Confirmation: true},
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		_, err := e.GetNewAnnouncements(t.Context())
		require.NoError(t, err, "GetNewAnnouncements must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetNewAnnouncements(t.Context())
		require.NoError(t, err, "GetNewAnnouncements must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testNewAnnouncements(), result, "GetNewAnnouncements should decode every field")
	})

	_, err := newUnavailableServerExchange(t).GetNewAnnouncements(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetNewAnnouncements should return the request failure")
}

func TestGetPosition(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]PositionResponse{
		`"average_price_usd":1250`:         {AveragePriceUSD: 1250},
		`"floating_profit_loss_usd":-12.5`: {FloatingProfitLossUSD: -12.5},
		`"gamma":0.00004`:                  {Gamma: 0.00004},
		`"theta":-15.5`:                    {Theta: -15.5},
		`"vega":7.5`:                       {Vega: 7.5},
	})
	_, err := e.GetPosition(t.Context(), "")
	require.ErrorIs(t, err, errInstrumentNameRequired, "GetPosition must reject an empty instrument name")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetPosition(t.Context(), mockPositionInstrument)
		require.NoError(t, err, "GetPosition must not error")
		assert.Equal(t, mockPositionInstrument, result.InstrumentName, "GetPosition should return the position in the instrument asked for")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetPosition(t.Context(), mockPositionInstrument)
		require.NoError(t, err, "GetPosition must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testPosition(), result, "GetPosition should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetPosition(t.Context(), mockPositionInstrument)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetPosition should reject a null result")
	_, err = newUnavailableServerExchange(t).GetPosition(t.Context(), mockPositionInstrument)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetPosition should return the request failure")
}

func TestGetPositions(t *testing.T) {
	t.Parallel()
	_, err := e.GetPositions(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPositions must reject a nil request")
	for _, kind := range []string{KindSpot, KindCombo, KindAny, "Future"} {
		t.Run("kind "+kind, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetPositions(t.Context(), &GetPositionsRequest{Kind: kind})
			assert.ErrorIsf(t, err, errInvalidKind, "GetPositions should reject kind %s, which Deribit lists no positions by", kind)
		})
	}

	arg := &GetPositionsRequest{Currency: currency.BTC, Kind: KindFuture}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetPositions(t.Context(), arg)
		require.NoError(t, err, "GetPositions must not error")
		for i := range result {
			assert.Equal(t, KindFuture, result[i].Kind, "GetPositions should return positions of the kind asked for")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetPositions(t.Context(), arg)
		require.NoError(t, err, "GetPositions must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testPositions(), result, "GetPositions should decode every field")
	})

	testSentRequests(t, (*Exchange).GetPositions, WebsocketAPI.GetPositions, "[]", []sentRequest[GetPositionsRequest]{
		{"every parameter", &GetPositionsRequest{Currency: currency.BTC, Kind: KindOption, SubaccountID: 23}, `private/get_positions {"currency":"BTC","kind":"option","subaccount_id":23}`},
		{"a subaccount alone", &GetPositionsRequest{SubaccountID: 23}, `private/get_positions {"subaccount_id":23}`},
		{"future combos", &GetPositionsRequest{Currency: currency.BTC, Kind: "future_combo"}, `private/get_positions {"currency":"BTC","kind":"future_combo"}`},
		{"option combos", &GetPositionsRequest{Currency: currency.BTC, Kind: "option_combo"}, `private/get_positions {"currency":"BTC","kind":"option_combo"}`},
	})

	_, err = newUnavailableServerExchange(t).GetPositions(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetPositions should return the request failure")
}

func TestGetSubaccounts(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]SubaccountResponse{
		`"disabled_trading_products":["spots","futures"]`:  {DisabledTradingProducts: []string{"spots", "futures"}},
		`"not_confirmed_email":"new@example.com"`:          {NotConfirmedEmail: "new@example.com"},
		`"portfolio":{"btc":{"locked_balance":0.75}}`:      {Portfolio: map[string]SubaccountPortfolio{"btc": {LockedBalance: 0.75}}},
		`"proof_id":"proof"`:                               {ProofID: "proof"},
		`"proof_id_signature":"signature"`:                 {ProofIDSignature: "signature"},
		`"receive_notifications":true`:                     {ReceiveNotifications: true},
		`"referrals_count":2`:                              {ReferralsCount: 2},
		`"security_keys_enabled":true`:                     {SecurityKeysEnabled: true},
		`"trading_products_details":[{"product":"spots"}]`: {TradingProductsDetails: []TradingProductDetail{{Product: "spots"}}},
		`"username":"gct"`:                                 {Username: "gct"},
	})
	testReplyFields(t, map[string]SubaccountPortfolio{
		`"additional_reserve":0.25`:         {AdditionalReserve: 0.25},
		`"available_funds":1.5`:             {AvailableFunds: 1.5},
		`"available_withdrawal_funds":1.25`: {AvailableWithdrawalFunds: 1.25},
		`"equity":2.5`:                      {Equity: 2.5},
		`"locked_balance":0.75`:             {LockedBalance: 0.75},
		`"margin_balance":2.25`:             {MarginBalance: 2.25},
		`"spot_reserve":0.5`:                {SpotReserve: 0.5},
	})
	testReplyFields(t, map[string]TradingProductDetail{
		`"enabled":true`:          {Enabled: true},
		`"overwriteable":true`:    {Overwritable: true},
		`"product":"perpetual"`:   {Product: "perpetual"},
		`"requires_consent":true`: {RequiresConsent: true},
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetSubaccounts(t.Context(), true)
		require.NoError(t, err, "GetSubaccounts must not error")
		assert.NotEmpty(t, result, "GetSubaccounts should return the main account")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.GetSubaccounts(t.Context(), true)
		require.NoError(t, err, "GetSubaccounts must not error")
		assert.Equal(t, testSubaccounts(), result, "GetSubaccounts should decode every field")
	})

	_, err := newUnavailableServerExchange(t).GetSubaccounts(t.Context(), true)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetSubaccounts should return the request failure")
}

func TestGetSubaccountsDetails(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubaccountsDetails(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSubaccountsDetails must reject a nil request")
	_, err = e.GetSubaccountsDetails(t.Context(), &GetSubaccountsDetailsRequest{WithOpenOrders: true})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetSubaccountsDetails must reject an empty currency")

	arg := &GetSubaccountsDetailsRequest{Currency: currency.BTC, WithOpenOrders: true}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetSubaccountsDetails(t.Context(), arg)
		require.NoError(t, err, "GetSubaccountsDetails must not error")
		for i := range result {
			assert.NotZero(t, result[i].UserID, "GetSubaccountsDetails should identify each account")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetSubaccountsDetails(t.Context(), arg)
		require.NoError(t, err, "GetSubaccountsDetails must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testSubaccountsDetails(), result, "GetSubaccountsDetails should decode every field")
	})

	_, err = newUnavailableServerExchange(t).GetSubaccountsDetails(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetSubaccountsDetails should return the request failure")
}

func TestGetTransactionLog(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]TransactionLogEntry{
		`"block_rfq_id":22`:                        {BlockRFQID: 22},
		`"cashflow":-0.5`:                          {Cashflow: -0.5},
		`"change":-0.25`:                           {Change: -0.25},
		`"commission":0.0002`:                      {Commission: 0.0002},
		`"contracts":3`:                            {Contracts: 3},
		`"fee_balance":0.5`:                        {FeeBalance: 0.5},
		`"fee_role":"maker"`:                       {FeeRole: "maker"},
		`"index_price":30000.5`:                    {IndexPrice: 30000.5},
		`"profit_as_cashflow":true`:                {ProfitAsCashflow: true},
		`"related":[{"id":23},{"id":24}]`:          {Related: []TransactionLogEntry{{ID: 23}, {ID: 24}}},
		`"settlement_price":30001.5`:               {SettlementPrice: 30001.5},
		`"starbase_match_id":236633583815503872`:   {StarbaseMatchID: 236633583815503872},
		`"starbase_order_id":18`:                   {StarbaseOrderID: 18},
		`"starbase_timestamp":1792107442821580489`: {StarbaseTimestamp: types.Time(time.Unix(0, 1792107442821580489))},
		`"username":"gct"`:                         {Username: "gct"},
	})
	start, end := time.UnixMilli(mockTransactionLogStartTime), time.UnixMilli(mockTransactionLogEndTime)
	_, err := e.GetTransactionLog(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetTransactionLog must reject a nil request")
	_, err = e.GetTransactionLog(t.Context(), &GetTransactionLogRequest{StartTime: start, EndTime: end})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetTransactionLog must reject an empty currency")
	_, err = e.GetTransactionLog(t.Context(), &GetTransactionLogRequest{Currency: currency.BTC, EndTime: end})
	require.ErrorIs(t, err, common.ErrDateUnset, "GetTransactionLog must reject an empty start time")
	_, err = e.GetTransactionLog(t.Context(), &GetTransactionLogRequest{Currency: currency.BTC, StartTime: start})
	require.ErrorIs(t, err, common.ErrDateUnset, "GetTransactionLog must reject an empty end time")
	_, err = e.GetTransactionLog(t.Context(), &GetTransactionLogRequest{Currency: currency.BTC, StartTime: end, EndTime: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetTransactionLog must reject a start time after the end time")
	for _, tc := range []struct {
		name       string
		start, end time.Time
		err        error
	}{
		{name: "start time at the end time", start: end, end: end},
		{name: "range a nanosecond long", start: end.Add(time.Nanosecond), end: end.Add(2 * time.Nanosecond)},
		{name: "start time a nanosecond after the end time", start: end.Add(2 * time.Nanosecond), end: end.Add(time.Nanosecond), err: common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{"logs":[],"continuation":0}}`)
			_, err := ex.GetTransactionLog(t.Context(), &GetTransactionLogRequest{Currency: currency.BTC, StartTime: tc.start, EndTime: tc.end})
			require.ErrorIsf(t, err, tc.err, "GetTransactionLog must return the expected error for a %s", tc.name)
			if tc.err != nil {
				assert.Emptyf(t, lastParams(), "GetTransactionLog should send nothing for a %s", tc.name)
				return
			}
			assert.JSONEqf(t, `{"currency":"BTC","start_timestamp":1613660407000,"end_timestamp":1613660407000}`, lastParams(), "GetTransactionLog should send a %s", tc.name)
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetTransactionLog(t.Context(), testTransactionLogRequest())
		require.NoError(t, err, "GetTransactionLog must not error")
		assert.LessOrEqual(t, len(result.Logs), mockTransactionLogCount, "GetTransactionLog should return at most the entries asked for")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetTransactionLog(t.Context(), testTransactionLogRequest())
		require.NoError(t, err, "GetTransactionLog must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testTransactionLog(), result, "GetTransactionLog should decode every field")
	})

	testSentRequests(t, (*Exchange).GetTransactionLog, WebsocketAPI.GetTransactionLog, "{}", []sentRequest[GetTransactionLogRequest]{
		{"every parameter", &GetTransactionLogRequest{Currency: currency.BTC, StartTime: time.UnixMilli(1700000000123), EndTime: time.UnixMilli(1700000001456), Query: "trade maker", Count: 5, SubaccountID: 23, Continuation: 66}, `private/get_transaction_log {"currency":"BTC","query":"trade maker","count":5,"subaccount_id":23,"continuation":66,"start_timestamp":1700000000123,"end_timestamp":1700000001456}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetTransactionLog(t.Context(), testTransactionLogRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetTransactionLog should reject a null result")
	_, err = newUnavailableServerExchange(t).GetTransactionLog(t.Context(), testTransactionLogRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetTransactionLog should return the request failure")
}

func TestGetUserLocks(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]UserLockResponse{
		`"enabled":true`: {Enabled: true},
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetUserLocks(t.Context())
		require.NoError(t, err, "GetUserLocks must not error")
		assert.NotEmpty(t, result, "GetUserLocks should return the account's state in each currency")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetUserLocks(t.Context())
		require.NoError(t, err, "GetUserLocks must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testUserLocks(), result, "GetUserLocks should decode every field")
	})

	_, err := newUnavailableServerExchange(t).GetUserLocks(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserLocks should return the request failure")
}

func TestListAPIKeys(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]APIKeyResponse{
		`"ip_whitelist":["192.0.2.1","192.0.2.2"]`: {IPWhitelist: []string{"192.0.2.1", "192.0.2.2"}},
		`"name":"gct"`:              {Name: "gct"},
		`"public_key":"public key"`: {PublicKey: "public key"},
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.ListAPIKeys(t.Context())
		skipLiveIfSecurityKeyChallenged(t, err)
		require.NoError(t, err, "ListAPIKeys must not error")
		assert.NotEmpty(t, result, "ListAPIKeys should return the API key in use")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.ListAPIKeys(t.Context())
		require.NoError(t, err, "ListAPIKeys must not error")
		assert.Equal(t, testAPIKeys(), result, "ListAPIKeys should decode every field")
	})

	_, err := newUnavailableServerExchange(t).ListAPIKeys(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "ListAPIKeys should return the request failure")
}

func TestAPIKeyScopesMarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		scopes APIKeyScopes
		exp    string
	}{
		{name: "several scopes", scopes: testAPIKeyScopes(), exp: `"account:read_write wallet:read_write block_trade:read trade:read_write"`},
		{name: "one scope", scopes: APIKeyScopes{"account:read"}, exp: `"account:read"`},
		{name: "no scopes", exp: `""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			encoded, err := json.Marshal(tc.scopes)
			require.NoErrorf(t, err, "Marshal must not error for %v", tc.scopes)
			assert.JSONEqf(t, tc.exp, string(encoded), "MarshalJSON should send scopes %v as a space separated string", tc.scopes)
		})
	}
}

func TestAPIKeyScopesUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		input string
		exp   APIKeyScopes
	}{
		{name: "space separated string", input: `"account:read_write block_trade:read trade:read_write"`, exp: APIKeyScopes{"account:read_write", "block_trade:read", "trade:read_write"}},
		{name: "list", input: `["account:read","trade:read"]`, exp: APIKeyScopes{"account:read", "trade:read"}},
		{name: "empty string", input: `""`, exp: APIKeyScopes{}},
		{name: "null, which leaves the scopes as they were", input: `null`, exp: APIKeyScopes{"wallet:read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			scopes := APIKeyScopes{"wallet:read"}
			require.NoErrorf(t, json.Unmarshal([]byte(tc.input), &scopes), "Unmarshal must not error for %s", tc.input)
			assert.Equalf(t, tc.exp, scopes, "UnmarshalJSON should decode %s", tc.input)
		})
	}
	for _, input := range []string{`1`, `[1]`, `{}`} {
		t.Run(subtestName(input), func(t *testing.T) {
			t.Parallel()
			var scopes APIKeyScopes
			assert.ErrorIsf(t, json.Unmarshal([]byte(input), &scopes), errInvalidAPIKeyScopes, "UnmarshalJSON should reject %s", input)
		})
	}
	t.Run("a string cut short", func(t *testing.T) {
		t.Parallel()
		var scopes APIKeyScopes
		assert.ErrorIs(t, scopes.UnmarshalJSON([]byte(`"trade:read`)), errInvalidAPIKeyScopes, "UnmarshalJSON should reject a string cut short")
	})
}

func TestListCustodyAccounts(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]CustodyAccountResponse{
		`"auto_deposit":true`:                       {AutoDeposit: true},
		`"deposit_address":"deposit"`:               {DepositAddress: "deposit"},
		`"name":"copper"`:                           {Name: "copper"},
		`"pending_withdrawal_addres":"pending"`:     {PendingWithdrawalAddress: "pending"}, //nolint:misspell // Deribit's schema spells the field so
		`"withdrawal_address":"withdrawal"`:         {WithdrawalAddress: "withdrawal"},
		`"withdrawal_address_change":1792107442821`: {WithdrawalAddressChange: types.Time(time.UnixMilli(1792107442821))},
		`"withdrawals_require_security_key":true`:   {WithdrawalsRequireSecurityKey: true},
	})
	_, err := e.ListCustodyAccounts(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "ListCustodyAccounts must reject an empty currency")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.ListCustodyAccounts(t.Context(), currency.BTC)
		require.NoError(t, err, "ListCustodyAccounts must not error")
		for i := range result {
			assert.Equal(t, currency.BTC, result[i].Currency, "ListCustodyAccounts should return custody accounts in the currency asked for")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.ListCustodyAccounts(t.Context(), currency.BTC)
		require.NoError(t, err, "ListCustodyAccounts must not error")
		assert.Equal(t, testCustodyAccounts(), result, "ListCustodyAccounts should decode every field")
	})

	_, err = newUnavailableServerExchange(t).ListCustodyAccounts(t.Context(), currency.BTC)
	assert.ErrorIs(t, err, request.ErrBadStatus, "ListCustodyAccounts should return the request failure")
}

func TestPMESimulate(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]PMECurrencyParameters{
		`"delta_shock_pooling_factor":0.75`: {DeltaShockPoolingFactor: 0.75},
		`"correlation_set":true`:            {CorrelationSet: true},
		`"haircut":0.05`:                    {Haircut: 0.05},
		`"max_offsetable_pnl":100`:          {MaximumOffsetableProfitLoss: 100},
		`"pnl_offset":0.9`:                  {ProfitLossOffset: 0.9},
	})
	testReplyFields(t, map[string]PMECurrencyPairParameters{
		`"min_volatility_for_shock_up":0.5`: {MinimumVolatilityForShockUp: 0.5},
		`"volatility_range_up":0.45`:        {VolatilityRangeUp: 0.45},
	})
	testReplyFields(t, map[string]PMEInitialMarginDetails{
		`"spot_margin":1.5`: {SpotMargin: 1.5},
	})
	testReplyFields(t, map[string]PMESimulateResponse{
		`"pre_aggregated_risk_vectors":{"btc_btc":{"standard":[-0.5]}}`: {PreAggregatedRiskVectors: json.RawMessage(`{"btc_btc":{"standard":[-0.5]}}`)},
	})
	testReplyFields(t, map[string]PMERiskMatrixMarginDetails{
		`"correlation_contingency":2.5`: {CorrelationContingency: 2.5},
		`"delta_shock":3.5`:             {DeltaShock: 3.5},
	})
	testReplyFields(t, map[string]PMEWorstCaseBucket{
		`"bucket":2`: {Bucket: 2},
		`"index":7`:  {Index: 7},
	})
	_, err := e.PMESimulate(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "PMESimulate must reject a nil request")
	_, err = e.PMESimulate(t.Context(), &SimulatePortfolioRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "PMESimulate must reject an empty currency")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.PMESimulate(t.Context(), &SimulatePortfolioRequest{Currency: currency.BTC})
		require.NoError(t, err, "PMESimulate must not error")
		assert.NotEmpty(t, result.IndexPrices, "PMESimulate should return the index prices simulated")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.PMESimulate(t.Context(), &SimulatePortfolioRequest{Currency: currency.BTC})
		require.NoError(t, err, "PMESimulate must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testPMESimulation(), result, "PMESimulate should decode every field")
	})

	testSentRequests(t, (*Exchange).PMESimulate, WebsocketAPI.PMESimulate, "{}", []sentRequest[SimulatePortfolioRequest]{
		{"positions simulated alone", &SimulatePortfolioRequest{Currency: currency.BTC, AddPositions: new(false), SimulatedPositions: map[string]float64{"BTC-PERPETUAL": -1000}}, `private/pme/simulate {"currency":"BTC","add_positions":false,"simulated_positions":{"BTC-PERPETUAL":-1000}}`},
		{"positions added to the account's", &SimulatePortfolioRequest{Currency: currency.ETH, AddPositions: new(true), SimulatedPositions: map[string]float64{"ETH-27NOV26-5000-C": 2.5}}, `private/pme/simulate {"currency":"ETH","add_positions":true,"simulated_positions":{"ETH-27NOV26-5000-C":2.5}}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).PMESimulate(t.Context(), &SimulatePortfolioRequest{Currency: currency.BTC})
	assert.ErrorIs(t, err, common.ErrNoResponse, "PMESimulate should reject a null result")
	_, err = newUnavailableServerExchange(t).PMESimulate(t.Context(), &SimulatePortfolioRequest{Currency: currency.BTC})
	assert.ErrorIs(t, err, request.ErrBadStatus, "PMESimulate should return the request failure")
}

func TestRemoveAPIKey(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.RemoveAPIKey(t.Context(), 0), errAPIKeyIDRequired, "RemoveAPIKey must reject an empty API key ID")

	id := uint64(mockAPIKeyID)

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		// The key is created for the test, so removing it restores the account's keys
		key, err := e.CreateAPIKey(t.Context(), liveTestAPIKeyRequest())
		skipLiveIfSecurityKeyChallenged(t, err)
		require.NoError(t, err, "CreateAPIKey must create an API key to remove")
		require.NoError(t, e.RemoveAPIKey(t.Context(), key.ID), "RemoveAPIKey must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.RemoveAPIKey(t.Context(), id), "RemoveAPIKey must not error")
	})

	err := newUnavailableServerExchange(t).RemoveAPIKey(t.Context(), id)
	assert.ErrorIs(t, err, request.ErrBadStatus, "RemoveAPIKey should return the request failure")
}

func TestRemoveSubaccount(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.RemoveSubaccount(t.Context(), 0), errSubaccountIDRequired, "RemoveSubaccount must reject an empty subaccount ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		requireRefusedOnMerits(t, e.RemoveSubaccount(t.Context(), liveForeignID), "RemoveSubaccount")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.RemoveSubaccount(t.Context(), mockAccountSubaccountID), "RemoveSubaccount must not error")
	})

	err := newUnavailableServerExchange(t).RemoveSubaccount(t.Context(), mockAccountSubaccountID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "RemoveSubaccount should return the request failure")
}

func TestResetAPIKey(t *testing.T) {
	t.Parallel()
	_, err := e.ResetAPIKey(t.Context(), 0)
	require.ErrorIs(t, err, errAPIKeyIDRequired, "ResetAPIKey must reject an empty API key ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		id := testAPIKeyID(t)
		result, err := e.ResetAPIKey(t.Context(), id)
		require.NoError(t, err, "ResetAPIKey must not error")
		assert.NotEmpty(t, result.ClientSecret, "ResetAPIKey should return the key's new secret")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.ResetAPIKey(t.Context(), testAPIKeyID(t))
		require.NoError(t, err, "ResetAPIKey must not error")
		assert.Equal(t, testAPIKey(), result, "ResetAPIKey should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).ResetAPIKey(t.Context(), mockAPIKeyID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "ResetAPIKey should reject a null result")
	_, err = newUnavailableServerExchange(t).ResetAPIKey(t.Context(), mockAPIKeyID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "ResetAPIKey should return the request failure")
}

func TestSetAnnouncementAsRead(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.SetAnnouncementAsRead(t.Context(), 0), errAnnouncementIDRequired, "SetAnnouncementAsRead must reject an empty announcement ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		requireAnsweredOnMerits(t, e.SetAnnouncementAsRead(t.Context(), liveForeignID), "SetAnnouncementAsRead")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.SetAnnouncementAsRead(t.Context(), mockAnnouncementID), "SetAnnouncementAsRead must not error")
	})

	err := newUnavailableServerExchange(t).SetAnnouncementAsRead(t.Context(), mockAnnouncementID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SetAnnouncementAsRead should return the request failure")
}

func TestSetDisabledTradingProducts(t *testing.T) {
	t.Parallel()
	err := e.SetDisabledTradingProducts(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SetDisabledTradingProducts must reject a nil request")
	err = e.SetDisabledTradingProducts(t.Context(), &SetDisabledTradingProductsRequest{TradingProducts: []string{TradingProductSpots}})
	require.ErrorIs(t, err, errTradingProductsUserIDRequired, "SetDisabledTradingProducts must reject an empty user ID")
	for name, products := range map[string][]string{
		"first":                         {"spot", TradingProductSpots},
		"last":                          {TradingProductSpots, "spot"},
		"after each documented product": {TradingProductPerpetual, TradingProductFutures, TradingProductOptions, TradingProductFutureCombos, TradingProductOptionCombos, TradingProductSpots, "spot"},
		"with a capital":                {TradingProductSpots, "Spots"},
		"without a name":                {TradingProductSpots, ""},
	} {
		t.Run("an undocumented product listed "+name, func(t *testing.T) {
			t.Parallel()
			err := e.SetDisabledTradingProducts(t.Context(), &SetDisabledTradingProductsRequest{UserID: mockAccountSubaccountID, TradingProducts: products})
			assert.ErrorIs(t, err, errInvalidTradingProduct, "SetDisabledTradingProducts should reject an undocumented trading product")
		})
	}

	testSentRequests(t, withoutResult((*Exchange).SetDisabledTradingProducts), withoutResult(WebsocketAPI.SetDisabledTradingProducts), `"ok"`, []sentRequest[SetDisabledTradingProductsRequest]{
		{
			"every trading product",
			&SetDisabledTradingProductsRequest{UserID: 7, TradingProducts: []string{"perpetual", "futures", "options", "future_combos", "option_combos", "spots"}},
			`private/set_disabled_trading_products {"user_id":7,"trading_products":["perpetual","futures","options","future_combos","option_combos","spots"]}`,
		},
		{"a nil list, sent as an empty one, as Deribit requires the list", &SetDisabledTradingProductsRequest{UserID: 7}, `private/set_disabled_trading_products {"user_id":7,"trading_products":[]}`},
	})

	arg := &SetDisabledTradingProductsRequest{UserID: mockAccountSubaccountID, TradingProducts: []string{TradingProductFutures, TradingProductOptions}}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		err := e.SetDisabledTradingProducts(t.Context(), &SetDisabledTradingProductsRequest{UserID: liveForeignID, TradingProducts: arg.TradingProducts})
		requireRefusedOnMerits(t, err, "SetDisabledTradingProducts")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.SetDisabledTradingProducts(t.Context(), arg), "SetDisabledTradingProducts must not error")
	})

	err = newUnavailableServerExchange(t).SetDisabledTradingProducts(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SetDisabledTradingProducts should return the request failure")
}

func TestSetEmailForSubaccount(t *testing.T) {
	t.Parallel()
	err := e.SetEmailForSubaccount(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SetEmailForSubaccount must reject a nil request")
	err = e.SetEmailForSubaccount(t.Context(), &SetEmailForSubaccountRequest{Email: mockSubaccountEmail})
	require.ErrorIs(t, err, errSubaccountIDRequired, "SetEmailForSubaccount must reject an empty subaccount ID")
	err = e.SetEmailForSubaccount(t.Context(), &SetEmailForSubaccountRequest{SubaccountID: mockAccountSubaccountID})
	require.ErrorIs(t, err, errSubaccountEmailRequired, "SetEmailForSubaccount must reject an empty email")

	arg := &SetEmailForSubaccountRequest{SubaccountID: mockAccountSubaccountID, Email: mockSubaccountEmail}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		err := e.SetEmailForSubaccount(t.Context(), &SetEmailForSubaccountRequest{SubaccountID: liveForeignID, Email: "gct-live-test@example.com"})
		requireRefusedOnMerits(t, err, "SetEmailForSubaccount")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.SetEmailForSubaccount(t.Context(), arg), "SetEmailForSubaccount must not error")
	})

	err = newUnavailableServerExchange(t).SetEmailForSubaccount(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SetEmailForSubaccount should return the request failure")
}

func TestSetEmailLanguage(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.SetEmailLanguage(t.Context(), ""), errEmailLanguageRequired, "SetEmailLanguage must reject an empty language")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		language := liveEmailLanguage(t)
		require.NoError(t, e.SetEmailLanguage(t.Context(), language), "SetEmailLanguage must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.SetEmailLanguage(t.Context(), testEmailLanguage(t)), "SetEmailLanguage must not error")
	})

	err := newUnavailableServerExchange(t).SetEmailLanguage(t.Context(), mockEmailLanguage)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SetEmailLanguage should return the request failure")
}

func TestSetMember(t *testing.T) {
	t.Parallel()
	inactive := false
	_, err := e.SetMember(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SetMember must reject a nil request")
	_, err = e.SetMember(t.Context(), &SetMemberRequest{ID: mockMemberID, Accounts: []uint64{mockMemberAccountID}})
	require.ErrorIs(t, err, errMemberNameRequired, "SetMember must reject an empty name")
	_, err = e.SetMember(t.Context(), &SetMemberRequest{Name: mockMemberName})
	require.ErrorIs(t, err, errMemberAccountsRequired, "SetMember must reject creating a member without accounts")
	_, err = e.SetMember(t.Context(), &SetMemberRequest{Name: mockMemberName, IsActive: &inactive, Accounts: []uint64{mockMemberAccountID}})
	require.ErrorIs(t, err, errMemberCreatedInactive, "SetMember must reject creating an inactive member")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := liveSetMemberRequest(t)
		result, err := e.SetMember(t.Context(), arg)
		require.NoError(t, err, "SetMember must not error")
		assert.NotEmpty(t, result.Members, "SetMember should return the account's members")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.SetMember(t.Context(), testSetMemberRequestFor(t))
		require.NoError(t, err, "SetMember must not error")
		assert.Equal(t, testMembers(), result, "SetMember should decode every field")
	})

	testSentRequests(t, (*Exchange).SetMember, WebsocketAPI.SetMember, "{}", []sentRequest[SetMemberRequest]{
		{"every parameter", &SetMemberRequest{ID: 5, Name: "trader", IsActive: new(true), Accounts: []uint64{7, 8}}, `private/set_member {"member_id":5,"name":"trader","is_active":true,"accounts":[7,8]}`},
		{"a new member", &SetMemberRequest{Name: "trader", Accounts: []uint64{7}}, `private/set_member {"name":"trader","accounts":[7]}`},
		{"a new member made active", &SetMemberRequest{Name: "trader", IsActive: new(true), Accounts: []uint64{7}}, `private/set_member {"name":"trader","is_active":true,"accounts":[7]}`},
		{"a member made inactive", &SetMemberRequest{ID: 5, Name: "trader", IsActive: new(false), Accounts: []uint64{7, 8}}, `private/set_member {"member_id":5,"name":"trader","is_active":false,"accounts":[7,8]}`},
	})

	arg := testSetMemberRequest()
	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).SetMember(t.Context(), arg)
	assert.ErrorIs(t, err, common.ErrNoResponse, "SetMember should reject a null result")
	_, err = newUnavailableServerExchange(t).SetMember(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SetMember should return the request failure")
}

func TestSetSelfTradingConfig(t *testing.T) {
	t.Parallel()
	err := e.SetSelfTradingConfig(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SetSelfTradingConfig must reject a nil request")
	for _, mode := range []string{"", "reject_maker", "Reject_taker"} {
		t.Run("mode "+subtestName(mode), func(t *testing.T) {
			t.Parallel()
			err := e.SetSelfTradingConfig(t.Context(), &SetSelfTradingConfigRequest{Mode: mode})
			assert.ErrorIsf(t, err, errInvalidSelfTradingMode, "SetSelfTradingConfig should reject the undocumented mode %q", mode)
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := liveSetSelfTradingConfigRequest(t)
		require.NoError(t, e.SetSelfTradingConfig(t.Context(), arg), "SetSelfTradingConfig must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.SetSelfTradingConfig(t.Context(), testSetSelfTradingConfigRequestFor(t)), "SetSelfTradingConfig must not error")
	})

	testSentRequests(t, withoutResult((*Exchange).SetSelfTradingConfig), withoutResult(WebsocketAPI.SetSelfTradingConfig), `"ok"`, []sentRequest[SetSelfTradingConfigRequest]{
		{
			"every parameter",
			&SetSelfTradingConfigRequest{Mode: "reject_taker", ExtendedToSubaccounts: true, BlockRFQSelfMatchPrevention: new(false)},
			`private/set_self_trading_config {"mode":"reject_taker","extended_to_subaccounts":true,"block_rfq_self_match_prevention":false}`,
		},
		{"cancelling the maker's order", &SetSelfTradingConfigRequest{Mode: "cancel_maker"}, `private/set_self_trading_config {"mode":"cancel_maker","extended_to_subaccounts":false}`},
	})

	arg := testSetSelfTradingConfigRequest()
	err = newUnavailableServerExchange(t).SetSelfTradingConfig(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SetSelfTradingConfig should return the request failure")
}

func TestSimulatePortfolio(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]SimulatePortfolioResponse{
		`"available_subaccount_transfer_funds":2.5`: {AccountSummary: AccountSummary{AvailableSubaccountTransferFunds: 2.5}},
	})
	_, err := e.SimulatePortfolio(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SimulatePortfolio must reject a nil request")
	_, err = e.SimulatePortfolio(t.Context(), &SimulatePortfolioRequest{SimulatedPositions: map[string]float64{mockPositionInstrument: 1}})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "SimulatePortfolio must reject an empty currency")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.SimulatePortfolio(t.Context(), testSimulatePortfolioRequest())
		require.NoError(t, err, "SimulatePortfolio must not error")
		assert.Equal(t, currency.BTC, result.Currency, "SimulatePortfolio should simulate the currency asked for")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.SimulatePortfolio(t.Context(), testSimulatePortfolioRequest())
		require.NoError(t, err, "SimulatePortfolio must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testSimulatedPortfolio(), result, "SimulatePortfolio should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).SimulatePortfolio(t.Context(), testSimulatePortfolioRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "SimulatePortfolio should reject a null result")
	_, err = newUnavailableServerExchange(t).SimulatePortfolio(t.Context(), testSimulatePortfolioRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "SimulatePortfolio should return the request failure")
}

func TestSimulatePortfolioRequestMarshalJSON(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(&SimulatePortfolioRequest{Currency: currency.BTC})
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{"currency":"BTC"}`, string(encoded), "SimulatePortfolioRequest should leave out unset positions, so Deribit adds them to the account's")
	addPositions := false
	encoded, err = json.Marshal(&SimulatePortfolioRequest{Currency: currency.BTC, AddPositions: &addPositions, SimulatedPositions: map[string]float64{mockPositionInstrument: -1}})
	require.NoError(t, err, "Marshal must not error with simulated positions alone")
	assert.JSONEq(t, `{"currency":"BTC","add_positions":false,"simulated_positions":{"BTC-PERPETUAL":-1}}`, string(encoded), "SimulatePortfolioRequest should send a false add_positions and the positions as an object")
}

func TestToggleNotificationsFromSubaccount(t *testing.T) {
	t.Parallel()
	err := e.ToggleNotificationsFromSubaccount(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ToggleNotificationsFromSubaccount must reject a nil request")
	err = e.ToggleNotificationsFromSubaccount(t.Context(), &ToggleNotificationsFromSubaccountRequest{State: true})
	require.ErrorIs(t, err, errSubaccountIDRequired, "ToggleNotificationsFromSubaccount must reject an empty subaccount ID")

	arg := &ToggleNotificationsFromSubaccountRequest{SubaccountID: mockAccountSubaccountID, State: true}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		err := e.ToggleNotificationsFromSubaccount(t.Context(), &ToggleNotificationsFromSubaccountRequest{SubaccountID: liveForeignID, State: true})
		requireRefusedOnMerits(t, err, "ToggleNotificationsFromSubaccount")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.ToggleNotificationsFromSubaccount(t.Context(), arg), "ToggleNotificationsFromSubaccount must not error")
	})

	err = newUnavailableServerExchange(t).ToggleNotificationsFromSubaccount(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "ToggleNotificationsFromSubaccount should return the request failure")
}

func TestToggleSubaccountLogin(t *testing.T) {
	t.Parallel()
	err := e.ToggleSubaccountLogin(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ToggleSubaccountLogin must reject a nil request")
	err = e.ToggleSubaccountLogin(t.Context(), &ToggleSubaccountLoginRequest{State: SubaccountLoginEnable})
	require.ErrorIs(t, err, errSubaccountIDRequired, "ToggleSubaccountLogin must reject an empty subaccount ID")
	for _, state := range []string{"", "true", "Enable"} {
		t.Run("state "+subtestName(state), func(t *testing.T) {
			t.Parallel()
			err := e.ToggleSubaccountLogin(t.Context(), &ToggleSubaccountLoginRequest{SubaccountID: mockAccountSubaccountID, State: state})
			assert.ErrorIsf(t, err, errInvalidSubaccountLoginState, "ToggleSubaccountLogin should reject the undocumented state %q", state)
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := testToggleSubaccountLoginRequest(t)
		err := e.ToggleSubaccountLogin(t.Context(), arg)
		skipLiveIfSecurityKeyChallenged(t, err)
		require.NoError(t, err, "ToggleSubaccountLogin must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.ToggleSubaccountLogin(t.Context(), testToggleSubaccountLoginRequest(t)), "ToggleSubaccountLogin must not error")
	})

	testSentRequests(t, withoutResult((*Exchange).ToggleSubaccountLogin), withoutResult(WebsocketAPI.ToggleSubaccountLogin), `"ok"`, []sentRequest[ToggleSubaccountLoginRequest]{
		{"enabling the login", &ToggleSubaccountLoginRequest{SubaccountID: 7, State: "enable"}, `private/toggle_subaccount_login {"sid":7,"state":"enable"}`},
		{"disabling the login", &ToggleSubaccountLoginRequest{SubaccountID: 7, State: "disable"}, `private/toggle_subaccount_login {"sid":7,"state":"disable"}`},
	})

	arg := &ToggleSubaccountLoginRequest{SubaccountID: mockAccountSubaccountID, State: SubaccountLoginEnable}
	err = newUnavailableServerExchange(t).ToggleSubaccountLogin(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "ToggleSubaccountLogin should return the request failure")
}

func TestGetAnnouncements(t *testing.T) {
	t.Parallel()
	_, err := e.GetAnnouncements(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAnnouncements must reject a nil request")

	result, err := e.GetAnnouncements(t.Context(), testAnnouncementsRequest())
	require.NoError(t, err, "GetAnnouncements must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, testAnnouncements(), result, "GetAnnouncements should decode every field")
	} else {
		require.Len(t, result, mockAnnouncementsCount, "GetAnnouncements must return the announcements asked for")
		assert.False(t, result[0].PublicationTimestamp.Time().After(time.UnixMilli(mockAnnouncementsStartTime)), "GetAnnouncements should return announcements published up to the start time")
	}

	_, err = newUnavailableServerExchange(t).GetAnnouncements(t.Context(), testAnnouncementsRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAnnouncements should return the request failure")
}

func TestGetAnnouncementsParamsMarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		params *GetAnnouncementsParams
		exp    string
	}{
		{name: "unset params left out", params: &GetAnnouncementsParams{GetAnnouncementsRequest: &GetAnnouncementsRequest{}}, exp: `{}`},
		{
			name:   "count and start time",
			params: &GetAnnouncementsParams{GetAnnouncementsRequest: testAnnouncementsRequest(), StartTimestamp: mockAnnouncementsStartTime},
			exp:    `{"count":1,"start_timestamp":1791800000000}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			encoded, err := json.Marshal(tc.params)
			require.NoError(t, err, "Marshal must not error")
			assert.JSONEq(t, tc.exp, string(encoded), "GetAnnouncementsParams should send the start time once, in Unix milliseconds, and leave out unset params")
		})
	}
}
