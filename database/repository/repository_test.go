package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

func TestGetSQLDialect(t *testing.T) {
	for _, tc := range []struct {
		driver         string
		expectedReturn string
	}{
		{
			"postgresql",
			database.DBPostgreSQL,
		},
		{
			"sqlite",
			database.DBSQLite3,
		},
		{
			"sqlite3",
			database.DBSQLite3,
		},
		{
			"invalid",
			database.DBInvalidDriver,
		},
	} {
		t.Run(tc.driver, func(t *testing.T) {
			cfg := &database.Config{
				Driver: tc.driver,
			}
			require.NoError(t, database.DB.SetConfig(cfg))
			assert.Equal(t, tc.expectedReturn, GetSQLDialect())
		})
	}
}

func TestIsPairIncomplete(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, assetType, base, quote string
		exp                          bool
	}{
		{name: "a spot pair", assetType: asset.Spot.String(), base: "BTC", quote: "USD"},
		{name: "a spot base alone", assetType: asset.Spot.String(), base: "BTC", exp: true},
		{name: "a spot quote alone", assetType: asset.Spot.String(), quote: "USD", exp: true},
		{name: "a margin base alone", assetType: asset.Margin.String(), base: "BTC", exp: true},
		{name: "a funding currency", assetType: asset.MarginFunding.String(), base: "USD"},
		{name: "a funding currency, its asset type capitalised", assetType: "MarginFunding", base: "USD"},
		{name: "a funding quote alone", assetType: asset.MarginFunding.String(), quote: "USD", exp: true},
		{name: "no funding currency", assetType: asset.MarginFunding.String(), exp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, IsPairIncomplete(tc.assetType, tc.base, tc.quote), "IsPairIncomplete should report whether the asset type needs another currency")
		})
	}
}
