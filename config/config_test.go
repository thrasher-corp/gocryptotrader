package config

import (
	"bytes"
	"cmp"
	"errors"
	"io"
	stdlog "log"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/file"
	"github.com/thrasher-corp/gocryptotrader/communications/base"
	"github.com/thrasher-corp/gocryptotrader/config/versions"
	migration "github.com/thrasher-corp/gocryptotrader/config/versions/v24"
	krakenmigration "github.com/thrasher-corp/gocryptotrader/config/versions/v25"
	"github.com/thrasher-corp/gocryptotrader/connchecker"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/configversion"
	"github.com/thrasher-corp/gocryptotrader/log"
	"github.com/thrasher-corp/gocryptotrader/portfolio"
	"github.com/thrasher-corp/gocryptotrader/portfolio/banking"
)

const (
	testFakeExchangeName = "Stampbit"
	testPair             = "BTC-USD"
	testString           = "test"
	bfx                  = "Bitfinex"
)

type failingWriter struct{}

func (f failingWriter) Write(_ []byte) (int, error) {
	return 0, io.ErrClosedPipe
}

type noopWriteCloser struct{}

func (n noopWriteCloser) Write(p []byte) (int, error) {
	return len(p), nil
}

func (n noopWriteCloser) Close() error {
	return nil
}

type closeErrorWriteCloser struct{}

func (e closeErrorWriteCloser) Write(p []byte) (int, error) {
	return len(p), nil
}

func (e closeErrorWriteCloser) Close() error {
	return io.ErrClosedPipe
}

func TestMain(m *testing.M) {
	scryptCost = 1 << 10
	os.Exit(m.Run())
}

func TestGetNonExistentDefaultFilePathDoesNotCreateDefaultDir(t *testing.T) {
	dir := common.GetDefaultDataDir(runtime.GOOS)
	if file.Exists(dir) {
		t.Skip("The default directory already exists before running the test")
	}
	if _, _, err := GetFilePath(""); err != nil {
		t.Fatal(err)
	}
	if file.Exists(dir) {
		t.Fatalf("The target directory was created in %s", dir)
	}
}

func TestGetCurrencyConfig(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Currency: currency.Config{
			ForeignExchangeUpdateDuration: time.Second,
		},
	}
	cCFG := cfg.GetCurrencyConfig()
	if cCFG.ForeignExchangeUpdateDuration != cfg.Currency.ForeignExchangeUpdateDuration {
		t.Error("did not retrieve correct currency config")
	}
}

func TestGetClientBankAccounts(t *testing.T) {
	t.Parallel()
	cfg := &Config{BankAccounts: []banking.Account{
		{
			SupportedCurrencies: "USD",
			SupportedExchanges:  "Kraken",
		},
	}}

	_, err := cfg.GetClientBankAccounts("Kraken", "USD")
	if err != nil {
		t.Error("GetExchangeBankAccounts error", err)
	}
	_, err = cfg.GetClientBankAccounts("noob exchange", "USD")
	if err == nil {
		t.Fatal("error cannot be nil")
	}
}

func TestGetExchangeBankAccounts(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Exchanges: []Exchange{{
			Name:    bfx,
			Enabled: true,
			BankAccounts: []banking.Account{
				{
					SupportedCurrencies: "USD",
					SupportedExchanges:  bfx,
				},
			},
		}},
	}
	_, err := cfg.GetExchangeBankAccounts(bfx, "", "USD")
	require.NoError(t, err)
	_, err = cfg.GetExchangeBankAccounts("Not an exchange", "", "Not a currency")
	require.ErrorIs(t, err, ErrExchangeNotFound)
}

func TestCheckBankAccountConfig(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		BankAccounts: []banking.Account{
			{
				Enabled: true,
			},
		},
	}

	cfg.CheckBankAccountConfig()
	if cfg.BankAccounts[0].Enabled {
		t.Error("validation should have changed it to false")
	}
	cfg.BankAccounts[0] = banking.Account{
		Enabled:             true,
		ID:                  "1337",
		BankName:            "1337",
		BankAddress:         "1337",
		BankPostalCode:      "1337",
		BankPostalCity:      "1337",
		BankCountry:         "1337",
		AccountName:         "1337",
		AccountNumber:       "1337",
		SWIFTCode:           "1337",
		IBAN:                "1337",
		BSBNumber:           "1337",
		BankCode:            1337,
		SupportedCurrencies: "1337",
		SupportedExchanges:  "1337",
	}
	cfg.CheckBankAccountConfig()
	if !cfg.BankAccounts[0].Enabled {
		t.Error("validation should have not have changed result")
	}
}

func TestUpdateExchangeBankAccounts(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Exchanges: []Exchange{
			{
				Name:    bfx,
				Enabled: true,
			},
		},
	}
	b := []banking.Account{{Enabled: false}}
	err := cfg.UpdateExchangeBankAccounts(bfx, b)
	if err != nil {
		t.Error("UpdateExchangeBankAccounts error", err)
	}
	var count int
	for i := range cfg.Exchanges {
		if cfg.Exchanges[i].Name == bfx {
			if !cfg.Exchanges[i].BankAccounts[0].Enabled {
				count++
			}
		}
	}
	if count != 1 {
		t.Error("UpdateExchangeBankAccounts error")
	}

	err = cfg.UpdateExchangeBankAccounts("Not an exchange", b)
	if err == nil {
		t.Error("UpdateExchangeBankAccounts, no error returned for invalid exchange")
	}
}

func TestUpdateClientBankAccounts(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		BankAccounts: []banking.Account{
			{
				BankName:      testString,
				AccountNumber: "1337",
			},
		},
	}
	b := banking.Account{Enabled: false, BankName: testString, AccountNumber: "1337"}
	err := cfg.UpdateClientBankAccounts(&b)
	if err != nil {
		t.Error("UpdateClientBankAccounts error", err)
	}

	err = cfg.UpdateClientBankAccounts(&banking.Account{})
	if err == nil {
		t.Error("UpdateClientBankAccounts error")
	}

	var count int
	for _, bank := range cfg.BankAccounts {
		if bank.BankName == b.BankName {
			if !bank.Enabled {
				count++
			}
		}
	}
	if count != 1 {
		t.Error("UpdateClientBankAccounts error")
	}
}

func TestCheckClientBankAccounts(t *testing.T) {
	t.Parallel()
	cfg := &Config{}
	cfg.CheckClientBankAccounts()
	if len(cfg.BankAccounts) == 0 {
		t.Error("expected a placeholder account")
	}
	cfg.BankAccounts = nil
	cfg.BankAccounts = []banking.Account{
		{
			Enabled: true,
		},
	}

	cfg.CheckClientBankAccounts()
	if cfg.BankAccounts[0].Enabled {
		t.Error("unexpected result")
	}

	b := banking.Account{
		Enabled:             true,
		BankName:            "Commonwealth Bank of Awesome",
		BankAddress:         "123 Fake Street",
		BankPostalCode:      "1337",
		BankPostalCity:      "Satoshiville",
		BankCountry:         "Genesis",
		AccountName:         "Satoshi Nakamoto",
		AccountNumber:       "1231006505",
		SupportedCurrencies: "USD",
	}
	cfg.BankAccounts = []banking.Account{b}
	cfg.CheckClientBankAccounts()
	if cfg.BankAccounts[0].Enabled ||
		cfg.BankAccounts[0].SupportedExchanges != "ALL" {
		t.Error("unexpected result")
	}

	// AU based bank, with no BSB number (required for domestic and international
	// transfers)
	b.SupportedCurrencies = "AUD"
	b.SWIFTCode = "BACXSI22"
	cfg.BankAccounts = []banking.Account{b}
	cfg.CheckClientBankAccounts()
	if cfg.BankAccounts[0].Enabled {
		t.Error("unexpected result")
	}

	// Valid AU bank
	b.BSBNumber = "061337"
	cfg.BankAccounts = []banking.Account{b}
	cfg.CheckClientBankAccounts()
	if !cfg.BankAccounts[0].Enabled {
		t.Error("unexpected result")
	}

	// Valid SWIFT/IBAN compliant bank
	b.Enabled = true
	b.IBAN = "SI56290000170073837"
	b.SWIFTCode = "BACXSI22"
	cfg.BankAccounts = []banking.Account{b}
	cfg.CheckClientBankAccounts()
	if !cfg.BankAccounts[0].Enabled {
		t.Error("unexpected result")
	}
}

func TestPurgeExchangeCredentials(t *testing.T) {
	t.Parallel()
	var c Config
	c.Exchanges = []Exchange{
		{
			Name: testString,
			API: APIConfig{
				AuthenticatedSupport:          true,
				AuthenticatedWebsocketSupport: true,
				CredentialsValidator: &APICredentialsValidatorConfig{
					RequiresKey:      true,
					RequiresSecret:   true,
					RequiresClientID: true,
				},
				Credentials: APICredentialsConfig{
					Key:       "asdf123",
					Secret:    "secretp4ssw0rd",
					ClientID:  "1337",
					OTPSecret: "otp",
					PEMKey:    "aaa",
				},
			},
		},
		{
			Name: "test123",
			API: APIConfig{
				CredentialsValidator: &APICredentialsValidatorConfig{
					RequiresKey: true,
				},
				Credentials: APICredentialsConfig{
					Key:    "asdf",
					Secret: DefaultAPISecret,
				},
			},
		},
	}

	c.PurgeExchangeAPICredentials()

	exchCfg, err := c.GetExchangeConfig(testString)
	if err != nil {
		t.Error(err)
	}

	if exchCfg.API.Credentials.Key != DefaultAPIKey &&
		exchCfg.API.Credentials.ClientID != DefaultAPIClientID &&
		exchCfg.API.Credentials.Secret != DefaultAPISecret &&
		exchCfg.API.Credentials.OTPSecret != "" &&
		exchCfg.API.Credentials.PEMKey != "" {
		t.Error("unexpected values")
	}

	exchCfg, err = c.GetExchangeConfig("test123")
	if err != nil {
		t.Error(err)
	}

	if exchCfg.API.Credentials.Key != "asdf" {
		t.Error("unexpected values")
	}
}

func TestGetCommunicationsConfig(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Communications: base.CommunicationsConfig{
			SlackConfig: base.SlackConfig{Name: "hellomoto"},
		},
	}
	cCFG := cfg.GetCommunicationsConfig()
	if cCFG.SlackConfig.Name != cfg.Communications.SlackConfig.Name {
		t.Error("failed to retrieve config")
	}
}

func TestUpdateCommunicationsConfig(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Communications: base.CommunicationsConfig{
			SlackConfig: base.SlackConfig{Name: "hellomoto"},
		},
	}
	cfg.UpdateCommunicationsConfig(&base.CommunicationsConfig{SlackConfig: base.SlackConfig{Name: testString}})
	if cfg.Communications.SlackConfig.Name != testString {
		t.Error("UpdateCommunicationsConfig LoadConfig error")
	}
}

func TestGetCryptocurrencyProviderConfig(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Currency: currency.Config{
			CryptocurrencyProvider: currency.Provider{
				Name: "hellomoto",
			},
		},
	}
	cCFG := cfg.GetCryptocurrencyProviderConfig()
	if cCFG.Name != cfg.Currency.CryptocurrencyProvider.Name {
		t.Error("failed to retrieve config")
	}
}

func TestUpdateCryptocurrencyProviderConfig(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Currency: currency.Config{
			CryptocurrencyProvider: currency.Provider{
				Name: "hellomoto",
			},
		},
	}
	cfg.UpdateCryptocurrencyProviderConfig(currency.Provider{Name: "SERIOUS TESTING PROCEDURE!"})
	if cfg.Currency.CryptocurrencyProvider.Name != "SERIOUS TESTING PROCEDURE!" {
		t.Error("UpdateCurrencyProviderConfig LoadConfig error")
	}
}

func TestCheckCommunicationsConfig(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Communications: base.CommunicationsConfig{},
	}
	cfg.CheckCommunicationsConfig()
	if cfg.Communications.SlackConfig.Name != "Slack" ||
		cfg.Communications.SMSGlobalConfig.Name != "SMSGlobal" ||
		cfg.Communications.SMTPConfig.Name != "SMTP" ||
		cfg.Communications.TelegramConfig.Name != "Telegram" {
		t.Error("CheckCommunicationsConfig unexpected data:",
			cfg.Communications)
	}

	cfg.SMS = &base.SMSGlobalConfig{}
	cfg.Communications.SMSGlobalConfig.Name = ""
	cfg.CheckCommunicationsConfig()
	if cfg.Communications.SMSGlobalConfig.Password != testString {
		t.Error("incorrect password")
	}

	cfg.SMS.Contacts = append(cfg.SMS.Contacts, base.SMSContact{
		Name:    "Bobby",
		Number:  "4321",
		Enabled: false,
	})
	cfg.Communications.SMSGlobalConfig.Name = ""
	cfg.CheckCommunicationsConfig()
	if cfg.Communications.SMSGlobalConfig.Contacts[0].Name != "Bobby" {
		t.Error("incorrect name")
	}

	cfg.Communications.SMSGlobalConfig.From = ""
	cfg.CheckCommunicationsConfig()
	if cfg.Communications.SMSGlobalConfig.From != cfg.Name {
		t.Error("CheckCommunicationsConfig From value should have been set to the config name")
	}

	cfg.Communications.SMSGlobalConfig.From = "aaaaaaaaaaaaaaaaaaa"
	cfg.CheckCommunicationsConfig()
	if cfg.Communications.SMSGlobalConfig.From != "aaaaaaaaaaa" {
		t.Error("CheckCommunicationsConfig From value should have been trimmed to 11 characters")
	}

	cfg.SMS = &base.SMSGlobalConfig{}
	cfg.CheckCommunicationsConfig()
	if cfg.SMS != nil {
		t.Error("CheckCommunicationsConfig unexpected data:",
			cfg.SMS)
	}

	cfg.Communications.SlackConfig.Name = "NOT Slack"
	cfg.CheckCommunicationsConfig()

	cfg.Communications.SlackConfig.Name = "Slack"
	cfg.Communications.SlackConfig.Enabled = true
	cfg.CheckCommunicationsConfig()
	if cfg.Communications.SlackConfig.Enabled {
		t.Error("CheckCommunicationsConfig Slack is enabled when it shouldn't be.")
	}

	cfg.Communications.SlackConfig.Enabled = false
	cfg.Communications.SMSGlobalConfig.Enabled = true
	cfg.Communications.SMSGlobalConfig.Password = ""
	cfg.CheckCommunicationsConfig()
	if cfg.Communications.SlackConfig.Enabled {
		t.Error("CheckCommunicationsConfig SMSGlobal is enabled when it shouldn't be.")
	}

	cfg.Communications.SMSGlobalConfig.Enabled = false
	cfg.Communications.SMTPConfig.Enabled = true
	cfg.Communications.SMTPConfig.AccountPassword = ""
	cfg.CheckCommunicationsConfig()
	if cfg.Communications.SlackConfig.Enabled {
		t.Error("CheckCommunicationsConfig SMTPConfig is enabled when it shouldn't be.")
	}

	cfg.Communications.SMTPConfig.Enabled = false
	cfg.Communications.TelegramConfig.Enabled = true
	cfg.Communications.TelegramConfig.VerificationToken = ""
	cfg.CheckCommunicationsConfig()
	if cfg.Communications.TelegramConfig.Enabled {
		t.Error("CheckCommunicationsConfig TelegramConfig is enabled when it shouldn't be.")
	}
}

