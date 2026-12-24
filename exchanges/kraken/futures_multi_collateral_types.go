package kraken

import (
	"time"

	"github.com/thrasher-corp/gocryptotrader/currency"
)

// FuturesPNLCurrencyPreferencesResponse holds the currency each multi-collateral contract pays realised profit in
type FuturesPNLCurrencyPreferencesResponse struct {
	// AccountWidePNLCurrency is the currency of every contract without a preference of its own, which is the
	// platform's currency for an account that has never chosen one
	AccountWidePNLCurrency currency.Code `json:"accountWidePnlCurrency"`
	// Preferences holds the contracts that override AccountWidePNLCurrency, including those set to the platform's
	// currency
	Preferences []FuturesPNLCurrencyPreference `json:"preferences"`
	ServerTime  time.Time                      `json:"serverTime"`
}

// FuturesPNLCurrencyPreference is the currency a contract pays realised profit in
type FuturesPNLCurrencyPreference struct {
	Symbol      string        `json:"symbol"`
	PNLCurrency currency.Code `json:"pnlCurrency"`
}

// FuturesSetPreferenceResponse holds the server time of a preference change
type FuturesSetPreferenceResponse struct {
	ServerTime time.Time `json:"serverTime"`
}

// FuturesLeverageSettingsResponse holds the configured leverage preferences
type FuturesLeverageSettingsResponse struct {
	LeveragePreferences []FuturesLeverageSetting `json:"leveragePreferences"`
	ServerTime          time.Time                `json:"serverTime"`
}

// FuturesLeverageSetting is a contract's maximum leverage
type FuturesLeverageSetting struct {
	Symbol          string  `json:"symbol"`
	MaximumLeverage float64 `json:"maxLeverage"`
	// MarginMode is the margin mode MaximumLeverage applies in, isolated or cross
	MarginMode string `json:"marginMode"`
}

// FuturesLeverageSettingRequest holds the parameters of Set leverage settings
type FuturesLeverageSettingRequest struct {
	Symbol currency.Pair
	// MaximumLeverage caps the contract's leverage in the margin mode MarginMode gives; zero sets it to plain cross margin
	MaximumLeverage float64
	// MarginMode is isolated, which Kraken defaults to, isolating the position at MaximumLeverage, or cross, keeping the
	// position cross margined with its initial margin floored at 1 / MaximumLeverage
	MarginMode string
}
