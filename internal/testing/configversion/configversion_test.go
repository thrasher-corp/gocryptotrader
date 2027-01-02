package configversion

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config/versions"
	v0 "github.com/thrasher-corp/gocryptotrader/config/versions/v0"
	v16 "github.com/thrasher-corp/gocryptotrader/config/versions/v16"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
)

const (
	v16Before     = `{"gctscript":{"enabled":true},"logging":{"subloggers":[{"name":"GCTSCRIPT"}]}}`
	v16After      = `{"logging":{"subloggers":[{"name":"GCTSCRIPT"}]}}`
	v16Downgraded = `{"logging":{"subloggers":[{"name":"GCTSCRIPT"}]},"gctscript":{"enabled":false,"timeout":30000000000,"max_virtual_machines":10,"allow_imports":false,"auto_load":null,"verbose":false}}`
)

var errUnknownState = errors.New("unknown state")

// fakeRegistry registers versions by number and deploys a document by moving its state along transitions
type fakeRegistry struct {
	versions    map[uint16]any
	latest      uint16
	transitions map[string]string
	// rewritesInput zeroes each document Deploy is given, as a version editing its input in place would
	rewritesInput bool
}

func (f *fakeRegistry) Deploy(_ context.Context, j []byte, version uint16) ([]byte, error) {
	state, err := jsonparser.GetString(j, "state")
	if err != nil {
		return nil, err
	}
	next, ok := f.transitions[state]
	if !ok {
		return nil, fmt.Errorf("%w: %q", errUnknownState, state)
	}
	if f.rewritesInput {
		clear(j)
	}
	return []byte(`{"state":"` + next + `","version":` + strconv.FormatUint(uint64(version), 10) + `}`), nil
}

func (f *fakeRegistry) Latest() (uint16, error) {
	return f.latest, nil
}

func (f *fakeRegistry) Version(version uint16) any {
	return f.versions[version]
}

func TestNumber(t *testing.T) {
	t.Parallel()

	t.Run("registered version", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, uint16(16), Number(t, new(v16.Version)), "Number should return the registered number")
	})

	t.Run("unregistered type", func(t *testing.T) {
		t.Parallel()
		failures := testutils.RecordFailures(t, func(tb testing.TB) {
			tb.Helper()
			Number(tb, new(struct{}))
		})
		require.Len(t, failures, 1, "Number must report one failure")
		require.Contains(t, failures[0], "*struct {} must be registered", "Number must name the unregistered type")
	})

	for _, tc := range []struct {
		name    string
		version any
	}{
		{name: "nil version", version: nil},
		{name: "typed nil version", version: (*v16.Version)(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Version 1 is a gap, which a nil version's type would match
			r := &fakeRegistry{versions: map[uint16]any{0: new(v0.Version), 2: new(v16.Version)}, latest: 2}
			failures := testutils.RecordFailures(t, func(tb testing.TB) {
				tb.Helper()
				number(tb, r, tc.version)
			})
			require.Len(t, failures, 1, "number must report one failure")
			assert.Contains(t, failures[0], "be given a version", "number should refuse a nil version")
		})
	}
}

func TestMigrate(t *testing.T) {
	t.Parallel()

	t.Run("matching documents", func(t *testing.T) {
		t.Parallel()
		Migrate(t, new(v16.Version), v16Before, v16After, v16Downgraded)
	})

	for _, tc := range []struct {
		name       string
		after      string
		downgraded string
		message    string
	}{
		{name: "unexpected upgrade", after: v16Before, downgraded: v16Downgraded, message: "Deploy should upgrade to version 16"},
		{name: "unexpected downgrade", after: v16After, downgraded: v16After, message: "Deploy should downgrade from version 16"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failures := testutils.RecordFailures(t, func(tb testing.TB) {
				tb.Helper()
				Migrate(tb, new(v16.Version), v16Before, tc.after, tc.downgraded)
			})
			require.Len(t, failures, 1, "Migrate must report one failure")
			assert.Contains(t, failures[0], tc.message, "Migrate should name the step that failed")
		})
	}

	t.Run("version without a previous version", func(t *testing.T) {
		t.Parallel()
		failures := testutils.RecordFailures(t, func(tb testing.TB) {
			tb.Helper()
			Migrate(tb, new(v0.Version), `{}`, `{}`, `{}`)
		})
		require.Len(t, failures, 1, "Migrate must report one failure")
		assert.Contains(t, failures[0], "given a version with a previous version", "Migrate should refuse version 0")
	})

	for _, tc := range []struct {
		name          string
		repeat        string
		rewritesInput bool
		failures      []string
	}{
		{name: "unexpected repeat upgrade", repeat: "other", failures: []string{"Deploy should upgrade the downgraded config to the same version 1 config"}},
		{name: "downgrade that rewrites its input", repeat: "after", rewritesInput: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &fakeRegistry{
				versions:      map[uint16]any{0: new(v0.Version), 1: new(v16.Version)},
				latest:        1,
				transitions:   map[string]string{"before": "after", "after": "downgraded", "downgraded": tc.repeat},
				rewritesInput: tc.rewritesInput,
			}
			failures := testutils.RecordFailures(t, func(tb testing.TB) {
				tb.Helper()
				migrate(tb, r, new(v16.Version), `{"state":"before"}`, `{"state":"after"}`, `{"state":"downgraded"}`)
			})
			require.Len(t, failures, len(tc.failures), "migrate must report each failed step")
			for i, exp := range tc.failures {
				assert.Containsf(t, failures[i], exp, "migrate should report failed step %d", i)
			}
		})
	}
}