func TestGetExchangeAssetTypes(t *testing.T) {
	t.Parallel()
	var c Config
	_, err := c.GetExchangeAssetTypes("void")
	if err == nil {
		t.Error("err should have been thrown on a non-existent exchange")
	}

	c.Exchanges = append(c.Exchanges,
		Exchange{
			Name: testFakeExchangeName,
			CurrencyPairs: &currency.PairsManager{
				Pairs: map[asset.Item]*currency.PairStore{
					asset.Spot:    new(currency.PairStore),
					asset.Futures: new(currency.PairStore),
				},
			},
		},
	)

	var assets asset.Items
	assets, err = c.GetExchangeAssetTypes(testFakeExchangeName)
	if err != nil {
		t.Error(err)
	}

	if !assets.Contains(asset.Spot) || !assets.Contains(asset.Futures) {
		t.Error("unexpected results")
	}

	c.Exchanges[0].CurrencyPairs = nil
	_, err = c.GetExchangeAssetTypes(testFakeExchangeName)
	if err == nil {
		t.Error("Expected error from nil currency pair")
	}
}

func TestSupportsExchangeAssetType(t *testing.T) { //nolint:tparallel // The cases run in turn on one config, changed between them, so each case also covers what earlier queries left on it
	t.Parallel()
	var c Config
	t.Run("non-existent exchange", func(t *testing.T) {
		assert.ErrorIs(t, c.SupportsExchangeAssetType("void", asset.Spot), ErrExchangeNotFound, "SupportsExchangeAssetType should error for a non-existent exchange")
	})

	c.Exchanges = append(c.Exchanges, Exchange{
		Name:          testFakeExchangeName,
		CurrencyPairs: &currency.PairsManager{Pairs: map[asset.Item]*currency.PairStore{asset.Spot: new(currency.PairStore)}},
	})
	t.Run("supported asset", func(t *testing.T) {
		assert.NoError(t, c.SupportsExchangeAssetType(testFakeExchangeName, asset.Spot), "SupportsExchangeAssetType should accept a supported asset")
	})
	t.Run("invalid asset", func(t *testing.T) {
		assert.ErrorContains(t, c.SupportsExchangeAssetType(testFakeExchangeName, asset.Empty), "invalid asset type", "SupportsExchangeAssetType should error for an invalid asset")
	})
	t.Run("asset the exchange does not support", func(t *testing.T) {
		assert.ErrorContains(t, c.SupportsExchangeAssetType(testFakeExchangeName, asset.Futures), "unsupported asset type futures", "SupportsExchangeAssetType should error for an asset the exchange does not support")
	})

	c.Exchanges[0].CurrencyPairs = nil
	t.Run("pair manager removed", func(t *testing.T) {
		assert.ErrorIs(t, c.SupportsExchangeAssetType(testFakeExchangeName, asset.Spot), errPairsManagerIsNil, "SupportsExchangeAssetType should error without a pair manager")
	})
}

func TestSetPairs(t *testing.T) {
	t.Parallel()
	var c Config
	pairs := currency.Pairs{
		currency.NewBTCUSD(),
		currency.NewPair(currency.BTC, currency.EUR),
	}

	err := c.SetPairs("asdf", asset.Spot, true, nil)
	if err == nil {
		t.Error("Expected error from nil pairs")
	}

	err = c.SetPairs("asdf", asset.Spot, true, pairs)
	if err == nil {
		t.Error("Expected error from non-existent exchange")
	}

	c.Exchanges = append(c.Exchanges,
		Exchange{
			Name: testFakeExchangeName,
		},
	)

	err = c.SetPairs(testFakeExchangeName, asset.Index, true, pairs)
	if err == nil {
		t.Error("Expected error from non initialised pair manager")
	}

	c.Exchanges[0].CurrencyPairs = &currency.PairsManager{
		Pairs: map[asset.Item]*currency.PairStore{
			asset.Spot: new(currency.PairStore),
		},
	}

	err = c.SetPairs(testFakeExchangeName, asset.Index, true, pairs)
	if err == nil {
		t.Error("Expected error from non supported asset type")
	}

	err = c.SetPairs(testFakeExchangeName, asset.Spot, true, pairs)
	if err != nil {
		t.Error(err)
	}
}

func TestGetCurrencyPairConfig(t *testing.T) {
	t.Parallel()
	var c Config
	_, err := c.GetCurrencyPairConfig("asdfg", asset.Spot)
	if err == nil {
		t.Error("Expected error with non-existent exchange")
	}

	c.Exchanges = append(c.Exchanges,
		Exchange{
			Name: testFakeExchangeName,
		},
	)

	_, err = c.GetCurrencyPairConfig(testFakeExchangeName, asset.Index)
	if err == nil {
		t.Error("Expected error with nil currency pair store")
	}

	pm := &currency.PairsManager{
		Pairs: map[asset.Item]*currency.PairStore{
			asset.Spot: {
				RequestFormat: &currency.PairFormat{
					Uppercase: false,
					Delimiter: "_",
				},
				ConfigFormat: &currency.PairFormat{
					Uppercase: true,
					Delimiter: "~",
				},
			},
		},
	}

	c.Exchanges[0].CurrencyPairs = pm
	_, err = c.GetCurrencyPairConfig(testFakeExchangeName, asset.Index)
	if err == nil {
		t.Error("Expected error with unsupported asset")
	}

	var p *currency.PairStore
	p, err = c.GetCurrencyPairConfig(testFakeExchangeName, asset.Spot)
	if err != nil {
		t.Error(err)
	}

	if p.RequestFormat.Delimiter != "_" ||
		p.RequestFormat.Uppercase ||
		!p.ConfigFormat.Uppercase ||
		p.ConfigFormat.Delimiter != "~" {
		t.Error("unexpected values")
	}
}

func TestCheckPairConfigFormats(t *testing.T) {
	var c Config
	if err := c.CheckPairConfigFormats("non-existent"); err == nil {
		t.Error("non-existent exchange should throw an error")
	}
	// Test nil pair store
	c.Exchanges = append(c.Exchanges,
		Exchange{
			Name: testFakeExchangeName,
		},
	)

	if err := c.CheckPairConfigFormats(testFakeExchangeName); err == nil {
		t.Error("nil pair store should return an error")
	}

	c.Exchanges[0].CurrencyPairs = &currency.PairsManager{
		Pairs: map[asset.Item]*currency.PairStore{
			asset.Spot:    {},
			asset.Futures: {},
		},
	}
	if err := c.CheckPairConfigFormats(testFakeExchangeName); err == nil {
		t.Error("error cannot be nil")
	}

	c.Exchanges[0].CurrencyPairs = &currency.PairsManager{
		Pairs: map[asset.Item]*currency.PairStore{
			asset.Spot: {
				RequestFormat: &currency.EMPTYFORMAT,
				ConfigFormat:  &currency.EMPTYFORMAT,
			},
			asset.Futures: {
				RequestFormat: &currency.EMPTYFORMAT,
				ConfigFormat:  &currency.EMPTYFORMAT,
			},
		},
	}
	if err := c.CheckPairConfigFormats(testFakeExchangeName); err != nil {
		t.Error("nil pairs should be okay to continue")
	}
	avail, err := currency.NewPairDelimiter(testPair, "-")
	if err != nil {
		t.Fatal(err)
	}
	enabled, err := currency.NewPairDelimiter("BTC~USD", "~")
	if err != nil {
		t.Fatal(err)
	}
	c.Exchanges[0].CurrencyPairs.Pairs = map[asset.Item]*currency.PairStore{
		asset.Spot: {
			RequestFormat: &currency.PairFormat{
				Uppercase: false,
				Delimiter: "_",
			},
			ConfigFormat: &currency.PairFormat{
				Uppercase: true,
				Delimiter: "~",
			},
			Available: currency.Pairs{
				avail,
			},
			Enabled: currency.Pairs{
				enabled,
			},
		},
	}

	assert.ErrorContains(t, c.CheckPairConfigFormats(testFakeExchangeName), "does not contain delimiter", "Invalid pair delimiter should throw an error")
}

func TestCheckPairConsistency(t *testing.T) {
	t.Parallel()

	var c Config
	p1 := currency.NewPairWithDelimiter("LTC", "USD", "_")
	p2 := currency.NewPairWithDelimiter("BTC", "USD", "_")

	assert.ErrorIs(t, c.CheckPairConsistency("asdf"), ErrExchangeNotFound)

	c.Exchanges = append(c.Exchanges,
		Exchange{
			Name: testFakeExchangeName,
		},
	)

	assert.ErrorIs(t, c.CheckPairConsistency(testFakeExchangeName), errPairsManagerIsNil)

	pm := &currency.PairsManager{
		Pairs: map[asset.Item]*currency.PairStore{
			asset.Spot: {
				RequestFormat: &currency.PairFormat{
					Uppercase: false,
					Delimiter: "_",
				},
				ConfigFormat: &currency.PairFormat{
					Uppercase: true,
					Delimiter: "_",
				},
				Enabled: currency.Pairs{
					p2,
				},
			},
		},
	}
	c.Exchanges[0].CurrencyPairs = pm

	assert.NoError(t, c.CheckPairConsistency(testFakeExchangeName), "Should not error on empty available pairs")
	assert.Empty(t, pm.Pairs[asset.Spot].Enabled, "Unavailable pairs should be removed from enabled")

	// Test that enabled pair is not found in the available pairs
	pm.Pairs[asset.Spot].Available = currency.Pairs{p1}

	// LTC_USD is only found in the available pairs list and should therefore
	// be added to the enabled pairs list due to the atLeastOneEnabled code
	assert.NoError(t, c.CheckPairConsistency(testFakeExchangeName), "Should not error when adding a pair from available to enabled")
	require.Equal(t, 1, len(pm.Pairs[asset.Spot].Enabled), "One pair must be enabled")
	assert.True(t, slices.Contains(pm.Pairs[asset.Spot].Enabled, p1), "Newly enabled pair should be in Enabled")

	pm.Pairs[asset.Spot].Available = currency.Pairs{p1, p2}
	assert.NoError(t, c.CheckPairConsistency(testFakeExchangeName), "Should not error with no changes to be made")

	pm.Pairs[asset.Spot].Enabled = nil
	assert.NoError(t, c.CheckPairConsistency(testFakeExchangeName), "Should not error when adding a pair from available to enabled to fulfil atLeastOne")
	assert.NotEmpty(t, pm.Pairs[asset.Spot].Enabled, "One pair should be enabled")

	pm.Pairs[asset.Spot].Enabled = currency.Pairs{p1, p2}
	assert.NoError(t, c.CheckPairConsistency(testFakeExchangeName), "CheckPairConsistency should not error with when removing an invalid pair")

	assert.NoError(t, c.CheckPairConsistency(testFakeExchangeName), "CheckPairConsistency should not error with consistent pairs")

	pm.Pairs[asset.Spot].AssetEnabled = true
	pm.Pairs[asset.Spot].Enabled = currency.Pairs{}
	assert.NoError(t, c.CheckPairConsistency(testFakeExchangeName), "CheckPairConsistency should not error with spot asset enabled but no pairs")

	pm.Pairs[asset.Spot].AssetEnabled = true
	pm.Pairs[asset.Spot].Enabled = currency.Pairs{currency.NewPair(currency.DASH, currency.USD)}
	assert.NoError(t, c.CheckPairConsistency(testFakeExchangeName), "CheckPairConsistency should not error with spot asset enabled and enabled pairs")

	pm.Pairs[asset.Spot].AssetEnabled = false
	pm.Pairs[asset.Spot].Enabled = currency.Pairs{}
	assert.NoError(t, c.CheckPairConsistency(testFakeExchangeName), "CheckPairConsistency should not error with spot asset disabled and no enabled pairs")

	pm.Pairs[asset.Spot].Enabled = currency.Pairs{currency.NewPair(currency.DASH, currency.USD), p1, p2}
	assert.NoError(t, c.CheckPairConsistency(testFakeExchangeName), "CheckPairConsistency should not error with spot asset disabled but enabled pairs")
}

func TestSupportsPair(t *testing.T) {
	t.Parallel()
	fmt := &currency.EMPTYFORMAT
	cfg := &Config{
		Exchanges: []Exchange{
			{
				Name:    bfx,
				Enabled: true,
				CurrencyPairs: &currency.PairsManager{
					Pairs: map[asset.Item]*currency.PairStore{
						asset.Spot: {
							AssetEnabled:  true,
							Available:     []currency.Pair{currency.NewBTCUSD()},
							ConfigFormat:  fmt,
							RequestFormat: fmt,
						},
					},
				},
			},
		},
	}
	assetType := asset.Spot
	if cfg.SupportsPair("asdf",
		currency.NewBTCUSD(), assetType) {
		t.Error(
			"TestSupportsPair. Expected error from Non-existent exchange",
		)
	}

	if !cfg.SupportsPair(bfx, currency.NewBTCUSD(), assetType) {
		t.Errorf(
			"expected true",
		)
	}
}

func TestGetPairFormat(t *testing.T) {
	t.Parallel()

	var c Config
	_, err := c.GetPairFormat("meow", asset.Spot)
	assert.ErrorIs(t, err, ErrExchangeNotFound, "GetPairFormat should error for a non-existent exchange")

	c.Exchanges = append(c.Exchanges, Exchange{Name: testFakeExchangeName})
	_, err = c.GetPairFormat(testFakeExchangeName, asset.Spot)
	assert.ErrorIs(t, err, errPairsManagerIsNil, "GetPairFormat should error without a pair manager")

	c.Exchanges[0].CurrencyPairs = &currency.PairsManager{
		RequestFormat: &currency.PairFormat{Delimiter: "_"},
		ConfigFormat:  &currency.PairFormat{Uppercase: true, Delimiter: "_"},
		Pairs:         map[asset.Item]*currency.PairStore{asset.Spot: nil},
	}
	_, err = c.GetPairFormat(testFakeExchangeName, asset.Spot)
	assert.ErrorContains(t, err, "currency store is nil", "GetPairFormat should error for a nil pair store")
	assert.ErrorContains(t, err, testFakeExchangeName, "GetPairFormat's error should name the exchange")

	c.Exchanges[0].CurrencyPairs = &currency.PairsManager{
		UseGlobalFormat: true,
		RequestFormat:   &currency.PairFormat{Delimiter: "_"},
		ConfigFormat:    &currency.PairFormat{Uppercase: true, Delimiter: "_"},
		Pairs:           map[asset.Item]*currency.PairStore{asset.Spot: new(currency.PairStore)},
	}
	_, err = c.GetPairFormat(testFakeExchangeName, asset.Empty)
	assert.ErrorContains(t, err, "invalid asset type", "GetPairFormat should error for an invalid asset")
	_, err = c.GetPairFormat(testFakeExchangeName, asset.Futures)
	assert.ErrorContains(t, err, "unsupported asset type", "GetPairFormat should error for an unsupported asset")

	p, err := c.GetPairFormat(testFakeExchangeName, asset.Spot)
	require.NoError(t, err, "GetPairFormat must not error for the global format")
	assert.Equal(t, currency.PairFormat{Uppercase: true, Delimiter: "_"}, p, "GetPairFormat should return the global config format")

	c.Exchanges[0].CurrencyPairs.UseGlobalFormat = false
	_, err = c.GetPairFormat(testFakeExchangeName, asset.Spot)
	assert.ErrorIs(t, err, currency.ErrPairFormatIsNil, "GetPairFormat should error for a pair store without a config format")

	c.Exchanges[0].CurrencyPairs.Pairs = map[asset.Item]*currency.PairStore{
		asset.Spot: {ConfigFormat: &currency.PairFormat{Uppercase: true, Delimiter: "~"}},
	}
	p, err = c.GetPairFormat(testFakeExchangeName, asset.Spot)
	require.NoError(t, err, "GetPairFormat must not error for an asset's format")
	assert.Equal(t, currency.PairFormat{Uppercase: true, Delimiter: "~"}, p, "GetPairFormat should return the asset's config format")
}

