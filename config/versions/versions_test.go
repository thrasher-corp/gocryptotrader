package versions

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"testing"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	v0 "github.com/thrasher-corp/gocryptotrader/config/versions/v0"
	v1 "github.com/thrasher-corp/gocryptotrader/config/versions/v1"
	v2 "github.com/thrasher-corp/gocryptotrader/config/versions/v2"
)

func TestNewManager(t *testing.T) {
	t.Parallel()
	m := newManager()
	require.NotEmpty(t, m.versions, "newManager must register config versions")
	for i, v := range m.versions {
		if v == nil {
			continue // TestVersionContinuity reports gaps
		}
		t.Run("v"+strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, "*v"+strconv.Itoa(i)+".Version", fmt.Sprintf("%T", v), "newManager should register the version under its own number")
		})
	}
}

func TestDeploy(t *testing.T) {
	t.Parallel()
	m := manager{}
	_, err := m.Deploy(t.Context(), []byte(``), UseLatestVersion)
	assert.ErrorIs(t, err, errNoVersions)

	m.registerVersion(1, &TestVersion1{})
	_, err = m.Deploy(t.Context(), []byte(``), UseLatestVersion)
	require.ErrorIs(t, err, errVersionIncompatible)

	m = manager{}

	m.registerVersion(0, &v0.Version{})
	m.registerVersion(1, &v1.Version{})
	_, err = m.Deploy(t.Context(), []byte(`not an object`), UseLatestVersion)
	require.ErrorIs(t, err, jsonparser.KeyPathNotFoundError, "Must throw the correct error trying to add version to bad json")
	require.ErrorIs(t, err, common.ErrSettingField, "Must throw the correct error trying to add version to bad json")
	require.ErrorContains(t, err, "version", "Must throw the correct error trying to add version to bad json")

	_, err = m.Deploy(t.Context(), []byte(`{"version":"not an int"}`), UseLatestVersion)
	require.ErrorIs(t, err, common.ErrGettingField, "Must throw the correct error trying to get version from bad json")

	_, err = m.Deploy(t.Context(), []byte(`{"version":65535}`), UseLatestVersion)
	require.ErrorIs(t, err, errConfigVersionMax, "Must throw the correct error when version is too high")

	_, err = m.Deploy(t.Context(), []byte(`{"version":-1}`), UseLatestVersion)
	require.ErrorIs(t, err, errConfigVersionNegative, "Must throw the correct error when version is negative")

	in := []byte(`{"version":0,"exchanges":[{"name":"Juan"}]}`)
	j, err := m.Deploy(t.Context(), in, UseLatestVersion)
	require.NoError(t, err)
	assert.Contains(t, string(j), `"version": 1`)

	j2, err := m.Deploy(t.Context(), j, UseLatestVersion)
	require.NoError(t, err, "Deploy the same version again must not error")
	require.Equal(t, string(j2), string(j), "Deploy the same version again must not change config")

	t.Run("config already at an earlier requested version", func(t *testing.T) {
		t.Parallel()
		twoVersions := manager{}
		twoVersions.registerVersion(0, &v0.Version{})
		twoVersions.registerVersion(1, &v1.Version{})
		v0Config := []byte(`{"version":0,"exchanges":[{"name":"Juan"}]}`)
		out, err := twoVersions.Deploy(t.Context(), v0Config, 0)
		require.NoError(t, err, "Deploy must not error for a config already at the requested version")
		assert.Equal(t, v0Config, out, "Deploy should return a config already at an earlier requested version unchanged")
	})

	_, err = m.Deploy(t.Context(), j, 2)
	assert.ErrorIs(t, err, errTargetVersion, "Downgrade to a unregistered version should not be allowed")

	m.versions = append(m.versions, &TestVersion2{ConfigErr: true, ExchErr: false})
	_, err = m.Deploy(t.Context(), j, UseLatestVersion)
	require.ErrorIs(t, err, errUpgrade)

	m.versions[len(m.versions)-1] = &TestVersion2{ConfigErr: false, ExchErr: true}
	_, err = m.Deploy(t.Context(), in, UseLatestVersion)
	require.Implements(t, (*ExchangeVersion)(nil), m.versions[1])
	require.ErrorIs(t, err, errUpgrade)
	require.ErrorContains(t, err, "for \"Juan\"")

	j2, err = m.Deploy(t.Context(), j, 0)
	require.NoError(t, err)
	assert.Contains(t, string(j2), `"version": 0`, "Explicit downgrade should work correctly")

	m.versions = m.versions[:1]
	_, err = m.Deploy(t.Context(), j, UseLatestVersion)
	assert.ErrorIs(t, err, errConfigVersionUnavail, "Config version ahead of latest version should error")
}