func TestSavedConfig(t *testing.T) {
	t.Parallel()

	t.Run("earlier version", func(t *testing.T) {
		t.Parallel()
		saved := SavedConfig(t, 22)
		version, err := jsonparser.GetInt(saved, "version")
		require.NoError(t, err, "GetInt must read the saved version")
		assert.Equal(t, int64(22), version, "SavedConfig should save the config at the given version")
		assert.Contains(t, SavedExchangeNames(t, saved), "GateIO", "SavedConfig should downgrade the config, which names Gate GateIO before version 23")
	})

	t.Run("latest version", func(t *testing.T) {
		t.Parallel()
		latest, err := versions.Manager.Latest()
		require.NoError(t, err, "Latest must not error")
		root, err := testutils.RootPathFromCWD()
		require.NoError(t, err, "RootPathFromCWD must not error")
		fixture, err := os.ReadFile(filepath.Join(root, "testdata", "configtest.json"))
		require.NoError(t, err, "ReadFile must load the config fixture")
		assert.Equal(t, fixture, SavedConfig(t, latest), "SavedConfig should return the fixture unchanged at the latest version")
	})

	t.Run("version above the latest", func(t *testing.T) {
		t.Parallel()
		latest, err := versions.Manager.Latest()
		require.NoError(t, err, "Latest must not error")
		failures := testutils.RecordFailures(t, func(tb testing.TB) {
			tb.Helper()
			SavedConfig(tb, latest+1)
		})
		require.Len(t, failures, 1, "SavedConfig must report one failure")
		assert.Contains(t, failures[0], "downgrade the config fixture to version", "SavedConfig should report the failed downgrade")
	})
}