func TestGetAvailablePairs(t *testing.T) {
	t.Parallel()

	var c Config
	_, err := c.GetAvailablePairs("asdf", asset.Spot)
	if err == nil {
		t.Error("Expected error from non-existent exchange")
	}

	c.Exchanges = append(c.Exchanges,
		Exchange{
			Name:          testFakeExchangeName,
			CurrencyPairs: &currency.PairsManager{},
		},
	)

	_, err = c.GetAvailablePairs(testFakeExchangeName, asset.Spot)
	if err == nil {
		t.Error("Expected error from nil pair manager")
	}

	c.Exchanges[0].CurrencyPairs.Pairs = map[asset.Item]*currency.PairStore{
		asset.Spot: {
			ConfigFormat: &currency.PairFormat{
				Delimiter: "-",
				Uppercase: true,
			},
		},
	}
	_, err = c.GetAvailablePairs(testFakeExchangeName, asset.Spot)
	if err != nil {
		t.Error("Expected error from nil pairs")
	}

	c.Exchanges[0].CurrencyPairs.Pairs[asset.Spot].Available = currency.Pairs{
		currency.NewBTCUSD(),
	}
	_, err = c.GetAvailablePairs(testFakeExchangeName, asset.Spot)
	if err != nil {
		t.Error(err)
	}
}

func TestGetEnabledPairs(t *testing.T) {
	t.Parallel()

	var c Config
	_, err := c.GetEnabledPairs("asdf", asset.Spot)
	if err == nil {
		t.Error("Expected error from non-existent exchange")
	}

	c.Exchanges = append(c.Exchanges,
		Exchange{
			Name:          testFakeExchangeName,
			CurrencyPairs: &currency.PairsManager{},
		},
	)

	_, err = c.GetEnabledPairs(testFakeExchangeName, asset.Spot)
	if err == nil {
		t.Error("Expected error from nil pair manager")
	}

	c.Exchanges[0].CurrencyPairs.Pairs = map[asset.Item]*currency.PairStore{
		asset.Spot: {
			ConfigFormat: &currency.PairFormat{
				Delimiter: "-",
				Uppercase: true,
			},
		},
	}
	_, err = c.GetEnabledPairs(testFakeExchangeName, asset.Spot)
	if err != nil {
		t.Error("nil pairs should return a nil error")
	}

	c.Exchanges[0].CurrencyPairs.Pairs[asset.Spot].Enabled = currency.Pairs{
		currency.NewBTCUSD(),
	}

	c.Exchanges[0].CurrencyPairs.Pairs[asset.Spot].Available = currency.Pairs{
		currency.NewBTCUSD(),
	}

	_, err = c.GetEnabledPairs(testFakeExchangeName, asset.Spot)
	if err != nil {
		t.Error(err)
	}
}

func TestGetEnabledExchanges(t *testing.T) {
	t.Parallel()
	cfg := &Config{Exchanges: []Exchange{
		{
			Name:    bfx,
			Enabled: true,
		},
	}}

	exchanges := cfg.GetEnabledExchanges()
	if !slices.Contains(exchanges, bfx) {
		t.Error(
			"TestGetEnabledExchanges. Expected exchange Bitfinex not found",
		)
	}
}

func TestGetDisabledExchanges(t *testing.T) {
	t.Parallel()
	cfg := &Config{Exchanges: []Exchange{
		{
			Name:    bfx,
			Enabled: true,
		},
	}}
	exchanges := cfg.GetDisabledExchanges()
	if len(exchanges) != 0 {
		t.Error(
			"TestGetDisabledExchanges. Enabled exchanges value mismatch",
		)
	}

	exchCfg, err := cfg.GetExchangeConfig(bfx)
	if err != nil {
		t.Errorf(
			"TestGetDisabledExchanges. GetExchangeConfig Error: %s", err.Error(),
		)
	}

	exchCfg.Enabled = false
	err = cfg.UpdateExchangeConfig(exchCfg)
	if err != nil {
		t.Errorf(
			"TestGetDisabledExchanges. UpdateExchangeConfig Error: %s", err.Error(),
		)
	}

	if len(cfg.GetDisabledExchanges()) != 1 {
		t.Error(
			"TestGetDisabledExchanges. Enabled exchanges value mismatch",
		)
	}
}

func TestCountEnabledExchanges(t *testing.T) {
	t.Parallel()
	cfg := &Config{Exchanges: []Exchange{
		{
			Enabled: true,
		},
	}}
	enabledExch := cfg.CountEnabledExchanges()
	if enabledExch != 1 {
		t.Errorf("Expected %v, Received %v", 1, enabledExch)
	}
}

func TestGetCurrencyPairDisplayConfig(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Currency: currency.Config{
			CurrencyPairFormat: &currency.PairFormat{
				Delimiter: "-",
				Uppercase: true,
			},
		},
	}
	settings := cfg.GetCurrencyPairDisplayConfig()
	if settings.Delimiter != "-" || !settings.Uppercase {
		t.Errorf(
			"GetCurrencyPairDisplayConfi. Invalid values",
		)
	}
}

func TestGetAllExchangeConfigs(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Exchanges: []Exchange{
			{},
		},
	}
	if len(cfg.GetAllExchangeConfigs()) != 1 {
		t.Error("GetAllExchangeConfigs error")
	}
}

func TestGetExchangeConfig(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Exchanges: []Exchange{
			{
				Name: bfx,
			},
		},
	}
	_, err := cfg.GetExchangeConfig(bfx)
	if err != nil {
		t.Errorf("GetExchangeConfig.GetExchangeConfig Error: %s",
			err.Error())
	}
	_, err = cfg.GetExchangeConfig("Testy")
	assert.ErrorIs(t, err, ErrExchangeNotFound)
}

func TestExchangeSetName(t *testing.T) {
	t.Parallel()
	cfg := &Config{}
	for i := range 64 {
		cfg.Exchanges = append(cfg.Exchanges, Exchange{Name: "exchange" + strconv.Itoa(i)})
	}
	var wg sync.WaitGroup
	for i := range cfg.Exchanges {
		wg.Go(func() { cfg.Exchanges[i].SetName("Exchange" + strconv.Itoa(i)) })
		wg.Go(func() {
			_, err := cfg.GetExchangeConfig("EXCHANGE" + strconv.Itoa(i))
			assert.NoError(t, err, "GetExchangeConfig should find the exchange config before and after its rename")
		})
	}
	wg.Wait()
	for i := range cfg.Exchanges {
		assert.Equal(t, "Exchange"+strconv.Itoa(i), cfg.Exchanges[i].Name, "SetName should rename the exchange config")
	}
}

func TestExchangeSetEnabled(t *testing.T) {
	t.Parallel()
	cfg := &Config{}
	for i := range 64 {
		cfg.Exchanges = append(cfg.Exchanges, Exchange{Name: "exchange" + strconv.Itoa(i)})
	}
	var wg sync.WaitGroup
	for i := range cfg.Exchanges {
		wg.Go(func() { cfg.Exchanges[i].SetEnabled(true) })
		wg.Go(func() {
			_ = cfg.CountEnabledExchanges()
			_ = cfg.GetEnabledExchanges()
			_ = cfg.GetDisabledExchanges()
		})
	}
	wg.Wait()
	assert.Equal(t, len(cfg.Exchanges), cfg.CountEnabledExchanges(), "SetEnabled should enable every exchange config")
	assert.Empty(t, cfg.GetDisabledExchanges(), "GetDisabledExchanges should list no exchange configs once all are enabled")
	cfg.Exchanges[0].SetEnabled(false)
	assert.Equal(t, []string{"exchange0"}, cfg.GetDisabledExchanges(), "SetEnabled should disable the exchange config")
}

func TestExchangeSyncWebsocketEnabled(t *testing.T) {
	// Run serially so only SyncWebsocketEnabled can hold the config lock during the callback.
	cfg := Exchange{Features: &FeaturesConfig{Enabled: FeaturesEnabledConfig{FillsFeed: true}}}
	cfg.SyncWebsocketEnabled(func() bool {
		acquired := m.TryLock()
		if acquired {
			m.Unlock()
		}
		assert.False(t, acquired, "the manager's flag should be read with the config lock held")
		return true
	})
	assert.True(t, cfg.Features.Enabled.Websocket, "the config should reflect an enabled manager")
	cfg.SyncWebsocketEnabled(func() bool { return false })
	assert.False(t, cfg.Features.Enabled.Websocket, "the config should reflect a disabled manager")
	assert.True(t, cfg.Features.Enabled.FillsFeed, "syncing the websocket should preserve other features")
}

func TestGetForexProviders(t *testing.T) {
	t.Parallel()
	fxr := "Fixer"
	cfg := &Config{
		Currency: currency.Config{
			ForexProviders: []currency.FXSettings{
				{
					Name: fxr,
				},
			},
		},
	}
	if r := cfg.GetForexProviders(); len(r) != 1 {
		t.Error("unexpected length of forex providers")
	}
}

func TestGetPrimaryForexProvider(t *testing.T) {
	t.Parallel()
	fxr := "Fixer"
	cfg := &Config{
		Currency: currency.Config{
			ForexProviders: []currency.FXSettings{
				{
					Name:            fxr,
					PrimaryProvider: true,
				},
			},
		},
	}
	primary := cfg.GetPrimaryForexProvider()
	if primary != fxr {
		t.Error("GetPrimaryForexProvider error")
	}

	for i := range cfg.Currency.ForexProviders {
		cfg.Currency.ForexProviders[i].PrimaryProvider = false
	}
	primary = cfg.GetPrimaryForexProvider()
	if primary != "" {
		t.Error("GetPrimaryForexProvider error, expected nil got:", primary)
	}
}

func TestUpdateExchangeConfig(t *testing.T) {
	t.Parallel()
	ok := "Okx"
	cfg := &Config{
		Exchanges: []Exchange{
			{
				Name: ok,
				API:  APIConfig{Credentials: APICredentialsConfig{}},
			},
		},
	}
	e := &Exchange{}
	err := cfg.UpdateExchangeConfig(e)
	if err == nil {
		t.Error("Expected error from non-existent exchange")
	}

	e, err = cfg.GetExchangeConfig(ok)
	if err != nil {
		t.Error(err)
	}

	e.API.Credentials.Key = "test1234"
	err = cfg.UpdateExchangeConfig(e)
	if err != nil {
		t.Error(err)
	}
}