// TestExchangeDeploy exercises exchangeDeploy
// There are a number of error paths we can't currently cover without exposing unacceptable risks to the hot-paths as well
func TestExchangeDeploy(t *testing.T) {
	t.Parallel()
	m := manager{}
	_, err := m.Deploy(t.Context(), []byte(``), UseLatestVersion)
	assert.ErrorIs(t, err, errNoVersions)

	v := &TestVersion2{}
	in := []byte(`{"version":0,"exchanges":[{}]}`)
	_, err = exchangeDeploy(t.Context(), v, ExchangeVersion.UpgradeExchange, in)
	require.ErrorIs(t, err, errModifyingExchange)
	require.ErrorIs(t, err, common.ErrGettingField)
	require.ErrorIs(t, err, jsonparser.KeyPathNotFoundError)
	require.ErrorContains(t, err, "`name`")
	require.ErrorContains(t, err, "[0]")

	in = []byte(`{"version":0,"exchanges":[{"name":"Juan"},{"name":"Megashaft"}]}`)
	_, err = exchangeDeploy(t.Context(), v, ExchangeVersion.UpgradeExchange, in)
	require.NoError(t, err)

	t.Run("migration reuses its output buffer", func(t *testing.T) {
		t.Parallel()
		const input = `{"version":0, "exchanges": [ {"name":"Juan","id":1}, {"name":"Other"}, {"name":"JUAN","id":2,"obsolete":true} ], "enabled":true}`
		const want = `{"version":0, "exchanges": [ {"name":"Juan","number":1}, {"name":"Other"}, {"name":"Juan","number":2} ], "enabled":true}`
		var buf [64]byte
		migrate := func(_ ExchangeVersion, _ context.Context, exchange []byte) ([]byte, error) {
			id, err := jsonparser.GetInt(exchange, "id")
			if err != nil {
				return nil, err
			}
			return fmt.Appendf(buf[:0], `{"name":"Juan","number":%d}`, id), nil
		}
		got, err := exchangeDeploy(t.Context(), v, migrate, []byte(input))
		require.NoError(t, err, "exchangeDeploy must allow replacements of different sizes")
		//nolint:testifylint // JSONEq would miss changes to the whitespace between exchanges.
		assert.Equal(t, want, string(got), "exchangeDeploy should keep both results and preserve the surrounding bytes")
	})

	t.Run("migration edits an exchange in place", func(t *testing.T) {
		t.Parallel()
		const input = `{"exchanges":[{"name":"Juan"}]}`
		data := []byte(input)
		migrate := func(_ ExchangeVersion, _ context.Context, exchange []byte) ([]byte, error) {
			copy(exchange, `{"name":"Jane"}`)
			return exchange, nil
		}
		got, err := exchangeDeploy(t.Context(), v, migrate, data)
		require.NoError(t, err, "exchangeDeploy must allow an in-place update")
		assert.JSONEq(t, `{"exchanges":[{"name":"Jane"}]}`, string(got), "exchangeDeploy should apply the update")
		assert.JSONEq(t, input, string(data), "exchangeDeploy should leave the input intact")
	})

	t.Run("entry that isn't an object", func(t *testing.T) {
		t.Parallel()
		// Invalid JSON that jsonparser still walks: the first entry is read as a number holding a name
		in := []byte(`{"exchanges":[-{"name":"Juan",{"name":"Juan"}]}`)
		out, err := exchangeDeploy(t.Context(), v, ExchangeVersion.UpgradeExchange, in)
		require.ErrorIs(t, err, errModifyingExchange, "exchangeDeploy must refuse an entry that isn't an object")
		assert.ErrorIs(t, err, jsonparser.MalformedArrayError, "exchangeDeploy should report a malformed array")
		assert.Equal(t, string(in), string(out), "exchangeDeploy should leave the entry unchanged")
	})

	t.Run("missing name between changed exchanges", func(t *testing.T) {
		t.Parallel()
		data := []byte(`{"exchanges":[{"name":"GDAX"},{},{"name":"GDAX"}]}`)
		got, err := exchangeDeploy(t.Context(), &v2.Version{}, ExchangeVersion.UpgradeExchange, data)
		require.ErrorIs(t, err, common.ErrGettingField, "exchangeDeploy must report the missing name")
		assert.ErrorContains(t, err, "[1]", "exchangeDeploy should identify the invalid exchange")
		assert.JSONEq(t, `{"exchanges":[{"name":"CoinbasePro"},{},{"name":"CoinbasePro"}]}`, string(got), "exchangeDeploy should still migrate both valid entries")
	})

	for _, name := range []string{"Juan", "JUAN", "juan", "jUaN", "Other"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			input := []byte(`{"exchanges":[{"name":"` + name + `"}]}`)
			for _, method := range []func(ExchangeVersion, context.Context, []byte) ([]byte, error){ExchangeVersion.UpgradeExchange, ExchangeVersion.DowngradeExchange} {
				_, err := exchangeDeploy(t.Context(), &TestVersion2{ExchErr: true}, method, input)
				if name == "Other" {
					require.NoError(t, err, "unrelated exchanges must not be selected")
				} else {
					require.ErrorIs(t, err, errModifyingExchange, "all accepted capitalisations must select the migration")
				}
			}
		})
	}
}

