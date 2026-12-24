package engine

import (
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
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

func TestCheckWhitelist(t *testing.T) {
	t.Parallel()
	const address = "rExampleDepositAddress"
	addressError := withdraw.ErrStrAddressNotWhiteListed.Error() + ": no whitelisted portfolio address has "
	entry := portfolio.Address{Address: address, AddressTag: "1337", CoinType: currency.XRP, WhiteListed: true, SupportedExchanges: "Binance, Kraken"}
	with := func(change func(*portfolio.Address)) portfolio.Address {
		changed := entry
		change(&changed)
		return changed
	}
	for _, tc := range []struct {
		name      string
		addresses []portfolio.Address
		exchange  string
		coin      currency.Code
		tag       string
		err       string
	}{
		{name: "one address matches everything", addresses: []portfolio.Address{entry}, exchange: "kraken", coin: currency.XRP, tag: "1337"},
		{
			name:      "the second address matches everything",
			addresses: []portfolio.Address{with(func(a *portfolio.Address) { a.SupportedExchanges = "Gate" }), entry},
			exchange:  "Binance", coin: currency.XRP, tag: "1337",
		},
		{name: "another tag", addresses: []portfolio.Address{entry}, exchange: "Binance", coin: currency.XRP, tag: "1338", err: addressError + `coin type XRP, address "rExampleDepositAddress" and address tag "1338"`},
		{name: "no tag", addresses: []portfolio.Address{entry}, exchange: "Binance", coin: currency.XRP, err: addressError + `coin type XRP, address "rExampleDepositAddress" and address tag ""`},
		{name: "another coin", addresses: []portfolio.Address{entry}, exchange: "Binance", coin: currency.XLM, tag: "1337", err: addressError + `coin type XLM, address "rExampleDepositAddress" and address tag "1337"`},
		{
			name: "an exchange whose name starts with a listed one", addresses: []portfolio.Address{entry}, exchange: "BinanceUS", coin: currency.XRP, tag: "1337",
			err: withdraw.ErrStrExchangeNotSupportedByAddress.Error() + `: the whitelisted portfolio address must have "BinanceUS" in its supported exchanges`,
		},
		{
			name: "an exchange listed only by an address that is not whitelisted",
			addresses: []portfolio.Address{
				with(func(a *portfolio.Address) { a.SupportedExchanges = "Kraken" }),
				with(func(a *portfolio.Address) { a.WhiteListed = false }),
			},
			exchange: "Binance", coin: currency.XRP, tag: "1337",
			err: withdraw.ErrStrExchangeNotSupportedByAddress.Error() + `: the whitelisted portfolio address must have "Binance" in its supported exchanges`,
		},
		{
			name: "an exchange listed only for another tag",
			addresses: []portfolio.Address{
				with(func(a *portfolio.Address) { a.SupportedExchanges = "Kraken" }),
				with(func(a *portfolio.Address) { a.AddressTag = "1338" }),
			},
			exchange: "Binance", coin: currency.XRP, tag: "1337",
			err: withdraw.ErrStrExchangeNotSupportedByAddress.Error() + `: the whitelisted portfolio address must have "Binance" in its supported exchanges`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pm, err := setupPortfolioManager(NewExchangeManager(), 0, &portfolio.Base{Addresses: tc.addresses})
			require.NoError(t, err, "setupPortfolioManager must not error")
			pm.started.Store(true)
			m := &WithdrawManager{portfolioManager: pm}
			err = m.checkWhitelist(&withdraw.Request{Exchange: tc.exchange, Currency: tc.coin, Type: withdraw.Crypto, Crypto: withdraw.CryptoRequest{Address: address, AddressTag: tc.tag}})
			if tc.err == "" {
				require.NoError(t, err, "checkWhitelist must not error")
				return
			}
			require.EqualError(t, err, tc.err, "checkWhitelist must say what the portfolio address needs")
		})
	}

	t.Run("nil portfolio manager", func(t *testing.T) {
		t.Parallel()
		m := &WithdrawManager{portfolioManager: (*portfolioManager)(nil)}
		require.ErrorIs(t, m.checkWhitelist(&withdraw.Request{Currency: currency.XRP}), withdraw.ErrStrAddressNotWhiteListed, "checkWhitelist must return the expected error")
	})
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
	assert.Equal(t, strings.ToLower(testExchange), recorded.Exchange.Name, "GetEventByUUID should name the exchange the withdrawal was submitted to")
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