// TestCheckExchangeConfigValues logic test
func TestCheckExchangeConfigValues(t *testing.T) {
	var cfg Config
	if err := cfg.CheckExchangeConfigValues(); err == nil {
		t.Error("nil exchanges should throw an err")
	}

	err := cfg.LoadConfig(TestFile, true)
	if err != nil {
		t.Fatal(err)
	}

	// Test our default test config and report any errors
	err = cfg.CheckExchangeConfigValues()
	if err != nil {
		t.Fatal(err)
	}

	// Test API settings migration
	sptr := func(s string) *string { return &s }

	cfg.Exchanges[0].APIKey = sptr("awesomeKey")
	cfg.Exchanges[0].APISecret = sptr("meowSecret")
	cfg.Exchanges[0].ClientID = sptr("clientIDerino")
	cfg.Exchanges[0].APIAuthPEMKey = sptr("-----BEGIN EC PRIVATE KEY-----\nASDF\n-----END EC PRIVATE KEY-----\n")
	cfg.Exchanges[0].APIAuthPEMKeySupport = new(true)
	cfg.Exchanges[0].AuthenticatedAPISupport = new(true)
	cfg.Exchanges[0].AuthenticatedWebsocketAPISupport = new(true)
	cfg.Exchanges[0].WebsocketURL = sptr("wss://1337")
	cfg.Exchanges[0].APIURL = sptr(APIURLNonDefaultMessage)
	cfg.Exchanges[0].APIURLSecondary = sptr(APIURLNonDefaultMessage)
	err = cfg.CheckExchangeConfigValues()
	if err != nil {
		t.Error(err)
	}

	// Ensure that all of our previous settings are migrated
	if cfg.Exchanges[0].API.Credentials.Key != "awesomeKey" ||
		cfg.Exchanges[0].API.Credentials.Secret != "meowSecret" ||
		cfg.Exchanges[0].API.Credentials.ClientID != "clientIDerino" ||
		!strings.Contains(cfg.Exchanges[0].API.Credentials.PEMKey, "ASDF") ||
		!cfg.Exchanges[0].API.PEMKeySupport ||
		!cfg.Exchanges[0].API.AuthenticatedSupport ||
		!cfg.Exchanges[0].API.AuthenticatedWebsocketSupport {
		t.Error("unexpected values")
	}

	if cfg.Exchanges[0].APIKey != nil ||
		cfg.Exchanges[0].APISecret != nil ||
		cfg.Exchanges[0].ClientID != nil ||
		cfg.Exchanges[0].APIAuthPEMKey != nil ||
		cfg.Exchanges[0].APIAuthPEMKeySupport != nil ||
		cfg.Exchanges[0].AuthenticatedAPISupport != nil ||
		cfg.Exchanges[0].AuthenticatedWebsocketAPISupport != nil ||
		cfg.Exchanges[0].WebsocketURL != nil ||
		cfg.Exchanges[0].APIURL != nil ||
		cfg.Exchanges[0].APIURLSecondary != nil {
		t.Error("unexpected values")
	}

	// Test feature and endpoint migrations
	cfg.Exchanges[0].Features = nil
	cfg.Exchanges[0].SupportsAutoPairUpdates = new(true)
	cfg.Exchanges[0].Websocket = new(true)

	err = cfg.CheckExchangeConfigValues()
	if err != nil {
		t.Error(err)
	}

	if !cfg.Exchanges[0].Features.Enabled.AutoPairUpdates ||
		!cfg.Exchanges[0].Features.Enabled.Websocket ||
		!cfg.Exchanges[0].Features.Supports.RESTCapabilities.AutoPairUpdates {
		t.Error("unexpected values")
	}

	// Test AutoPairUpdates
	cfg.Exchanges[0].Features.Supports.RESTCapabilities.AutoPairUpdates = false
	cfg.Exchanges[0].Features.Supports.WebsocketCapabilities.AutoPairUpdates = false
	cfg.Exchanges[0].CurrencyPairs.LastUpdated = 0
	err = cfg.CheckExchangeConfigValues()
	if err != nil {
		t.Error(err)
	}

	// Test websocket and HTTP timeout values
	cfg.Exchanges[0].WebsocketResponseMaxLimit = 0
	cfg.Exchanges[0].WebsocketResponseCheckTimeout = 0
	cfg.Exchanges[0].WebsocketTrafficTimeout = 0
	cfg.Exchanges[0].HTTPTimeout = 0
	err = cfg.CheckExchangeConfigValues()
	if err != nil {
		t.Error(err)
	}

	if cfg.Exchanges[0].WebsocketResponseMaxLimit == 0 {
		t.Errorf("expected exchange %s to have updated WebsocketResponseMaxLimit value",
			cfg.Exchanges[0].Name)
	}
	if cfg.Exchanges[0].WebsocketTrafficTimeout == 0 {
		t.Errorf("expected exchange %s to have updated WebsocketTrafficTimeout value",
			cfg.Exchanges[0].Name)
	}
	if cfg.Exchanges[0].HTTPTimeout == 0 {
		t.Errorf("expected exchange %s to have updated HTTPTimeout value",
			cfg.Exchanges[0].Name)
	}

	v := &APICredentialsValidatorConfig{
		RequiresKey:    true,
		RequiresSecret: true,
	}
	cfg.Exchanges[0].API.CredentialsValidator = v
	cfg.Exchanges[0].API.Credentials.Key = "Key"
	cfg.Exchanges[0].API.Credentials.Secret = "Secret"
	cfg.Exchanges[0].API.AuthenticatedSupport = true
	cfg.Exchanges[0].API.AuthenticatedWebsocketSupport = true
	err = cfg.CheckExchangeConfigValues()
	if err != nil {
		t.Error(err)
	}
	if cfg.Exchanges[0].API.AuthenticatedSupport ||
		cfg.Exchanges[0].API.AuthenticatedWebsocketSupport {
		t.Error("Expected authenticated endpoints to be false from invalid API keys")
	}

	v.RequiresKey = false
	v.RequiresClientID = true
	cfg.Exchanges[0].API.AuthenticatedSupport = true
	cfg.Exchanges[0].API.AuthenticatedWebsocketSupport = true
	cfg.Exchanges[0].API.Credentials.ClientID = DefaultAPIClientID
	cfg.Exchanges[0].API.Credentials.Secret = "TESTYTEST"
	err = cfg.CheckExchangeConfigValues()
	if err != nil {
		t.Error(err)
	}
	if cfg.Exchanges[0].API.AuthenticatedSupport ||
		cfg.Exchanges[0].API.AuthenticatedWebsocketSupport {
		t.Error("Expected AuthenticatedAPISupport to be false from invalid API keys")
	}

	v.RequiresKey = true
	cfg.Exchanges[0].API.AuthenticatedSupport = true
	cfg.Exchanges[0].API.AuthenticatedWebsocketSupport = true
	cfg.Exchanges[0].API.Credentials.Key = "meow"
	cfg.Exchanges[0].API.Credentials.Secret = "test123"
	cfg.Exchanges[0].API.Credentials.ClientID = "clientIDerino"
	err = cfg.CheckExchangeConfigValues()
	if err != nil {
		t.Error(err)
	}
	if !cfg.Exchanges[0].API.AuthenticatedSupport ||
		!cfg.Exchanges[0].API.AuthenticatedWebsocketSupport {
		t.Error("Expected AuthenticatedAPISupport and AuthenticatedWebsocketAPISupport to be false from invalid API keys")
	}

	// Make a sneaky copy for bank account testing
	cpy := slices.Clone(cfg.Exchanges)

	// Test empty exchange name for an enabled exchange
	cfg.Exchanges[0].Enabled = true
	cfg.Exchanges[0].Name = ""
	err = cfg.CheckExchangeConfigValues()
	if err != nil {
		t.Error(err)
	}
	if cfg.Exchanges[0].Enabled {
		t.Errorf(
			"Exchange with no name should be empty",
		)
	}

	// Test no enabled exchanges
	cfg.Exchanges = cfg.Exchanges[:1]
	cfg.Exchanges[0].Enabled = false
	err = cfg.CheckExchangeConfigValues()
	if err == nil {
		t.Error("Expected error from no enabled exchanges")
	}

	cfg.Exchanges = cpy
	// Check bank account validation for exchange
	cfg.Exchanges[0].BankAccounts = []banking.Account{
		{
			Enabled: true,
		},
	}

	err = cfg.CheckExchangeConfigValues()
	if err != nil {
		t.Error(err)
	}

	if cfg.Exchanges[0].BankAccounts[0].Enabled {
		t.Fatal("bank aaccount details not provided this should disable")
	}

	// Test international bank
	cfg.Exchanges[0].BankAccounts[0].Enabled = true
	cfg.Exchanges[0].BankAccounts[0].BankName = testString
	cfg.Exchanges[0].BankAccounts[0].BankAddress = testString
	cfg.Exchanges[0].BankAccounts[0].BankPostalCode = testString
	cfg.Exchanges[0].BankAccounts[0].BankPostalCity = testString
	cfg.Exchanges[0].BankAccounts[0].BankCountry = testString
	cfg.Exchanges[0].BankAccounts[0].AccountName = testString
	cfg.Exchanges[0].BankAccounts[0].SupportedCurrencies = "monopoly moneys"
	cfg.Exchanges[0].BankAccounts[0].IBAN = "some iban"
	cfg.Exchanges[0].BankAccounts[0].SWIFTCode = "some swifty"

	err = cfg.CheckExchangeConfigValues()
	if err != nil {
		t.Error(err)
	}

	if !cfg.Exchanges[0].BankAccounts[0].Enabled {
		t.Fatal("bank aaccount details provided this should not disable")
	}

	// Test aussie bank
	cfg.Exchanges[0].BankAccounts[0].Enabled = true
	cfg.Exchanges[0].BankAccounts[0].BankName = testString
	cfg.Exchanges[0].BankAccounts[0].BankAddress = testString
	cfg.Exchanges[0].BankAccounts[0].BankPostalCode = testString
	cfg.Exchanges[0].BankAccounts[0].BankPostalCity = testString
	cfg.Exchanges[0].BankAccounts[0].BankCountry = testString
	cfg.Exchanges[0].BankAccounts[0].AccountName = testString
	cfg.Exchanges[0].BankAccounts[0].SupportedCurrencies = "AUD"
	cfg.Exchanges[0].BankAccounts[0].BSBNumber = "some BSB nonsense"
	cfg.Exchanges[0].BankAccounts[0].IBAN = ""
	cfg.Exchanges[0].BankAccounts[0].SWIFTCode = ""

	err = cfg.CheckExchangeConfigValues()
	if err != nil {
		t.Error(err)
	}

	if !cfg.Exchanges[0].BankAccounts[0].Enabled {
		t.Fatal("bank account details provided this should not disable")
	}

	cfg.Exchanges = nil
	cfg.Exchanges = append(cfg.Exchanges, cpy[0])

	cfg.Exchanges[0].CurrencyPairs.Pairs[asset.Spot].Enabled = nil
	cfg.Exchanges[0].CurrencyPairs.Pairs[asset.Spot].AssetEnabled = false
	err = cfg.CheckExchangeConfigValues()
	require.NoError(t, err)

	cfg.Exchanges[0].CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	err = cfg.CheckExchangeConfigValues()
	assert.ErrorIs(t, err, errNoEnabledExchanges, "Exchanges without any pairs should be disabled")
}

func TestReadConfigFromFile(t *testing.T) {
	t.Parallel()
	cfg := &Config{}
	err := cfg.ReadConfigFromFile(TestFile, true)
	if err != nil {
		t.Errorf("TestReadConfig %s", err.Error())
	}

	err = cfg.ReadConfigFromFile("bla", true)
	if err == nil {
		t.Error("TestReadConfig error cannot be nil")
	}

	// Version 21's downgrade leaves a customised list's enabled perpetual funding rate as it is
	t.Run("version 20 Bitstamp customised subscriptions", func(t *testing.T) {
		t.Parallel()
		const subscriptions = `[{"enabled":true,"channel":"orderbook","asset":"spot","interval":"100ms"},{"enabled":false,"channel":"allTrades","asset":"spot"},{"enabled":true,"channel":"funding_rate","asset":"perpetualcontract"}]`
		migrated := readSavedConfig(t, []byte(`{"version":20,"exchanges":[{"name":"Bitstamp","features":{"subscriptions":`+subscriptions+`}}]}`))
		exch, err := migrated.GetExchangeConfig("Bitstamp")
		require.NoError(t, err, "GetExchangeConfig must find Bitstamp")
		require.NotNil(t, exch.Features, "ReadConfigFromFile must load Bitstamp's features")
		var expected subscription.List
		require.NoError(t, json.Unmarshal([]byte(subscriptions), &expected), "Unmarshal must decode the saved subscriptions")
		assert.Equal(t, expected, exch.Features.Subscriptions, "ReadConfigFromFile should keep Bitstamp's customised subscriptions as saved")
	})
}

// latestConfigVersion returns the version the loader upgrades every config to
func latestConfigVersion(t *testing.T) int {
	t.Helper()
	latest, err := versions.Manager.Latest()
	require.NoError(t, err, "Latest must not error")
	return int(latest)
}

// droppedDefaults lists the endpoints that downgrades below version before drop when they hold that version's defaults,
// so the earlier release applies its own, and that upgrades leave unset. Downgrades below version since drop them
// whatever they hold, as earlier releases cannot use them
var droppedDefaults = []struct {
	before    uint16
	since     uint16
	exchange  string
	endpoints map[string]string
}{
	{before: 20, exchange: "Lbank", endpoints: map[string]string{
		"RestSpotURL":                "https://api.lbank.info",
		"RestUSDTMarginedFuturesURL": "https://lbkperp.lbank.com",
		"WebsocketSpotURL":           "wss://api.lbank.info/ws/V2/",
	}},
	{before: 22, exchange: "Gate", endpoints: map[string]string{
		"RestSpotURL":    "https://api.gateio.ws",
		"RestFuturesURL": "https://fx-api.gateio.ws",
	}},
}

// droppedEndpointPaths returns the paths of the droppedDefaults endpoints that a config saved from data at the given
// version must leave unset: below since every listed endpoint, and below before each that data holds at its default.
// Deleting them from data gives the config the round trip is expected to restore
func droppedEndpointPaths(t *testing.T, data []byte, version uint16) [][]string {
	t.Helper()
	names := savedExchangeNames(t, data)
	remaining := bytes.Clone(data)
	var paths [][]string
	for _, d := range droppedDefaults {
		if version >= d.before && version >= d.since {
			continue
		}
		i := slices.Index(names, d.exchange)
		require.NotEqualf(t, -1, i, "config must contain %s", d.exchange)
		for key, defaultEndpoint := range d.endpoints {
			endpointPath := []string{"exchanges", "[" + strconv.Itoa(i) + "]", "api", "urlEndpoints", key}
			endpoint, err := jsonparser.GetString(remaining, endpointPath...)
			if errors.Is(err, jsonparser.KeyPathNotFoundError) {
				if version < d.since {
					paths = append(paths, endpointPath)
				}
				continue
			}
			require.NoErrorf(t, err, "config must hold %s's %s as a string", d.exchange, key)
			if version < d.since || endpoint == defaultEndpoint {
				paths = append(paths, endpointPath)
				remaining = jsonparser.Delete(remaining, endpointPath...)
			}
		}
	}
	return paths
}

// restoredFixture returns a config fixture as a round trip through the given version restores it: without the
// droppedDefaults endpoints that a downgrade to that version drops
func restoredFixture(t *testing.T, fixture []byte, version uint16) []byte {
	t.Helper()
	restored := bytes.Clone(fixture)
	for _, endpointPath := range droppedEndpointPaths(t, fixture, version) {
		restored = jsonparser.Delete(restored, endpointPath...)
	}
	return restored
}

// assertEndpointsDropped checks that a config saved from data at the given version leaves unset each droppedDefaults
// endpoint it must, finding each exchange at its position in data, which downgrades keep
func assertEndpointsDropped(t *testing.T, data, saved []byte, version uint16) {
	t.Helper()
	for _, endpointPath := range droppedEndpointPaths(t, data, version) {
		_, _, _, err := jsonparser.Get(saved, endpointPath...)
		assert.ErrorIsf(t, err, jsonparser.KeyPathNotFoundError, "Deploy should leave %s unset when saving version %d", strings.Join(endpointPath, "."), version)
	}
}

// requireSavedVersion checks that a config saved at the given version holds that version, so a case that upgrades it
// again starts from the version it names
func requireSavedVersion(t *testing.T, saved []byte, version uint16) {
	t.Helper()
	savedVersion, err := jsonparser.GetInt(saved, "version")
	require.NoError(t, err, "GetInt must read the saved config version")
	require.EqualValuesf(t, version, savedVersion, "saved config must hold version %d", version)
}

// savedConfigAt returns the config fixture as the given version saves it, and the config the loader must make of it
// unedited: the fixture as a round trip through that version restores it
func savedConfigAt(t *testing.T, version uint16) (data []byte, expected *Config) {
	t.Helper()
	fixture, err := os.ReadFile(TestFile)
	require.NoError(t, err, "ReadFile must load the config fixture")
	expected = new(Config)
	require.NoError(t, json.Unmarshal(restoredFixture(t, fixture, version), expected), "Unmarshal must decode the restored config fixture")
	data = configversion.SavedConfig(t, version)
	requireSavedVersion(t, data, version)
	require.Equalf(t, expected, readSavedConfig(t, data), "ReadConfigFromFile must load the unedited version %d config as the restored fixture", version)
	return data, expected
}

// setJSON returns data with the JSON value set at path, appending when an array index is past the end
func setJSON(t *testing.T, data []byte, value string, path ...string) []byte {
	t.Helper()
	data, err := jsonparser.Set(data, []byte(value), path...)
	require.NoErrorf(t, err, "jsonparser.Set must set %v", path)
	return data
}

// savedExchangeNames returns the names of a saved config's exchanges in the order it saves them
func savedExchangeNames(t *testing.T, data []byte) []string {
	t.Helper()
	var names []string
	_, err := jsonparser.ArrayEach(data, func(exch []byte, _ jsonparser.ValueType, _ int, _ error) {
		name, _ := jsonparser.GetString(exch, "name")
		names = append(names, name)
	}, "exchanges")
	require.NoError(t, err, "ArrayEach must read the saved exchanges")
	return names
}

