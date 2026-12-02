package engine

import (
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	dbexchange "github.com/thrasher-corp/gocryptotrader/database/repository/exchange"
	dbwithdraw "github.com/thrasher-corp/gocryptotrader/database/repository/withdraw"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/okx"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/portfolio"
	"github.com/thrasher-corp/gocryptotrader/portfolio/banking"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
)

const (
	withdrawManagerTestExchangeName = "okx"
)

func withdrawManagerTestHelper(t *testing.T) (*ExchangeManager, *portfolioManager) {
	t.Helper()
	em := NewExchangeManager()
	b := new(okx.Exchange)
	require.NoError(t, testexch.Setup(b), "testexch.Setup must not error")
	require.NoError(t, em.Add(b), "Add must not error")

	pm, err := setupPortfolioManager(em, 0, &portfolio.Base{Addresses: []portfolio.Address{}})
	if err != nil {
		t.Fatal(err)
	}

	return em, pm
}

func TestSubmitWithdrawal(t *testing.T) {
	t.Parallel()
	em, pm := withdrawManagerTestHelper(t)
	m, err := SetupWithdrawManager(em, pm, false)
	require.NoError(t, err, "SetupWithdrawManager must not error")
	bank := banking.Account{
		Enabled:             true,
		ID:                  "test-bank-01",
		BankName:            "Test Bank",
		BankAddress:         "42 Bank Street",
		BankPostalCode:      "13337",
		BankPostalCity:      "Satoshiville",
		BankCountry:         "Japan",
		AccountName:         "Satoshi Nakamoto",
		AccountNumber:       "0234",
		BSBNumber:           "123456",
		SWIFTCode:           "91272837",
		IBAN:                "98218738671897",
		SupportedCurrencies: "AUD,USD",
		SupportedExchanges:  "Binance",
	}

	banking.AppendAccounts(bank)

	req := &withdraw.Request{
		Exchange:    withdrawManagerTestExchangeName,
		Currency:    currency.AUD,
		Description: withdrawManagerTestExchangeName,
		Amount:      1.0,
		Type:        withdraw.Fiat,
		Fiat: withdraw.FiatRequest{
			Bank: bank,
		},
	}
	_, err = m.SubmitWithdrawal(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "SubmitWithdrawal should return ErrFunctionNotSupported for a fiat withdrawal the exchange does not support")

	req.Type = withdraw.Crypto
	req.Currency = currency.BTC
	req.Crypto.Address = "1337"
	_, err = m.SubmitWithdrawal(t.Context(), req)
	assert.ErrorIs(t, err, withdraw.ErrStrAddressNotWhiteListed, "SubmitWithdrawal should refuse an address that is not whitelisted")

	var wg sync.WaitGroup
	require.NoError(t, pm.Start(t.Context(), &wg), "portfolio manager Start must not error")
	require.NoError(t, pm.AddAddress("1337", "", req.Currency, 1337), "AddAddress must not error")
	adds := pm.base.Addresses
	adds[0].WhiteListed = true

	_, err = m.SubmitWithdrawal(t.Context(), req)
	assert.ErrorIs(t, err, withdraw.ErrStrExchangeNotSupportedByAddress, "SubmitWithdrawal should refuse an address that does not list the exchange")

	adds[0].SupportedExchanges = withdrawManagerTestExchangeName
	_, err = m.SubmitWithdrawal(t.Context(), req)
	assert.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled, "SubmitWithdrawal should return ErrAuthenticationSupportNotEnabled for an exchange without authenticated API support")

	_, err = m.SubmitWithdrawal(t.Context(), nil)
	assert.ErrorIs(t, err, withdraw.ErrRequestCannotBeNil, "SubmitWithdrawal should refuse a nil request")

	m.isDryRun = true
	_, err = m.SubmitWithdrawal(t.Context(), req)
	assert.NoError(t, err, "SubmitWithdrawal should not error in dry run mode")
}

