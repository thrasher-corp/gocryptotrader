package v25

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
)

func TestProviders(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, config, entries string
		ok                    bool
		err                   error
	}{
		{name: "entries in order", config: `{"portfolioAddresses":{"providers":[{"name":"A"},{"name":"B"}]}}`, entries: `{"name":"A"},{"name":"B"}`, ok: true},
		{name: "empty list", config: `{"portfolioAddresses":{"providers":[]}}`, ok: true},
		{name: "no list", config: `{"portfolioAddresses":{}}`},
		{name: "not a list", config: `{"portfolioAddresses":{"providers":null}}`},
		{name: "list cut short", config: `{"portfolioAddresses":{"providers":[{"name":"A"}`, err: common.ErrGettingField},
		{name: "entries without a comma", config: `{"portfolioAddresses":{"providers":[{"name":"A"} {"name":"B"}]}}`, err: common.ErrGettingField},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entries, ok, err := providers([]byte(tc.config))
			require.ErrorIs(t, err, tc.err, "providers must return the expected error")
			assert.Equal(t, tc.ok, ok, "providers should report whether the config has a list")
			assert.Equal(t, tc.entries, string(bytes.Join(entries, []byte{','})), "providers should return the entries in order")

			_, err = new(Version).UpgradeConfig(t.Context(), []byte(tc.config))
			assert.ErrorIs(t, err, tc.err, "UpgradeConfig should return the error from providers")
			_, err = new(Version).DowngradeConfig(t.Context(), []byte(tc.config))
			assert.ErrorIs(t, err, tc.err, "DowngradeConfig should return the error from providers")
		})
	}
}

func TestIsNanoNode(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, entry string
		expected    bool
	}{
		{name: "NanoNode", entry: `{"name":"NanoNode","enabled":true}`, expected: true},
		{name: "lower case", entry: `{"name":"nanonode"}`, expected: true},
		{name: "another provider", entry: `{"name":"XRPScan"}`},
		{name: "no name", entry: `{"enabled":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, isNanoNode([]byte(tc.entry)), "isNanoNode should match only the NanoNode provider")
		})
	}
}

func TestSetProviders(t *testing.T) {
	t.Parallel()

	t.Run("replaces the list", func(t *testing.T) {
		t.Parallel()
		out, err := setProviders([]byte(`{"portfolioAddresses":{"providers":[{"name":"C"}],"verbose":true}}`), [][]byte{[]byte(`{"name":"A"}`), []byte(`{"name":"B"}`)})
		require.NoError(t, err, "setProviders must not error")
		assert.JSONEq(t, `{"portfolioAddresses":{"providers":[{"name":"A"},{"name":"B"}],"verbose":true}}`, string(out), "setProviders should replace only the list")
	})

	t.Run("config is not an object", func(t *testing.T) {
		t.Parallel()
		out, err := setProviders([]byte(`null`), nil)
		require.ErrorIs(t, err, common.ErrSettingField, "setProviders must return the expected error")
		assert.Equal(t, `null`, string(out), "setProviders should return the config unedited")
	})
}