// orderMembers returns saved JSON compacted with each object's members in the order compare sorts their names, keeping
// array elements in their saved order, strings by value and every other scalar as saved
func orderMembers(t *testing.T, data []byte, compare func(a, b string) int) []byte {
	t.Helper()
	switch json.RawMessage(data).Kind() {
	case '{':
		var object map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(data, &object), "Unmarshal must decode a saved object")
		// A repeated name would keep only its last value here, while a jsonparser lookup finds its first
		var members int
		require.NoError(t, jsonparser.ObjectEach(data, func([]byte, []byte, jsonparser.ValueType, int) error {
			members++
			return nil
		}), "jsonparser.ObjectEach must read a saved object")
		require.Len(t, object, members, "a saved object must not repeat a member name")
		ordered := []byte{'{'}
		for i, name := range slices.SortedFunc(maps.Keys(object), compare) {
			if i > 0 {
				ordered = append(ordered, ',')
			}
			encoded, err := json.Marshal(name)
			require.NoError(t, err, "Marshal must encode a saved member name")
			ordered = append(append(ordered, encoded...), ':')
			ordered = append(ordered, orderMembers(t, object[name], compare)...)
		}
		return append(ordered, '}')
	case '[':
		var elements []json.RawMessage
		require.NoError(t, json.Unmarshal(data, &elements), "Unmarshal must decode a saved array")
		ordered := []byte{'['}
		for i, element := range elements {
			if i > 0 {
				ordered = append(ordered, ',')
			}
			ordered = append(ordered, orderMembers(t, element, compare)...)
		}
		return append(ordered, ']')
	case '"':
		// Different JSON spellings can hold the same string, while a number's spelling decides whether an earlier
		// release's integer fields accept it
		var value string
		require.NoError(t, json.Unmarshal(data, &value), "Unmarshal must decode a saved string")
		encoded, err := json.Marshal(value)
		require.NoError(t, err, "Marshal must encode a saved string")
		return encoded
	}
	return bytes.TrimSpace(data)
}

// readSavedConfig loads data as a saved config file, which the loader must upgrade to the latest version
func readSavedConfig(t *testing.T, data []byte) *Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, data, 0o600), "WriteFile must save the config")
	var c Config
	require.NoError(t, c.ReadConfigFromFile(path, true), "ReadConfigFromFile must load the saved config")
	assert.Equal(t, latestConfigVersion(t), c.Version, "ReadConfigFromFile should upgrade the config to the latest version")
	return &c
}

func TestConfigFixturesUseLatestVersion(t *testing.T) {
	t.Parallel()
	for _, path := range []string{TestFile, filepath.Join("..", "config_example.json")} {
		t.Run(filepath.Base(path), func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(path)
			require.NoError(t, err, "ReadFile must load the config")
			version, err := jsonparser.GetInt(data, "version")
			require.NoError(t, err, "GetInt must read the config version")
			assert.EqualValues(t, latestConfigVersion(t), version, "config should be saved at the latest config version")
		})
	}
}

// TestConfigFixturesRoundTrip downgrades each config fixture to every earlier version and upgrades it back, so a version
// that changes settings it should leave alone fails here
func TestConfigFixturesRoundTrip(t *testing.T) {
	t.Parallel()
	latest, err := versions.Manager.Latest()
	require.NoError(t, err, "Latest must not error")
	for _, path := range []string{TestFile, filepath.Join("..", "config_example.json")} {
		fixture, err := os.ReadFile(path)
		require.NoError(t, err, "ReadFile must load the config")
		for version := range latest {
			t.Run(filepath.Base(path)+"/"+strconv.Itoa(int(version)), func(t *testing.T) {
				t.Parallel()
				saved, err := versions.Manager.Deploy(t.Context(), bytes.Clone(fixture), version)
				require.NoErrorf(t, err, "Deploy must downgrade the config to version %d", version)
				requireSavedVersion(t, saved, version)
				assertEndpointsDropped(t, fixture, saved, version)
				upgraded, err := versions.Manager.Deploy(t.Context(), saved, versions.UseLatestVersion)
				require.NoErrorf(t, err, "Deploy must upgrade the config from version %d", version)
				assert.JSONEqf(t, string(restoredFixture(t, fixture, version)), string(upgraded), "Deploy should restore the config after a round trip through version %d", version)
			})
		}
		// Custom values for the dropped endpoints, paths ending in a slash on hosts of their own or on the default host, go
		// through version 0, each since version and the version before the latest and before each entry's version and
		// since, where no earlier downgrade can mend what that version's downgrade changes
		names := savedExchangeNames(t, fixture)
		floors := []uint16{0, latest - 1}
		for _, d := range droppedDefaults {
			if d.before > 0 {
				floors = append(floors, d.before-1)
			}
			if d.since > 0 {
				floors = append(floors, d.since-1, d.since)
			}
		}
		slices.Sort(floors)
		for _, floor := range slices.Compact(floors) {
			for _, custom := range []struct {
				hosts    string
				endpoint func(exchange, key, defaultEndpoint string) string
			}{
				{hosts: "own", endpoint: func(exchange, key, defaultEndpoint string) string {
					scheme, _, _ := strings.Cut(defaultEndpoint, "://")
					// Exchange names can hold characters a host cannot, such as the space in BTC Markets
					host := strings.Map(func(r rune) rune {
						if 'a' <= r && r <= 'z' || '0' <= r && r <= '9' || r == '-' || r == '.' {
							return r
						}
						return -1
					}, strings.ToLower(exchange+"-"+key))
					return scheme + "://" + host + ".example/custom/"
				}},
				{hosts: "default", endpoint: func(_, key, defaultEndpoint string) string {
					return strings.TrimSuffix(defaultEndpoint, "/") + "/Custom/" + key + "/"
				}},
			} {
				customised := bytes.Clone(fixture)
				for _, d := range droppedDefaults {
					i := slices.Index(names, d.exchange)
					require.NotEqualf(t, -1, i, "config must contain %s", d.exchange)
					for key, defaultEndpoint := range d.endpoints {
						customised = setJSON(t, customised, `"`+custom.endpoint(d.exchange, key, defaultEndpoint)+`"`, "exchanges", "["+strconv.Itoa(i)+"]", "api", "urlEndpoints", key)
					}
				}
				t.Run(filepath.Base(path)+"/custom endpoints on "+custom.hosts+" hosts loaded from version "+strconv.Itoa(int(floor)), func(t *testing.T) {
					t.Parallel()
					saved, err := versions.Manager.Deploy(t.Context(), bytes.Clone(customised), floor)
					require.NoErrorf(t, err, "Deploy must save the config at version %d", floor)
					requireSavedVersion(t, saved, floor)
					assertEndpointsDropped(t, customised, saved, floor)
					upgraded, err := versions.Manager.Deploy(t.Context(), bytes.Clone(saved), versions.UseLatestVersion)
					require.NoErrorf(t, err, "Deploy must bring the config saved at version %d to the latest version", floor)
					restored := restoredFixture(t, customised, floor)
					assert.JSONEqf(t, string(restored), string(upgraded), "Deploy should restore the expected config after a round trip through version %d", floor)
					// JSONEq compares numbers as float64, while the loader decodes each into its field's type
					var expected Config
					require.NoError(t, json.Unmarshal(restored, &expected), "Unmarshal must decode the config")
					assert.Equalf(t, &expected, readSavedConfig(t, saved), "ReadConfigFromFile should load the version %d config as the round trip restores it", floor)
				})
			}
		}
	}
}

func TestReadVersion0ConfigFromFile(t *testing.T) {
	origWriter := stdlog.Writer()
	stdlog.SetOutput(io.Discard)
	t.Cleanup(func() {
		stdlog.SetOutput(origWriter)
	})

	legacy := &Config{}
	require.NoError(t, legacy.ReadConfigFromFile(TestFileV0, true), "ReadConfigFromFile must not error for version 0 fixture")
	assert.Equal(t, latestConfigVersion(t), legacy.Version, "ReadConfigFromFile should upgrade version 0 fixture to the latest registered version")
	_, err := legacy.GetExchangeConfig("Bitmex")
	assert.ErrorIs(t, err, ErrExchangeNotFound, "GetExchangeConfig should return ErrExchangeNotFound for retired BitMEX")
}

func TestReadVersion14ConfigFromFile(t *testing.T) {
	t.Parallel()

	data, expected := savedConfigAt(t, 14)
	data = setJSON(t, data, `{"name":"Bitmex","enabled":true,"api":{"credentials":{"key":"retired-key","secret":"retired-secret"}}}`, "exchanges", "["+strconv.Itoa(len(savedExchangeNames(t, data)))+"]")
	migrated := readSavedConfig(t, data)
	assert.Equal(t, expected.Exchanges, migrated.Exchanges, "ReadConfigFromFile should remove BitMEX credentials while preserving all other exchanges")
	assert.Equal(t, expected.Currency, migrated.Currency, "ReadConfigFromFile should preserve currency settings")
}

func TestReadVersion21GateIOEndpointsConfigFromFile(t *testing.T) {
	t.Parallel()
	data, _ := savedConfigAt(t, 21)
	gate := slices.Index(savedExchangeNames(t, data), "GateIO")
	require.NotEqual(t, -1, gate, "Version 21 config must contain GateIO")
	// The engine finds an exchange by its name in any case, so a saved name in another case must migrate too
	for _, name := range []string{"GateIO", "gateio", "GATEIO"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			saved := setJSON(t, data, `"`+name+`"`, "exchanges", "["+strconv.Itoa(gate)+"]", "name")
			// Version 21 endpoints carry the API version prefix: the old spot default and a custom futures endpoint
			saved = setJSON(t, saved, `{"RestSpotURL":"https://api.gateio.ws/api/v4/","RestFuturesURL":"https://proxy.example/gate-fx/api/v4/","RestSpotSupplementaryURL":"https://fx-api-testnet.gateio.ws","WebsocketSpotURL":"wss://api.gateio.ws/ws/v4/"}`, "exchanges", "["+strconv.Itoa(gate)+"]", "api", "urlEndpoints")
			migrated := readSavedConfig(t, saved)
			exch, err := migrated.GetExchangeConfig("Gate")
			require.NoError(t, err, "GetExchangeConfig must find GateIO under its new name, Gate")
			assert.Equal(t, "Gate", exch.Name, "ReadConfigFromFile should rename GateIO to Gate whatever its case")
			assert.Equal(t, map[string]string{
				"RestFuturesURL":           "https://proxy.example/gate-fx/api/v4/",
				"RestSpotSupplementaryURL": "https://fx-api-testnet.gateio.ws",
				"WebsocketSpotURL":         "wss://api.gateio.ws/ws/v4/",
			}, exch.API.Endpoints, "ReadConfigFromFile should drop the old spot default and keep the custom endpoint")
		})
	}
}

// TestReadVersion22GateIOReferencesConfigFromFile loads a version 22 config naming GateIO outside its exchange config,
// and checks the portfolio and bank accounts find the exchange under its new name
func TestReadVersion22GateIOReferencesConfigFromFile(t *testing.T) {
	t.Parallel()
	data, _ := savedConfigAt(t, 22)
	require.Contains(t, savedExchangeNames(t, data), "GateIO", "Version 22 config must name the exchange GateIO")
	const wallet = "1JCe8z4jJVNXSjohjM4i9Hh813dLCNx2Sy"
	// The ETH balance spells its keys in lower case, which the loader accepts as it reads keys in any case
	data = setJSON(t, data, `{"addresses":[{"Address":"GateIO","CoinType":"BTC","Balance":1,"Description":"Exchange"},{"address":"GateIO","coinType":"ETH","balance":3,"description":"Exchange"},{"Address":"`+wallet+`","CoinType":"BTC","Balance":2,"Description":"Personal","SupportedExchanges":"Kraken,GateIO"}],"verbose":false}`, "portfolioAddresses")
	data = setJSON(t, data, `[{"enabled":false,"bankName":"test","accountName":"TestAccount","supportedCurrencies":"USD","supportedExchanges":"Kraken,GateIO"}]`, "bankAccounts")
	migrated := readSavedConfig(t, data)
	_, err := migrated.GetExchangeConfig("Gate")
	assert.NoError(t, err, "GetExchangeConfig should find GateIO under its new name, Gate")
	require.NotNil(t, migrated.Portfolio, "ReadConfigFromFile must load the portfolio")
	balance, ok := migrated.Portfolio.GetAddressBalance("Gate", portfolio.ExchangeAddress, currency.BTC)
	assert.True(t, ok, "The portfolio should hold GateIO's balance under Gate, the name the exchange now reports")
	assert.Equal(t, 1.0, balance, "The portfolio should keep GateIO's balance")
	balance, ok = migrated.Portfolio.GetAddressBalance("Gate", portfolio.ExchangeAddress, currency.ETH)
	assert.True(t, ok, "The portfolio should hold the balance with lower case keys under Gate")
	assert.Equal(t, 3.0, balance, "The portfolio should keep the balance with lower case keys")
	assert.False(t, migrated.Portfolio.ExchangeExists("GateIO"), "The portfolio should no longer hold a balance under GateIO")
	require.Len(t, migrated.Portfolio.Addresses, 3, "ReadConfigFromFile must keep every portfolio address")
	assert.Equal(t, "Kraken,Gate", migrated.Portfolio.Addresses[2].SupportedExchanges, "The wallet should list Gate among its exchanges")
	require.Len(t, migrated.BankAccounts, 1, "ReadConfigFromFile must keep the bank account")
	assert.True(t, migrated.BankAccounts[0].ExchangeSupported("Gate"), "The bank account should support Gate")
}

func TestReadLegacyTimestampPrecisionConfigFromFile(t *testing.T) {
	t.Parallel()

	data, expected := savedConfigAt(t, configversion.Number(t, new(migration.Version))-1)
	data = setJSON(t, data, `true`, "remoteControl", "gRPC", "timeInNanoSeconds")
	migrated := readSavedConfig(t, data)
	assert.Equal(t, expected.RemoteControl, migrated.RemoteControl, "ReadConfigFromFile should preserve current remote control settings")
	var output bytes.Buffer
	require.NoError(t, migrated.Save(func() (io.Writer, error) { return &output, nil }), "Save must serialise the migrated config")
	assert.NotContains(t, output.String(), `"timeInNanoSeconds"`, "Save should omit the removed timestamp precision setting")
}

func TestReadVersion16OrderbookBufferConfigFromFile(t *testing.T) {
	t.Parallel()

	data, expected := savedConfigAt(t, 16)
	names := savedExchangeNames(t, data)
	require.GreaterOrEqual(t, len(names), 2, "Version 16 config must contain two exchanges")
	for i, settings := range []map[string]string{
		{"verificationBypass": "true", "websocketBufferEnabled": "true", "websocketBufferLimit": "0"},
		{"verificationBypass": "true", "websocketBufferEnabled": "false", "websocketBufferLimit": "5"},
	} {
		for key, value := range settings {
			data = setJSON(t, data, value, "exchanges", "["+strconv.Itoa(i)+"]", "orderbook", key)
		}
		exch, err := expected.GetExchangeConfig(names[i])
		require.NoErrorf(t, err, "GetExchangeConfig must find %s", names[i])
		exch.Orderbook.VerificationBypass = true
	}
	migrated := readSavedConfig(t, data)
	assert.Equal(t, expected.Exchanges, migrated.Exchanges, "ReadConfigFromFile should preserve exchanges apart from obsolete buffer settings")

	var output bytes.Buffer
	require.NoError(t, migrated.Save(func() (io.Writer, error) { return &output, nil }), "Save must serialise the migrated config")
	assert.NotContains(t, output.String(), `"websocketBufferEnabled"`, "Save should omit removed buffer enabled settings")
	assert.NotContains(t, output.String(), `"websocketBufferLimit"`, "Save should omit removed buffer limit settings")
}