func TestSavedExchangeNames(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		data string
		exp  []string
	}{
		{name: "names in saved order", data: `{"exchanges":[{"name":"Kraken"},{"name":"bitfinex"},{"name":"Gemini"}]}`, exp: []string{"Kraken", "bitfinex", "Gemini"}},
		{name: "an exchange without a name keeps its place", data: `{"exchanges":[{"name":"Kraken"},{"enabled":true},{"name":"Bitstamp"}]}`, exp: []string{"Kraken", "", "Bitstamp"}},
		{name: "exchanges with an empty or null name keep their places", data: `{"name":"Skynet","exchanges":[{"name":"Kraken"},{"name":""},{"name":"Bitstamp"},{"name":null}]}`, exp: []string{"Kraken", "", "Bitstamp", ""}},
		{name: "a null entry keeps its place", data: `{"exchanges":[null,{"name":"Kraken"}]}`, exp: []string{"", "Kraken"}},
		{name: "disabled exchanges keep their places", data: `{"exchanges":[{"name":"Kraken","enabled":false},{"name":"Bitfinex","enabled":true},{"name":"","enabled":false},{"name":"Kraken","enabled":false}]}`, exp: []string{"Kraken", "Bitfinex", "", "Kraken"}},
		{name: "a repeated name keeps each place", data: `{"exchanges":[{"name":"Kraken"},{"name":"Kraken"},{"name":"Bitstamp"},{"name":"Kraken"}]}`, exp: []string{"Kraken", "Kraken", "Bitstamp", "Kraken"}},
		{name: "names are kept as saved", data: `{"exchanges":[{"name":"Gate"},{"name":"GATE"},{"name":"HTX"},{"name":"Huobi"},{"name":" BTC Markets "},{"name":"Kraken, Bitfinex\n"}]}`, exp: []string{"Gate", "GATE", "HTX", "Huobi", " BTC Markets ", "Kraken, Bitfinex\n"}},
		{name: "escaped names are decoded", data: `{"exchanges":[{"name":"Bit\u0066inex"},{"name":"Gate\/IO"}]}`, exp: []string{"Bitfinex", "Gate/IO"}},
		{name: "an escaped quote is decoded", data: `{"exchanges":[{"name":"\"Kraken\""}]}`, exp: []string{`"Kraken"`}},
		{name: "an escaped backslash is decoded", data: `{"exchanges":[{"name":"Gate\\/IO"}]}`, exp: []string{`Gate\/IO`}},
		{name: "a name comes from the exchange's own first lower-case name key", data: `{"exchanges":[{"name":"Lbank","name":"Kraken"},{"Name":"Bitstamp"},{"exchange":{"name":"Gemini"}}]}`, exp: []string{"Lbank", "", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, SavedExchangeNames(t, []byte(tc.data)), "SavedExchangeNames should return each exchange's name at its position")
		})
	}

	t.Run("an empty exchange list gives no names", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, SavedExchangeNames(t, []byte(`{"name":"Skynet","exchanges":[]}`)), "SavedExchangeNames should return no names for an empty exchange list")
	})

	t.Run("documents of one version give their own names", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, []string{"Kraken"}, SavedExchangeNames(t, []byte(`{"version":24,"exchanges":[{"name":"Kraken"}]}`)), "SavedExchangeNames should return the first document's names")
		assert.Equal(t, []string{"Bitfinex"}, SavedExchangeNames(t, []byte(`{"version":24,"exchanges":[{"name":"Bitfinex"}]}`)), "SavedExchangeNames should return the second document's names")
	})

	t.Run("the config fixture's exchanges in saved order", func(t *testing.T) {
		t.Parallel()
		root, err := testutils.RootPathFromCWD()
		require.NoError(t, err, "RootPathFromCWD must not error")
		fixture, err := os.ReadFile(filepath.Join(root, "testdata", "configtest.json"))
		require.NoError(t, err, "ReadFile must load the config fixture")
		var saved struct {
			Exchanges []map[string]any `json:"exchanges"`
		}
		require.NoError(t, json.Unmarshal(fixture, &saved), "Unmarshal must decode the config fixture")
		require.NotEmpty(t, saved.Exchanges, "the config fixture must hold exchanges")
		exp := make([]string, len(saved.Exchanges))
		for i, exch := range saved.Exchanges {
			exp[i], _ = exch["name"].(string)
		}
		assert.Equal(t, exp, SavedExchangeNames(t, fixture), "SavedExchangeNames should return the config fixture's exchange names in saved order")
	})

	for _, tc := range []struct {
		name string
		data string
	}{
		{name: "config without an exchange list", data: `{}`},
		{name: "exchange list that is not an array", data: `{"exchanges":{}}`},
		{name: "null exchange list", data: `{"exchanges":null}`},
		{name: "exchange list under a capitalised key", data: `{"Exchanges":[{"name":"Kraken"}]}`},
		{name: "truncated exchange list", data: `{"exchanges":[{"name":"Kraken"},`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var returned bool
			failures := testutils.RecordFailures(t, func(tb testing.TB) {
				tb.Helper()
				SavedExchangeNames(tb, []byte(tc.data))
				returned = true
			})
			require.Len(t, failures, 1, "SavedExchangeNames must report one failure")
			assert.Contains(t, failures[0], "read the saved exchanges", "SavedExchangeNames should report that it could not read the exchanges")
			assert.False(t, returned, "SavedExchangeNames should stop the calling test")
		})
	}
}

func TestWithVersion(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		doc  string
		exp  string
	}{
		{name: "adds a version", doc: `{"name":"test"}`, exp: `{"name":"test","version":7}`},
		{name: "replaces a version", doc: `{"name":"test","version":1}`, exp: `{"name":"test","version":7}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.JSONEq(t, tc.exp, string(withVersion(t, tc.doc, 7)), "withVersion should set the version")
		})
	}

	for _, tc := range []struct {
		name    string
		doc     string
		failure string
	}{
		{name: "string document", doc: `"text"`, failure: "be a JSON object"},
		{name: "array document", doc: `[1]`, failure: "be a JSON object"},
		{name: "malformed document", doc: `{"name":}`, failure: "be valid JSON"},
		{name: "document with trailing text", doc: `{"name":"test"} trailing`, failure: "be valid JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failures := testutils.RecordFailures(t, func(tb testing.TB) {
				tb.Helper()
				withVersion(tb, tc.doc, 7)
			})
			require.Len(t, failures, 1, "withVersion must report one failure")
			assert.Contains(t, failures[0], tc.failure, "withVersion should say why it refused the document")
		})
	}
}
