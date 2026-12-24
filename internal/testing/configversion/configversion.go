// Package configversion provides test helpers for config version migrations
package configversion

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config/versions"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
)

// registry is the part of versions.Manager the helpers use
type registry interface {
	Deploy(ctx context.Context, j []byte, version uint16) ([]byte, error)
	Latest() (uint16, error)
	Version(version uint16) any
}

// Number returns the number that v's type is registered under in versions.Manager
func Number(tb testing.TB, v any) uint16 {
	tb.Helper()
	return number(tb, versions.Manager, v)
}

func number(tb testing.TB, r registry, v any) uint16 {
	tb.Helper()
	require.NotNil(tb, v, "Number must be given a version")
	latest, err := r.Latest()
	require.NoError(tb, err, "Latest must not error")
	for i := range latest + 1 {
		if reflect.TypeOf(r.Version(i)) == reflect.TypeOf(v) {
			return i
		}
	}
	require.FailNowf(tb, "version must be registered", "%T must be registered", v)
	return 0
}

// Migrate checks that the registered version v upgrades before into after, downgrades that result into downgraded and
// upgrades the downgraded config back into after
// Each document's version is set from v's registered number, so renumbering a version leaves its tests unchanged
func Migrate(tb testing.TB, v any, before, after, downgraded string) {
	tb.Helper()
	migrate(tb, versions.Manager, v, before, after, downgraded)
}

func migrate(tb testing.TB, r registry, v any, before, after, downgraded string) {
	tb.Helper()
	n := number(tb, r, v)
	require.Positive(tb, n, "Migrate must be given a version with a previous version")
	upgraded, err := r.Deploy(tb.Context(), withVersion(tb, before, n-1), n)
	require.NoErrorf(tb, err, "Deploy must upgrade to version %d", n)
	assert.JSONEqf(tb, string(withVersion(tb, after, n)), string(upgraded), "Deploy should upgrade to version %d", n)
	firstUpgrade := string(upgraded) // A copy, as a downgrade may edit its input in place
	downgradedConfig, err := r.Deploy(tb.Context(), upgraded, n-1)
	require.NoErrorf(tb, err, "Deploy must downgrade from version %d", n)
	assert.JSONEqf(tb, string(withVersion(tb, downgraded, n-1)), string(downgradedConfig), "Deploy should downgrade from version %d", n)
	upgradedAgain, err := r.Deploy(tb.Context(), downgradedConfig, n)
	require.NoErrorf(tb, err, "Deploy must upgrade the downgraded config to version %d", n)
	assert.JSONEqf(tb, firstUpgrade, string(upgradedAgain), "Deploy should upgrade the downgraded config to the same version %d config", n)
}

// SavedConfig returns testdata/configtest.json as the given version saves it, downgraded through the registered versions
// so that later migrations cannot leave it out of date
func SavedConfig(tb testing.TB, version uint16) []byte {
	tb.Helper()
	root, err := testutils.RootPathFromCWD()
	require.NoError(tb, err, "RootPathFromCWD must not error")
	fixture, err := os.ReadFile(filepath.Join(root, "testdata", "configtest.json"))
	require.NoError(tb, err, "ReadFile must load the config fixture")
	saved, err := versions.Manager.Deploy(tb.Context(), fixture, version)
	require.NoErrorf(tb, err, "Deploy must downgrade the config fixture to version %d", version)
	return saved
}

// SavedExchangeNames returns the names of a saved config's exchanges in the order it saves them
func SavedExchangeNames(tb testing.TB, data []byte) []string {
	tb.Helper()
	var names []string
	_, err := jsonparser.ArrayEach(data, func(exch []byte, _ jsonparser.ValueType, _ int, _ error) {
		name, _ := jsonparser.GetString(exch, "name")
		names = append(names, name)
	}, "exchanges")
	require.NoError(tb, err, "ArrayEach must read the saved exchanges")
	return names
}

func withVersion(tb testing.TB, doc string, version uint16) []byte {
	tb.Helper()
	require.True(tb, json.Valid([]byte(doc)), "document must be valid JSON")
	_, valueType, _, err := jsonparser.Get([]byte(doc))
	require.NoError(tb, err, "jsonparser.Get must read the document")
	require.Equal(tb, jsonparser.Object, valueType, "document must be a JSON object")
	out, err := jsonparser.Set([]byte(doc), []byte(strconv.FormatUint(uint64(version), 10)), "version")
	require.NoError(tb, err, "jsonparser.Set must set the version")
	return out
}
