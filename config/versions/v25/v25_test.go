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
	for _, tc := range []struct {
		name, providers string
	}{
		{"default list", `{"name":"Ethplorer","enabled":true},{"name":"XRPScan","enabled":true},{"name":"CryptoID","enabled":false,"apiKey":"Key"}`},
		{"CryptoID turned on", `{"name":"Ethplorer","enabled":true},{"name":"XRPScan","enabled":true},{"name":"CryptoID","enabled":true,"apiKey":"abc"}`},
		{"names in another case", `{"name":"ethplorer","enabled":true},{"name":"XRPSCAN","enabled":true}`},
		{"XRPScan listed twice, the second turned off", `{"name":"Ethplorer","enabled":true},{"name":"XRPScan","enabled":true},{"name":"XRPScan","enabled":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := `{"portfolioAddresses":{"addresses":[],"providers":[` + tc.providers + `]}}`
			after := `{"portfolioAddresses":{"addresses":[],"providers":[` + tc.providers + `,{"name":"NanoNode","enabled":true}]}}`
			configversion.Migrate(t, new(migration.Version), before, after, before)
		})
	}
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
		{"provider already listed beside the defaults", `{"portfolioAddresses":{"providers":[{"name":"Ethplorer","enabled":true},{"name":"XRPScan","enabled":true},{"name":"nanonode","enabled":false}]}}`},
		{"emptied list", `{"portfolioAddresses":{"providers":[]}}`},
		{"every provider turned off", `{"portfolioAddresses":{"providers":[{"name":"Ethplorer","enabled":false},{"name":"XRPScan","enabled":false},{"name":"CryptoID","enabled":false}]}}`},
		{"Ethplorer turned off", `{"portfolioAddresses":{"providers":[{"name":"Ethplorer","enabled":false},{"name":"XRPScan","enabled":true}]}}`},
		{"Ethplorer removed", `{"portfolioAddresses":{"providers":[{"name":"XRPScan","enabled":true}]}}`},
		{"XRPScan turned off", `{"portfolioAddresses":{"providers":[{"name":"Ethplorer","enabled":true},{"name":"XRPScan","enabled":false}]}}`},
		{"XRPScan removed", `{"portfolioAddresses":{"providers":[{"name":"Ethplorer","enabled":true}]}}`},
		{"XRPScan without an enabled flag", `{"portfolioAddresses":{"providers":[{"name":"Ethplorer","enabled":true},{"name":"XRPScan"}]}}`},
		{"XRPScan listed twice, the first turned off", `{"portfolioAddresses":{"providers":[{"name":"Ethplorer","enabled":true},{"name":"XRPScan","enabled":false},{"name":"XRPScan","enabled":true}]}}`},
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