// TestReadPreviousVersionKrakenConfigFromFile loads a config saved at the version before Kraken's websocket v2
// migration, taken from the registry as merging master can renumber the migration
func TestReadPreviousVersionKrakenConfigFromFile(t *testing.T) {
	t.Parallel()

	version := configversion.Number(t, new(krakenmigration.Version))
	data, _ := savedConfigAt(t, version-1)

	// The saved config comes from the registered downgrade, so it is checked against the config the migration's version
	// saves, as a downgrade and an upgrade that agree on a wrong earlier form would otherwise load the fixture back
	atVersion := configversion.SavedConfig(t, version)
	krakenIndex := func(saved []byte) string {
		i := slices.IndexFunc(savedExchangeNames(t, saved), func(name string) bool { return strings.EqualFold(name, "Kraken") })
		require.NotEqual(t, -1, i, "saved config must hold Kraken")
		return "[" + strconv.Itoa(i) + "]"
	}
	previousKraken, currentKraken := krakenIndex(data), krakenIndex(atVersion)
	endpoints := map[string]string{"WebsocketSpotURL": "wss://ws.kraken.com", "WebsocketSpotSupplementaryURL": "wss://ws-auth.kraken.com"}
	for key, endpoint := range endpoints {
		current, err := jsonparser.GetString(atVersion, "exchanges", currentKraken, "api", "urlEndpoints", key)
		require.NoErrorf(t, err, "jsonparser.GetString must read Kraken's %s at the migration's version", key)
		require.Equalf(t, endpoint+"/v2", current, "the config saved at the migration's version must use Kraken's websocket v2 %s", key)
		previous, err := jsonparser.GetString(data, "exchanges", previousKraken, "api", "urlEndpoints", key)
		require.NoErrorf(t, err, "jsonparser.GetString must read Kraken's previous %s", key)
		assert.Equalf(t, endpoint, previous, "the previous version should save Kraken's websocket v1 %s", key)
	}
	// A later version's downgrade may restore members and subscriptions in any order, so the saved configs are compared
	// with their members sorted, and Kraken's subscriptions, which the migration matches in any order, as sorted lists
	sortedMembers := func(saved []byte) []byte { return orderMembers(t, saved, strings.Compare) }
	subscriptions := func(saved []byte, kraken string) []string {
		raw, _, _, err := jsonparser.Get(saved, "exchanges", kraken, "features", "subscriptions")
		require.NoError(t, err, "jsonparser.Get must read Kraken's saved subscriptions")
		var entries []json.RawMessage
		require.NoError(t, json.Unmarshal(raw, &entries), "Unmarshal must decode Kraken's saved subscriptions")
		subs := make([]string, len(entries))
		for i, entry := range entries {
			subs[i] = string(sortedMembers(entry))
		}
		slices.Sort(subs)
		return subs
	}
	current := subscriptions(atVersion, currentKraken)
	withoutFutures := slices.DeleteFunc(slices.Clone(current), func(sub string) bool {
		a, err := jsonparser.GetString([]byte(sub), "asset")
		return err == nil && strings.EqualFold(a, "futures")
	})
	require.Less(t, len(withoutFutures), len(current), "the config saved at the migration's version must hold at least one Kraken futures subscription")
	assert.Equal(t, withoutFutures, subscriptions(data, previousKraken), "the previous version should save Kraken's subscriptions as the migration's version does, without the futures ones")
	// Only the two endpoints checked above, Kraken's subscriptions and the version may differ between the saved configs
	blank := func(saved []byte, kraken string) string {
		saved = bytes.Clone(saved)
		for key := range endpoints {
			saved = setJSON(t, saved, `""`, "exchanges", kraken, "api", "urlEndpoints", key)
		}
		saved = setJSON(t, saved, "[]", "exchanges", kraken, "features", "subscriptions")
		formatted := json.RawMessage(sortedMembers(setJSON(t, saved, "0", "version")))
		require.NoError(t, formatted.Indent(), "Indent must format the saved config")
		return string(formatted)
	}
	assert.Equal(t, blank(atVersion, currentKraken), blank(data, previousKraken), "the previous version should save the rest of the config as the migration's version does")

	// Releases before Kraken's migration save no futures or level 3 websocket endpoint, which Kraken's setup supplies.
	// Both configs lose them here, so a later version renaming either finds them missing from both
	for _, key := range []string{"WebsocketFuturesURL", "WebsocketPrivateURL"} {
		data = jsonparser.Delete(data, "exchanges", previousKraken, "api", "urlEndpoints", key)
		atVersion = jsonparser.Delete(atVersion, "exchanges", currentKraken, "api", "urlEndpoints", key)
	}
	// The expected settings are decoded from the registry's output at the latest version rather than loaded, so a
	// change only the loader makes to the exchange settings still shows
	latest, err := versions.Manager.Latest()
	require.NoError(t, err, "Latest must not error")
	atLatest, err := versions.Manager.Deploy(t.Context(), atVersion, latest)
	require.NoError(t, err, "Deploy must bring the migration's version's config to the latest version")
	var expected Config
	require.NoError(t, json.Unmarshal(atLatest, &expected), "Unmarshal must decode the config Deploy returns")
	// The upgrade must not depend on the layout or the order of the saved members
	compact := json.RawMessage(bytes.Clone(data))
	require.NoError(t, compact.Compact(), "Compact must strip the whitespace from the previous version's config")
	for name, saved := range map[string][]byte{
		"as saved":                    data,
		"compact":                     compact,
		"with sorted members":         sortedMembers(data),
		"with reverse-sorted members": orderMembers(t, data, func(a, b string) int { return strings.Compare(b, a) }),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			migrated := readSavedConfig(t, saved)
			assert.Equal(t, expected.Exchanges, migrated.Exchanges, "ReadConfigFromFile should load the previous version's config to the exchange settings of the migration's version's config at the latest version")
		})
	}
}

// TestReadVersion19LbankEndpointFromFile checks a version 19 config saved with LBank's previous default REST host loads
// without it, so the current default applies, while custom endpoints and every other exchange are kept
func TestReadVersion19LbankEndpointFromFile(t *testing.T) {
	t.Parallel()

	data, expected := savedConfigAt(t, 19)
	lbank := slices.Index(savedExchangeNames(t, data), "Lbank")
	require.NotEqual(t, -1, lbank, "Version 19 config must contain LBank")
	for _, tc := range []struct {
		name      string
		endpoints map[string]string
		exp       map[string]string
		lbankOnly bool
	}{
		{name: "previous default", endpoints: map[string]string{"RestSpotURL": "https://api.lbkex.com"}, exp: map[string]string{}},
		{name: "custom", endpoints: map[string]string{"RestSpotURL": "https://proxy.example/lbank"}, exp: map[string]string{"RestSpotURL": "https://proxy.example/lbank"}},
		{
			name:      "previous default beside other endpoints",
			endpoints: map[string]string{"RestSpotURL": "https://api.lbkex.com", "RestUSDTMarginedFuturesURL": "https://proxy.example/lbank-futures", "WebsocketSpotURL": "wss://proxy.example/ws/V2/"},
			exp:       map[string]string{"RestUSDTMarginedFuturesURL": "https://proxy.example/lbank-futures", "WebsocketSpotURL": "wss://proxy.example/ws/V2/"},
			lbankOnly: true,
		},
		{
			name:      "custom host beside other endpoints",
			endpoints: map[string]string{"RestSpotURL": "https://proxy.example", "RestUSDTMarginedFuturesURL": "https://proxy.example", "WebsocketSpotURL": "wss://proxy.example/ws/V2/"},
			exp:       map[string]string{"RestSpotURL": "https://proxy.example", "RestUSDTMarginedFuturesURL": "https://proxy.example", "WebsocketSpotURL": "wss://proxy.example/ws/V2/"},
			lbankOnly: true,
		},
		{
			name:      "other endpoints without a REST host",
			endpoints: map[string]string{"RestUSDTMarginedFuturesURL": "https://proxy.example", "WebsocketSpotURL": "wss://proxy.example/lbank-ws"},
			exp:       map[string]string{"RestUSDTMarginedFuturesURL": "https://proxy.example", "WebsocketSpotURL": "wss://proxy.example/lbank-ws"},
			lbankOnly: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			endpoints, err := json.Marshal(tc.endpoints)
			require.NoError(t, err, "Marshal must encode LBank's endpoints")
			saved, i := data, lbank
			if tc.lbankOnly {
				saved, i = []byte(`{"version":19,"exchanges":[{"name":"Lbank"}]}`), 0
			}
			migrated := readSavedConfig(t, setJSON(t, saved, string(endpoints), "exchanges", "["+strconv.Itoa(i)+"]", "api", "urlEndpoints"))
			exch, err := migrated.GetExchangeConfig("Lbank")
			require.NoError(t, err, "GetExchangeConfig must find LBank")
			assert.Equal(t, tc.exp, exch.API.Endpoints, "ReadConfigFromFile should drop only the previous default REST host")
			for i := range migrated.Exchanges {
				if migrated.Exchanges[i].Name != "Lbank" {
					assert.Equalf(t, expected.Exchanges[i], migrated.Exchanges[i], "ReadConfigFromFile should leave %s unchanged", migrated.Exchanges[i].Name)
				}
			}
		})
	}
}

func TestReadVersion15ConfigRetainsSafeGCTScriptSubLogger(t *testing.T) {
	t.Parallel()

	migrated := readSavedConfig(t, []byte(`{"name":"test","version":15,"encryptConfig":-1,"logging":{"subloggers":[{"name":"GCTSCRIPT","output":"console"}]}}`))
	require.Len(t, migrated.Logging.SubLoggers, 1, "ReadConfigFromFile must preserve the obsolete GCTScript sublogger")
	assert.Equal(t, "GCTSCRIPT", migrated.Logging.SubLoggers[0].Name, "ReadConfigFromFile should preserve the obsolete sublogger name")
	require.NoError(t, log.SetupSubLoggers(migrated.Logging.SubLoggers), "SetupSubLoggers must safely ignore the obsolete GCTScript sublogger")
}

func TestReadConfigFromReader(t *testing.T) {
	t.Parallel()
	c := &Config{}
	confString := `{"name":"test"}`
	err := c.readConfig(strings.NewReader(confString))
	require.NoError(t, err)
	assert.Equal(t, "test", c.Name)

	err = c.readConfig(strings.NewReader("{}"))
	require.NoError(t, err, "Reading a config shorter than encryptionPrefix must not error EOF")
	for _, name := range []string{"Huobi", "huobi", "HTX"} {
		t.Run("HTX derivative migration "+name, func(t *testing.T) {
			t.Parallel()
			input := `{"version":18,"exchanges":[{"name":"` + name + `","currencyPairs":{"pairs":{}},"features":{"subscriptions":[{"enabled":true,"channel":"myAccount","authenticated":true},{"enabled":true,"channel":"myOrders","asset":"Futures"},{"enabled":true,"channel":"fundingRate","asset":"USDTMarginedFutures"}]}}]}`
			cfg := new(Config)
			require.NoError(t, cfg.readConfig(strings.NewReader(input)), "real config loader must migrate derivative subscriptions")
			assert.Equal(t, latestConfigVersion(t), cfg.Version, "HTX configuration should advance from upstream version 18 to the latest version")
			require.Len(t, cfg.Exchanges, 1, "loader must retain the exchange")
			loaded := &cfg.Exchanges[0]
			assert.Equal(t, "HTX", loaded.Name, "loader should canonicalise the exchange name")
			require.NotNil(t, loaded.CurrencyPairs, "migrated pair manager must be present")
			assert.Contains(t, loaded.CurrencyPairs.Pairs, asset.USDTMarginedFutures, "USDT pairs should load under the runtime asset key")
			require.NotNil(t, loaded.Features, "migrated features must be present")
			require.Len(t, loaded.Features.Subscriptions, 31, "loader must preserve user entries and add all derivative defaults")
			assert.Equal(t, asset.Spot, loaded.Features.Subscriptions[0].Asset, "implicit spot account scope should remain spot")
			assert.False(t, loaded.Features.Subscriptions[1].Authenticated, "existing unauthenticated user entry should remain unchanged")
			var candles, privateOrders int
			for _, sub := range loaded.Features.Subscriptions {
				assert.NotEqual(t, "fundingRate", sub.Channel, "unsupported mixed-case funding default should be removed")
				if sub.Channel == subscription.CandlesChannel {
					candles++
					assert.Equal(t, kline.OneMin, sub.Interval, "candle interval should decode through runtime types")
				}
				if sub.Asset == asset.Futures && sub.Channel == subscription.MyOrdersChannel && sub.Authenticated {
					privateOrders++
					assert.False(t, sub.Enabled, "added private default should remain disabled")
				}
			}
			assert.Equal(t, 3, candles, "all derivative candle defaults should load")
			assert.Equal(t, 1, privateOrders, "unauthenticated user entry should not suppress the authenticated default")
		})
	}
	t.Run("OKX saved endpoint migration", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"Okx", "OKX", "okx", "oKx"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var cfg Config
				require.NoError(t, cfg.readConfig(strings.NewReader(`{"version":17,"exchanges":[{"name":"`+name+`","api":{"urlEndpoints":{"WebsocketSpotURL":"wss://ws.okx.com:8443/ws/v5/public","WebsocketPrivateURL":"wss://ws.okx.com:8443/ws/v5/private","WebsocketSpotSupplementaryURL":"wss://ws.okx.com:8443/ws/v5/business"}}}]}`)), "saved configuration must load and migrate")
				assert.Equal(t, latestConfigVersion(t), cfg.Version, "saved configuration should advance to the latest version")
				require.Len(t, cfg.Exchanges, 1, "OKX entry must survive loading")
				assert.Equal(t, "wss://ws.okx.com/ws/v5/public", cfg.Exchanges[0].API.Endpoints["WebsocketSpotURL"], "public endpoint should migrate")
				assert.Equal(t, "wss://ws.okx.com/ws/v5/private", cfg.Exchanges[0].API.Endpoints["WebsocketPrivateURL"], "private endpoint should migrate")
				assert.Equal(t, "wss://ws.okx.com/ws/v5/business", cfg.Exchanges[0].API.Endpoints["WebsocketSpotSupplementaryURL"], "business endpoint should migrate")
			})
		}
	})
}

func TestLoadConfig(t *testing.T) {
	cfg := &Config{}
	err := cfg.LoadConfig(TestFile, true)
	if err != nil {
		t.Error("TestLoadConfig " + err.Error())
	}

	err = cfg.LoadConfig("testy", true)
	if err == nil {
		t.Error("TestLoadConfig Expected error")
	}
}

