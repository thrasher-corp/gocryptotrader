package v25_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	migration "github.com/thrasher-corp/gocryptotrader/config/versions/v25"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/configversion"
)

func TestDeploy(t *testing.T) {
	t.Parallel()
	before := `{"portfolioAddresses":{"addresses":[],"providers":[{"name":"Ethplorer","enabled":true},{"name":"XRPScan","enabled":true},{"name":"CryptoID","enabled":false,"apiKey":"Key"}]}}`
	after := `{"portfolioAddresses":{"addresses":[],"providers":[{"name":"Ethplorer","enabled":true},{"name":"XRPScan","enabled":true},{"name":"CryptoID","enabled":false,"apiKey":"Key"},{"name":"NanoNode","enabled":true}]}}`
	configversion.Migrate(t, new(migration.Version), before, after, before)
}

func TestDeployEmptyProviders(t *testing.T) {
	t.Parallel()
	before := `{"portfolioAddresses":{"providers":[]}}`
	configversion.Migrate(t, new(migration.Version), before, `{"portfolioAddresses":{"providers":[{"name":"NanoNode","enabled":true}]}}`, before)
}

func TestUpgradeConfig(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, config string
	}{
		{"provider already listed, settings kept", `{"portfolioAddresses":{"providers":[{"name":"nanonode","enabled":false}]}}`},
		{"no providers list", `{"portfolioAddresses":{"addresses":[]}}`},
		{"no portfolio", `{"exchanges":[]}`},
		{"providers not a list", `{"portfolioAddresses":{"providers":null}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := new(migration.Version).UpgradeConfig(t.Context(), []byte(tc.config))
			require.NoError(t, err, "UpgradeConfig must not error")
			assert.JSONEq(t, tc.config, string(out), "UpgradeConfig should leave the config unchanged")
		})
	}
}

func TestDowngradeConfig(t *testing.T) {
	t.Parallel()
	out, err := new(migration.Version).DowngradeConfig(t.Context(), []byte(`{"portfolioAddresses":{"providers":[{"name":"NanoNode","enabled":false},{"name":"XRPScan","enabled":true}]}}`))
	require.NoError(t, err, "DowngradeConfig must not error")
	assert.JSONEq(t, `{"portfolioAddresses":{"providers":[{"name":"XRPScan","enabled":true}]}}`, string(out), "DowngradeConfig should remove only the NanoNode provider")

	unchanged := `{"portfolioAddresses":{"addresses":[]}}`
	out, err = new(migration.Version).DowngradeConfig(t.Context(), []byte(unchanged))
	require.NoError(t, err, "DowngradeConfig must not error")
	assert.JSONEq(t, unchanged, string(out), "DowngradeConfig should leave a config without providers unchanged")
}