func TestWithdrawEventByID(t *testing.T) {
	t.Parallel()
	em, pm := withdrawManagerTestHelper(t)
	m, err := SetupWithdrawManager(em, pm, false)
	require.NoError(t, err, "SetupWithdrawManager must not error")
	requestID := uuid.NewV4()

	tempResp := &withdraw.Response{
		ID: requestID,
	}
	_, err = m.WithdrawalEventByID(requestID.String())
	assert.ErrorIs(t, err, ErrWithdrawRequestNotFound, "WithdrawalEventByID should report the request as not found")
	// the cause varies with ambient database state, so match the wrapping
	var wrapped interface{ Unwrap() []error }
	require.ErrorAs(t, err, &wrapped, "the repository cause must be wrapped, not just formatted in")
	assert.Len(t, wrapped.Unwrap(), 2, "both the sentinel and the repository cause should be retained")

	withdraw.Cache.Add(requestID.String(), tempResp)
	t.Cleanup(func() {
		withdraw.Cache.Remove(requestID.String())
	})
	v, err := m.WithdrawalEventByID(requestID.String())
	require.NoError(t, err, "WithdrawalEventByID must not error when the request is cached")
	assert.NotNil(t, v, "WithdrawalEventByID should return a non-nil value when the request is cached")
}

func TestWithdrawalEventByIDAfterSubmit(t *testing.T) {
	engerino := RPCTestSetup(t)
	defer CleanRPCTest(t, engerino)
	// UUIDByName would otherwise return exchange IDs cached from an earlier test's database
	dbexchange.ResetExchangeCache()
	t.Cleanup(dbexchange.ResetExchangeCache)
	exch, err := engerino.ExchangeManager.GetExchangeByName(testExchange)
	require.NoError(t, err, "GetExchangeByName must not error")
	em := NewExchangeManager()
	require.NoError(t, em.Add(fExchange{IBotExchange: exch}), "Add must not error")
	m, err := SetupWithdrawManager(em, nil, true)
	require.NoError(t, err, "SetupWithdrawManager must not error")

	resp, err := m.SubmitWithdrawal(t.Context(), &withdraw.Request{
		Exchange: testExchange,
		Currency: currency.BTC,
		Amount:   1,
		Type:     withdraw.Crypto,
		Crypto:   withdraw.CryptoRequest{Address: "1337"},
	})
	require.NoError(t, err, "SubmitWithdrawal must not error")
	t.Cleanup(func() { withdraw.Cache.Remove(resp.ID.String()) })
	resp.RequestDetails.Description = "edited by the caller"

	recorded, err := dbwithdraw.GetEventByUUID(resp.ID.String())
	require.NoError(t, err, "GetEventByUUID must find the submitted withdrawal")
	got, err := m.WithdrawalEventByID(resp.ID.String())
	require.NoError(t, err, "WithdrawalEventByID must find the submitted withdrawal")
	assert.Equal(t, recorded, got, "WithdrawalEventByID should report the withdrawal as the database recorded it")

	require.NoError(t, database.DB.SQL.Close(), "closing the database must not error")
	for range 2 {
		got, err = m.WithdrawalEventByID(resp.ID.String())
		require.NoError(t, err, "WithdrawalEventByID must answer a looked-up withdrawal from the cache without the database")
		assert.Equal(t, recorded, got, "WithdrawalEventByID should report the cached withdrawal as the database recorded it")
	}
}

func TestWithdrawalEventByExchange(t *testing.T) {
	t.Parallel()
	em, pm := withdrawManagerTestHelper(t)
	m, err := SetupWithdrawManager(em, pm, false)
	if err != nil {
		t.Fatal(err)
	}

	_, err = (*WithdrawManager)(nil).WithdrawalEventByExchange("xxx", 0)
	assert.ErrorIs(t, err, ErrNilSubsystem)

	_, err = m.WithdrawalEventByExchange("xxx", 0)
	assert.ErrorIs(t, err, ErrExchangeNotFound)
}

func TestWithdrawEventByDate(t *testing.T) {
	t.Parallel()
	em, pm := withdrawManagerTestHelper(t)
	m, err := SetupWithdrawManager(em, pm, false)
	if err != nil {
		t.Fatal(err)
	}

	_, err = (*WithdrawManager)(nil).WithdrawEventByDate("xxx", time.Now(), time.Now(), 1)
	assert.ErrorIs(t, err, ErrNilSubsystem)

	_, err = m.WithdrawEventByDate("xxx", time.Now(), time.Now(), 1)
	assert.ErrorIs(t, err, ErrExchangeNotFound)
}

func TestWithdrawalEventByExchangeID(t *testing.T) {
	t.Parallel()
	em, _ := withdrawManagerTestHelper(t)
	m, err := SetupWithdrawManager(em, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	_, err = (*WithdrawManager)(nil).WithdrawalEventByExchangeID("xxx", "xxx")
	assert.ErrorIs(t, err, ErrNilSubsystem)

	_, err = m.WithdrawalEventByExchangeID("xxx", "xxx")
	assert.ErrorIs(t, err, ErrExchangeNotFound)
}