func TestRegisterVersion(t *testing.T) {
	t.Parallel()
	m := manager{}

	m.registerVersion(0, &v0.Version{})
	assert.NotEmpty(t, m.versions)

	m.registerVersion(2, &TestVersion2{})
	require.Equal(t, 3, len(m.versions), "Must allocate a space for missing version 1")
	require.NotNil(t, m.versions[2], "Must put Version 2 in the correct slot")
	require.Nil(t, m.versions[1], "Must leave Version 1 alone")

	m.registerVersion(1, &TestVersion1{})
	require.Equal(t, 3, len(m.versions), "Must leave len alone when registering out-of-sequence")
	require.NotNil(t, m.versions[1], "Must put Version 1 in the correct slot")

	assert.PanicsWithError(t, fmt.Sprintf("%s: %d", errAlreadyRegistered, 2), func() {
		m.registerVersion(2, &TestVersion2{})
	}, "registeringVersion should panic registering an existing version")
}

func TestLatest(t *testing.T) {
	t.Parallel()
	m := manager{}
	_, err := m.Latest()
	require.ErrorIs(t, err, errNoVersions, "Latest must error without registered versions")

	m.registerVersion(0, &v0.Version{})
	m.registerVersion(1, &v1.Version{})
	v, err := m.Latest()
	require.NoError(t, err, "Latest must not error")
	assert.Equal(t, uint16(1), v, "Latest should return the highest registered version")

	m.registerVersion(2, &v2.Version{})
	v, err = m.Latest()
	require.NoError(t, err, "Latest must not error")
	assert.Equal(t, uint16(2), v, "Latest should return a newly registered version")
}

func TestVersion(t *testing.T) {
	t.Parallel()
	m := manager{}
	m.registerVersion(0, &v0.Version{})
	l, err := m.Latest()
	require.NoError(t, err, "Latest must not error")
	assert.Nil(t, m.Version(l-1), "Version should return nil for an unregistered version")
	assert.NotNil(t, m.Version(l), "Version should return a registered version")
	assert.Nil(t, m.Version(math.MaxUint16), "Version should return nil beyond the registered versions")
}