func TestLoadConfigWithDatabase(t *testing.T) {
	// Serial, as it works on the global database, stdin and the working directory
	example, err := filepath.Abs(filepath.Join("..", "config_example.json"))
	require.NoError(t, err, "Abs must not error")
	t.Chdir(t.TempDir())
	unusable := filepath.Join(t.TempDir(), "unusable")
	// Even root can't make a folder in a link to nowhere. Windows can refuse a link, but a file does the same there
	if os.Symlink("missing", unusable) != nil {
		require.NoError(t, os.WriteFile(unusable, nil, 0o600), "WriteFile must not error")
	}
	mkdirErr := os.MkdirAll(filepath.Join(unusable, "database"), 0o700)
	require.Error(t, mkdirErr, "MkdirAll must error")
	for _, tc := range []struct {
		name          string
		change        func(*Config)
		dataDirectory string
		errs          []error
		text          string
	}{
		{name: "the file's own data directory"},
		{name: "the working directory given", dataDirectory: "."},
		{name: "a data directory that can't be made", dataDirectory: unusable, errs: []error{errors.Unwrap(mkdirErr)}, text: "error configuring database: " + mkdirErr.Error()},
		{name: "a config that fails its checks, with the database disabled", change: func(c *Config) { c.Exchanges, c.Database.Enabled = nil, false }, errs: []error{errCheckingConfigValues, errNoEnabledExchanges}, text: "fatal error checking config values: no exchanges enabled"},
		{name: "a disabled database with an unsupported driver", change: func(c *Config) { c.Database.Enabled, c.Database.Driver = false, "mssql" }, errs: []error{database.ErrDatabaseSupportDisabled}, text: "database support is disabled"},
		{name: "an unsupported driver", change: func(c *Config) { c.Database.Driver = "mssql" }, text: `error configuring database: unsupported database driver "mssql", database disabled`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved, c := new(Config), new(Config)
			require.NoError(t, saved.ReadConfigFromFile(example, true), "ReadConfigFromFile must not error")
			saved.DataDirectory, saved.Database.Enabled = filepath.Join(t.TempDir(), "own"), true
			if tc.change != nil {
				tc.change(saved)
			}
			require.NoError(t, saved.SaveConfigToFile("config.json"), "SaveConfigToFile must not error")

			var err error
			withInteractiveResponse(t, "n\n", func() { err = c.LoadConfigWithDatabase("config.json", tc.dataDirectory) })
			assert.Equal(t, saved.EncryptConfig, c.EncryptConfig, "LoadConfigWithDatabase should not offer to encrypt the file")
			if tc.dataDirectory != "" {
				assert.NoDirExists(t, saved.DataDirectory, "LoadConfigWithDatabase should leave the file's own data directory alone")
			}
			if tc.text == "" {
				require.NoError(t, err, "LoadConfigWithDatabase must not error")
				assert.Equal(t, filepath.Join(cmp.Or(tc.dataDirectory, saved.DataDirectory), "database"), database.DB.DataPath, "LoadConfigWithDatabase should use the expected data directory")
			} else {
				assert.EqualError(t, err, tc.text, "LoadConfigWithDatabase should say what failed")
			}
			for _, want := range tc.errs {
				assert.ErrorIs(t, err, want, "LoadConfigWithDatabase should return the expected error")
			}
			if tc.errs != nil || tc.text == "" { // An unsupported driver turns the database off
				assert.Equal(t, saved.Database, c.Database, "LoadConfigWithDatabase should leave the database config as saved")
			}
		})
	}
	t.Run("a missing file", func(t *testing.T) {
		err := new(Config).LoadConfigWithDatabase("./missing/config.json", "")
		assert.ErrorIs(t, err, ErrFailureOpeningConfig, "LoadConfigWithDatabase should return the expected error")
		assert.ErrorIs(t, err, os.ErrNotExist, "LoadConfigWithDatabase should return the reason")
		assert.ErrorContains(t, err, "(./missing/config.json): open ./missing/config.json: ", "LoadConfigWithDatabase should name the file")
	})
}

func TestSave(t *testing.T) {
	t.Parallel()

	newConfigWithPairs := func(exchangeName string, available currency.Pairs) *Config {
		return &Config{
			Exchanges: []Exchange{
				{
					Name: exchangeName,
					CurrencyPairs: &currency.PairsManager{
						Pairs: currency.FullStore{
							asset.Spot: {
								Available: available,
							},
						},
					},
				},
			},
		}
	}

	t.Run("SaveConfigToFile", func(t *testing.T) {
		cfg := &Config{}
		err := cfg.LoadConfig(TestFile, true)
		require.NoError(t, err, "LoadConfig must not error")

		f, err := os.CreateTemp(t.TempDir(), "")
		require.NoError(t, err, "CreateTemp must not error")
		require.NoError(t, f.Close(), "Close must not error")

		err = cfg.SaveConfigToFile(f.Name())
		require.NoError(t, err, "SaveConfigToFile must not error")
	})

	t.Run("SaveConfigToFile returns error when default path is missing", func(t *testing.T) {
		if _, _, err := GetFilePath(""); err == nil {
			t.Skip("Default config path exists; cannot test missing default path error path")
		}

		cfg := &Config{}
		err := cfg.SaveConfigToFile("")
		require.Error(t, err, "SaveConfigToFile must error when no default config path exists")
	})

	expectedWriterProviderErr := errors.New("writer provider should error")

	for _, tc := range []struct {
		name               string
		config             func() *Config
		writerFactory      func(*bytes.Buffer) io.Writer
		writerErr          error
		wantProviderCalled bool
		wantErr            error
		wantAnyErr         bool
		wantSortedPairs    string
		checkSavedPayload  bool
		checkInMemoryPairs bool
	}{
		{
			name: "Save sorts available pairs before persisting",
			config: func() *Config {
				return newConfigWithPairs("deterministic-pairs-test", currency.Pairs{
					currency.NewPairWithDelimiter("ETH", "USD", "-"),
					currency.NewPairWithDelimiter("ADA", "USD", "-"),
					currency.NewPairWithDelimiter("BTC", "USD", "-"),
				})
			},
			wantProviderCalled: true,
			wantSortedPairs:    "ADA-USD,BTC-USD,ETH-USD",
			checkSavedPayload:  true,
		},
		{
			name: "Save sorts pairs before writer provider errors",
			config: func() *Config {
				return newConfigWithPairs("sort-before-writer-provider-error", currency.Pairs{
					currency.NewPairWithDelimiter("ETH", "USD", "-"),
					currency.NewPairWithDelimiter("ADA", "USD", "-"),
				})
			},
			writerErr:          expectedWriterProviderErr,
			wantProviderCalled: true,
			wantErr:            expectedWriterProviderErr,
			wantSortedPairs:    "ADA-USD,ETH-USD",
			checkInMemoryPairs: true,
		},
		{
			name: "Save returns write errors",
			config: func() *Config {
				return &Config{}
			},
			writerFactory: func(_ *bytes.Buffer) io.Writer {
				return failingWriter{}
			},
			wantProviderCalled: true,
			wantErr:            io.ErrClosedPipe,
		},
		{
			name: "Save returns encryption errors before requesting writer",
			config: func() *Config {
				return &Config{
					EncryptConfig: fileEncryptionEnabled,
					sessionDK:     []byte("short-key"),
				}
			},
			wantAnyErr: true,
		},
		{
			name: "Save returns encryption key provider errors before requesting writer",
			config: func() *Config {
				return &Config{
					EncryptConfig: fileEncryptionEnabled,
					EncryptionKeyProvider: func(_ bool) ([]byte, error) {
						return nil, io.EOF
					},
				}
			},
			wantErr: io.EOF,
		},
		{
			name: "Save returns marshal errors before requesting writer",
			config: func() *Config {
				return &Config{
					BankAccounts: []banking.Account{
						{
							BankCode: math.NaN(),
						},
					},
				}
			},
			wantAnyErr: true,
		},
		{
			name: "Save returns key derivation errors before requesting writer",
			config: func() *Config {
				return &Config{
					EncryptConfig: fileEncryptionEnabled,
					EncryptionKeyProvider: func(_ bool) ([]byte, error) {
						return nil, nil
					},
				}
			},
			wantAnyErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := tc.config()
			var payload bytes.Buffer
			providerCalled := false

			writerFactory := tc.writerFactory
			if writerFactory == nil {
				writerFactory = func(p *bytes.Buffer) io.Writer { return p }
			}

			err := cfg.Save(func() (io.Writer, error) {
				providerCalled = true
				return writerFactory(&payload), tc.writerErr
			})

			switch {
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr, "Save must return the expected error")
			case tc.wantAnyErr:
				require.Error(t, err, "Save must return an error")
			default:
				require.NoError(t, err, "Save must not error")
			}

			assert.Equal(t, tc.wantProviderCalled, providerCalled, "Writer provider invocation should match expectations")

			if tc.checkSavedPayload {
				var persisted Config
				err = json.Unmarshal(payload.Bytes(), &persisted)
				require.NoError(t, err, "json.Unmarshal must not error when reading saved config payload")

				got := persisted.Exchanges[0].CurrencyPairs.Pairs[asset.Spot].Available.Join()
				assert.Equal(t, tc.wantSortedPairs, got, "Saved config should contain sorted available pairs")
			}

			if tc.checkInMemoryPairs {
				got := cfg.Exchanges[0].CurrencyPairs.Pairs[asset.Spot].Available.Join()
				assert.Equal(t, tc.wantSortedPairs, got, "Save should sort available pairs before requesting a writer")
			}
		})
	}
}

func TestSortAvailablePairs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		cfg           *Config
		checkSorted   bool
		exchangeIdx   int
		wantAvailable string
	}{
		{
			name: "sorts exchanges with pair managers and skips nil managers",
			cfg: &Config{
				Exchanges: []Exchange{
					{Name: "skip-nil-manager"},
					{
						Name: "sort-manager",
						CurrencyPairs: &currency.PairsManager{
							Pairs: currency.FullStore{
								asset.Spot: {
									Available: currency.Pairs{
										currency.NewPairWithDelimiter("ETH", "USD", "-"),
										currency.NewPairWithDelimiter("ADA", "USD", "-"),
									},
								},
							},
						},
					},
				},
			},
			checkSorted:   true,
			exchangeIdx:   1,
			wantAvailable: "ADA-USD,ETH-USD",
		},
		{
			name: "no exchanges is a noop",
			cfg:  &Config{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.NotPanics(t, tc.cfg.sortAvailablePairs, "sortAvailablePairs should not panic")

			if tc.checkSorted {
				got := tc.cfg.Exchanges[tc.exchangeIdx].CurrencyPairs.Pairs[asset.Spot].Available.Join()
				assert.Equal(t, tc.wantAvailable, got, "sortAvailablePairs should sort available pairs")
			}
		})
	}
}

func TestCloseWriteCloser(t *testing.T) {
	t.Parallel()

	assert.NotPanics(t, func() {
		closeWriteCloser(nil)
	}, "closeWriteCloser should not panic with nil writers")
	assert.NotPanics(t, func() {
		closeWriteCloser(noopWriteCloser{})
	}, "closeWriteCloser should not panic with closers returning nil")
	assert.NotPanics(t, func() {
		closeWriteCloser(closeErrorWriteCloser{})
	}, "closeWriteCloser should not panic with closers returning errors")
}

func TestCheckConnectionMonitorConfig(t *testing.T) {
	t.Parallel()

	var c Config
	c.CheckConnectionMonitorConfig()

	assert.Equal(t, connchecker.DefaultCheckInterval, c.ConnectionMonitor.CheckInterval)
	assert.Equal(t, connchecker.DefaultDNSList, c.ConnectionMonitor.DNSList)
	assert.Equal(t, connchecker.DefaultDomainList, c.ConnectionMonitor.PublicDomainList)
}

func TestDefaultFilePath(t *testing.T) {
	// This is tricky to test because we're dealing with a config file stored
	// in a persons default directory and to properly test it, it would
	// require causing os.Stat to return !os.IsNotExist and os.IsNotExist (which
	// means moving a users config file around), a way of getting around this is
	// to pass the datadir as a param line but adds a burden to everyone who
	// uses it
	t.Parallel()
	result := DefaultFilePath()
	if !strings.Contains(result, File) &&
		!strings.Contains(result, EncryptedFile) {
		t.Error("result should have contained config.json or config.dat")
	}
}

func TestGetFilePath(t *testing.T) {
	t.Parallel()
	expected := "blah.json"
	result, wasDefault, _ := GetFilePath("blah.json")
	if result != "blah.json" {
		t.Errorf("TestGetFilePath: expected %s got %s", expected, result)
	}
	if wasDefault {
		t.Errorf("TestGetFilePath: expected non-default")
	}

	expected = DefaultFilePath()
	result, wasDefault, err := GetFilePath("")
	if file.Exists(expected) {
		if err != nil || result != expected {
			t.Errorf("TestGetFilePath: expected %s got %s", expected, result)
		}
		if !wasDefault {
			t.Errorf("TestGetFilePath: expected default file")
		}
	} else if err == nil {
		t.Error("Expected error when default config file does not exist")
	}
}

func TestCheckRemoteControlConfig(t *testing.T) {
	t.Parallel()
	var c Config
	c.RemoteControl = RemoteControlConfig{}
	c.CheckRemoteControlConfig()
	assert.Equal(t, "admin", c.RemoteControl.Username, "Username default should be set correctly")
	assert.Equal(t, "Password", c.RemoteControl.Password, "Password default should be set correctly")
	assert.Equal(t, "localhost:9052", c.RemoteControl.GRPC.ListenAddress, "ListenAddress default should be set correctly")
	assert.Equal(t, "localhost:9053", c.RemoteControl.GRPC.GRPCProxyListenAddress, "GRPCProxyListenAddress default should be set correctly")
	assert.False(t, c.RemoteControl.GRPC.Enabled, "gRPC default should be set correctly")
	assert.False(t, c.RemoteControl.GRPC.GRPCProxyEnabled, "gRPCProxyEnabled default should be set correctly")
	c.RemoteControl.GRPC.GRPCProxyEnabled = true
	c.CheckRemoteControlConfig()
	assert.False(t, c.RemoteControl.GRPC.GRPCProxyEnabled, "gRPCProxyEnabled should be set to false when gRPC is not enabled")
	c.RemoteControl.GRPC.Enabled = true
	c.RemoteControl.GRPC.GRPCProxyEnabled = true
	c.CheckRemoteControlConfig()
	assert.True(t, c.RemoteControl.GRPC.Enabled, "gRPC should be true")
	assert.True(t, c.RemoteControl.GRPC.GRPCProxyEnabled, "gRPCProxyEnabled should be true when gRPC is enabled")
}

func TestCheckConfig(t *testing.T) {
	t.Parallel()
	cp1 := currency.NewPair(currency.DOGE, currency.XRP)
	cp2 := currency.NewPair(currency.DOGE, currency.USD)
	cfg := &Config{
		Exchanges: []Exchange{
			{
				Name:    testFakeExchangeName,
				Enabled: true,
				BaseCurrencies: currency.Currencies{
					currency.USD,
				},
				CurrencyPairs: &currency.PairsManager{
					RequestFormat:   nil,
					ConfigFormat:    nil,
					UseGlobalFormat: false,
					LastUpdated:     0,
					Pairs: map[asset.Item]*currency.PairStore{
						asset.Spot: {
							AssetEnabled:  true,
							Available:     currency.Pairs{cp1, cp2},
							Enabled:       currency.Pairs{cp1},
							ConfigFormat:  &currency.EMPTYFORMAT,
							RequestFormat: &currency.EMPTYFORMAT,
						},
					},
				},
			},
		},
	}
	if err := cfg.CheckConfig(); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateConfig(t *testing.T) {
	var c Config
	fixture, err := os.ReadFile(TestFile)
	require.NoError(t, err, "ReadFile must not error for config fixture")
	configCopy := filepath.Join(t.TempDir(), "configtest.json")
	require.NoError(t, os.WriteFile(configCopy, fixture, 0o600), "WriteFile must not error for copied config fixture")

	require.NoError(t, c.LoadConfig(configCopy, true), "LoadConfig must not error")
	newCfg := c
	require.NoError(t, c.UpdateConfig(configCopy, &newCfg, true), "UpdateConfig must not error")

	if isGCTDocker := os.Getenv("GCT_DOCKER_CI"); isGCTDocker != "true" {
		require.Error(t, c.UpdateConfig("//non-existentpath\\", &newCfg, false), "UpdateConfig must error on non-existent path")
	}
}

func TestCheckLoggerConfig(t *testing.T) {
	t.Parallel()

	var c Config
	c.Logging = log.Config{}
	err := c.CheckLoggerConfig()
	if err != nil {
		t.Errorf("Failed to create default logger. Error: %s", err)
	}

	if !*c.Logging.Enabled {
		t.Error("unexpected result")
	}

	c.Logging.LoggerFileConfig.FileName = ""
	c.Logging.LoggerFileConfig.Rotate = nil
	c.Logging.LoggerFileConfig.MaxSize = -1
	c.Logging.AdvancedSettings.ShowLogSystemName = nil

	err = c.CheckLoggerConfig()
	if err != nil {
		t.Error(err)
	}

	if c.Logging.LoggerFileConfig.FileName != "log.txt" ||
		c.Logging.LoggerFileConfig.Rotate == nil ||
		c.Logging.LoggerFileConfig.MaxSize != 100 ||
		c.Logging.AdvancedSettings.ShowLogSystemName == nil ||
		*c.Logging.AdvancedSettings.ShowLogSystemName {
		t.Error("unexpected result")
	}
}

func TestDisableNTPCheck(t *testing.T) {
	t.Parallel()

	var c Config

	warn, err := c.SetNTPCheck(strings.NewReader("w\n"))
	if err != nil {
		t.Fatalf("to create ntpclient failed reason: %v", err)
	}

	if warn != "Time sync has been set to warn only" {
		t.Errorf("failed expected %v got %v", "Time sync has been set to warn only", warn)
	}
	alert, _ := c.SetNTPCheck(strings.NewReader("a\n"))
	if alert != "Time sync has been set to alert" {
		t.Errorf("failed expected %v got %v", "Time sync has been set to alert", alert)
	}

	disable, _ := c.SetNTPCheck(strings.NewReader("d\n"))
	if disable != "Future notifications for out of time sync has been disabled" {
		t.Errorf("failed expected %v got %v", "Future notifications for out of time sync has been disabled", disable)
	}

	_, err = c.SetNTPCheck(strings.NewReader(" "))
	if err.Error() != "EOF" {
		t.Errorf("failed expected EOF got: %v", err)
	}
}

func TestCheckDatabaseConfig(t *testing.T) {
	t.Parallel()

	var c Config
	if err := c.checkDatabaseConfig(); err != nil {
		t.Error(err)
	}

	if c.Database.Driver != database.DBSQLite3 ||
		c.Database.Database != database.DefaultSQLiteDatabase ||
		c.Database.Enabled {
		t.Error("unexpected results")
	}

	c.Database.Enabled = true
	c.Database.Driver = "mssqlisthebest"
	if err := c.checkDatabaseConfig(); err == nil {
		t.Error("unexpected result")
	}

	c.Database.Driver = database.DBSQLite3
	c.Database.Enabled = true
	if err := c.checkDatabaseConfig(); err != nil {
		t.Error(err)
	}
}

func TestCheckNTPConfig(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		NTPClient: NTPClientConfig{},
	}

	cfg.CheckNTPConfig()

	if cfg.NTPClient.Pool[0] != "pool.ntp.org:123" {
		t.Error("ntpclient with no valid pool should default to pool.ntp.org")
	}

	if cfg.NTPClient.AllowedDifference == nil {
		t.Error("ntpclient with nil alloweddifference should default to sane value")
	}

	if cfg.NTPClient.AllowedNegativeDifference == nil {
		t.Error("ntpclient with nil allowednegativedifference should default to sane value")
	}
}

func TestCheckCurrencyConfigValues(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Currency: currency.Config{},
	}
	cfg.Currency.ForexProviders = nil
	cfg.Currency.CryptocurrencyProvider = currency.Provider{}
	require.NoError(t, cfg.CheckCurrencyConfigValues(), "CheckCurrencyConfigValues must not error")
	assert.NotNil(t, cfg.Currency.ForexProviders, "CheckCurrencyConfigValues should populate ForexProviders")
	assert.Equal(t, DefaultUnsetAPIKey, cfg.Currency.CryptocurrencyProvider.APIKey, "CheckCurrencyConfigValues should set APIKey correctly")
	assert.Equal(t, "CoinMarketCap", cfg.Currency.CryptocurrencyProvider.Name, "CheckCurrencyConfigValues should set Name correctly")

	cfg.Currency.ForexProviders[0].Enabled = true
	cfg.Currency.ForexProviders[0].Name = "CurrencyConverter"
	cfg.Currency.ForexProviders[0].PrimaryProvider = true
	cfg.Cryptocurrencies = nil
	cfg.Currency.CurrencyPairFormat = nil
	cfg.CurrencyPairFormat = &currency.PairFormat{
		Uppercase: true,
	}
	cfg.Currency.FiatDisplayCurrency = currency.EMPTYCODE
	cfg.FiatDisplayCurrency = &currency.BTC
	cfg.Currency.CryptocurrencyProvider.Enabled = true
	require.NoError(t, cfg.CheckCurrencyConfigValues(), "CheckCurrencyConfigValues must not error")
	assert.True(t, cfg.Currency.CurrencyPairFormat.Uppercase, "CheckCurrencyConfigValues should set Uppercase correctly")

	cfg.Currency.CryptocurrencyProvider.Enabled = false
	cfg.Currency.CryptocurrencyProvider.APIKey = ""
	cfg.Currency.CryptocurrencyProvider.AccountPlan = ""
	cfg.FiatDisplayCurrency = &currency.BTC
	cfg.Currency.ForexProviders[0].Enabled = true
	cfg.Currency.ForexProviders[0].Name = "Name"
	cfg.Currency.ForexProviders[0].PrimaryProvider = true
	cfg.Cryptocurrencies = &currency.Currencies{}
	require.NoError(t, cfg.CheckCurrencyConfigValues(), "CheckCurrencyConfigValues must not error")
	assert.Nil(t, cfg.FiatDisplayCurrency, "CheckCurrencyConfigValues should clear FiatDisplayCurrency")
	assert.Equal(t, DefaultUnsetAPIKey, cfg.Currency.CryptocurrencyProvider.APIKey, "CheckCurrencyConfigValues should set APIKey correctly")
	assert.Equal(t, DefaultAccountPlan, cfg.Currency.CryptocurrencyProvider.AccountPlan, "CheckCurrencyConfigValues should set AccountPlan correctly")
}

func TestCheckCurrencyConfigValuesAccountPlan(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "accountPlan", DefaultUnsetAccountPlan, "DefaultUnsetAccountPlan should preserve the legacy config placeholder")

	for _, tc := range []struct {
		name     string
		input    string
		expected string
	}{
		{name: "empty", expected: "basic"},
		{name: "legacy placeholder", input: " AccountPlan ", expected: "basic"},
		{name: "current", input: "growth", expected: "growth"},
		{name: "unknown", input: "custom", expected: "custom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := Config{
				Currency: currency.Config{
					CryptocurrencyProvider: currency.Provider{
						Name:        "CoinMarketCap",
						AccountPlan: tc.input,
					},
				},
			}

			require.NoError(t, cfg.CheckCurrencyConfigValues(), "CheckCurrencyConfigValues must not error")
			assert.Equal(t, tc.expected, cfg.Currency.CryptocurrencyProvider.AccountPlan, "CheckCurrencyConfigValues should canonicalise AccountPlan correctly")
		})
	}
}

func TestPreengineConfigUpgrade(t *testing.T) {
	t.Parallel()
	err := new(Config).LoadConfig("../testdata/preengine_config.json", false)
	require.NoError(t, err)
}

func TestRemoveExchange(t *testing.T) {
	t.Parallel()
	var c Config
	const testExchangeName = "0xBAAAAAAD"
	c.Exchanges = append(c.Exchanges, Exchange{
		Name: testExchangeName,
	})
	_, err := c.GetExchangeConfig(testExchangeName)
	if err != nil {
		t.Fatal(err)
	}
	if success := c.RemoveExchange(testExchangeName); !success {
		t.Fatal("exchange should of been removed")
	}
	_, err = c.GetExchangeConfig(testExchangeName)
	if err == nil {
		t.Fatal("non-existent exchange should throw an error")
	}
	if success := c.RemoveExchange("1D10TH0RS3"); success {
		t.Fatal("exchange shouldn't exist")
	}
}

func TestGetDataPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		dir  string
		elem []string
		want string
	}{
		{
			name: "empty",
			dir:  "",
			elem: []string{},
			want: common.GetDefaultDataDir(runtime.GOOS),
		},
		{
			name: "empty a b",
			dir:  "",
			elem: []string{"a", "b"},
			want: filepath.Join(common.GetDefaultDataDir(runtime.GOOS), "a", "b"),
		},
		{
			name: "target",
			dir:  "target",
			elem: []string{"a", "b"},
			want: filepath.Join("target", "a", "b"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			t.Helper()
			c := &Config{
				DataDirectory: tt.dir,
			}
			if got := c.GetDataPath(tt.elem...); got != tt.want {
				t.Errorf("Config.GetDataPath() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMigrateConfig(t *testing.T) {
	type args struct {
		configFile string
		targetDir  string
	}

	dir := t.TempDir()

	tests := []struct {
		name    string
		setup   func(t *testing.T)
		args    args
		want    string
		wantErr error
	}{
		{
			name: "nonexisting",
			args: args{
				configFile: "not-exists.json",
			},
			wantErr: os.ErrNotExist,
		},
		{
			name: "source present, no target dir",
			setup: func(t *testing.T) {
				t.Helper()
				test, err := os.Create(filepath.Join(dir, "test.json"))
				require.NoError(t, err, "os.Create must not error")
				require.NoError(t, test.Close(), "file Close must not error")
			},
			args: args{
				configFile: filepath.Join(dir, "test.json"),
				targetDir:  filepath.Join(dir, "new"),
			},
			want: filepath.Join(dir, "new", File),
		},
		{
			name: "source same as target",
			setup: func(t *testing.T) {
				t.Helper()
				err := file.Write(filepath.Join(dir, File), nil)
				require.NoError(t, err, "file.Write must not error")
			},
			args: args{
				configFile: filepath.Join(dir, File),
				targetDir:  dir,
			},
			want: filepath.Join(dir, File),
		},
		{
			name: "source and target present",
			setup: func(t *testing.T) {
				t.Helper()
				err := file.Write(filepath.Join(dir, File), nil)
				require.NoError(t, err, "file.Write must not error")
				err = file.Write(filepath.Join(dir, "src", EncryptedFile), nil)
				require.NoError(t, err, "file.Write must not error")
			},
			args: args{
				configFile: filepath.Join(dir, "src", EncryptedFile),
				targetDir:  dir,
			},
			want:    filepath.Join(dir, "src", EncryptedFile),
			wantErr: nil, // We only expect warning
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.setup != nil {
				tt.setup(t)
			}
			got, err := migrateConfig(tt.args.configFile, tt.args.targetDir)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr, "migrateConfig must error correctly")
			} else {
				require.NoError(t, err, "migrateConfig must not error")
				require.Equal(t, tt.want, got, "migrateConfig must return the correct file")
				require.Truef(t, file.Exists(got), "migrateConfig return file %q must exist", got)
			}
		})
	}
}

func TestExchangeConfigValidate(t *testing.T) {
	err := (*Exchange)(nil).Validate()
	require.ErrorIs(t, err, errExchangeConfigIsNil)

	err = (&Exchange{}).Validate()
	require.NoError(t, err)
}

func TestGetDefaultSyncManagerConfig(t *testing.T) {
	t.Parallel()
	cfg := GetDefaultSyncManagerConfig()
	if cfg == (SyncManagerConfig{}) {
		t.Error("expected config")
	}
	if cfg.TimeoutREST != DefaultSyncerTimeoutREST {
		t.Errorf("expected %v, received %v", DefaultSyncerTimeoutREST, cfg.TimeoutREST)
	}
}

func TestCheckSyncManagerConfig(t *testing.T) {
	t.Parallel()
	c := Config{}
	if c.SyncManagerConfig != (SyncManagerConfig{}) {
		t.Error("expected empty config")
	}
	c.CheckSyncManagerConfig()
	if c.SyncManagerConfig.TimeoutREST != DefaultSyncerTimeoutREST {
		t.Error("expected default config")
	}
	c.SyncManagerConfig.TimeoutWebsocket = -1
	c.SyncManagerConfig.PairFormatDisplay = nil
	c.SyncManagerConfig.TimeoutREST = -1
	c.SyncManagerConfig.NumWorkers = -1
	c.CurrencyPairFormat = &currency.PairFormat{
		Uppercase: true,
	}
	c.CheckSyncManagerConfig()
	if c.SyncManagerConfig.TimeoutWebsocket != DefaultSyncerTimeoutWebsocket {
		t.Errorf("received %v expected %v", c.SyncManagerConfig.TimeoutWebsocket, DefaultSyncerTimeoutWebsocket)
	}
	if c.SyncManagerConfig.PairFormatDisplay == nil {
		t.Errorf("received %v expected %v", c.SyncManagerConfig.PairFormatDisplay, c.CurrencyPairFormat)
	}
	if c.SyncManagerConfig.TimeoutREST != DefaultSyncerTimeoutREST {
		t.Errorf("received %v expected %v", c.SyncManagerConfig.TimeoutREST, DefaultSyncerTimeoutREST)
	}
	if c.SyncManagerConfig.NumWorkers != DefaultSyncerWorkers {
		t.Errorf("received %v expected %v", c.SyncManagerConfig.NumWorkers, DefaultSyncerWorkers)
	}
}
