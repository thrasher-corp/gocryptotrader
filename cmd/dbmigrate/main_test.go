package main

import (
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/database"
)

const firstVersion = "20190916104959"

// saveTestConfig saves the example config in dir after any change, as cmd/exchange_template's test rewrites testdata/configtest.json.
// Its data directory is in dir too, as the default one is the user's own, and it keeps one exchange, as the others only slow each load
func saveTestConfig(t *testing.T, dir string, change func(*config.Config)) string {
	t.Helper()
	c := new(config.Config)
	require.NoError(t, c.ReadConfigFromFile(filepath.Join("..", "..", "config_example.json"), true), "ReadConfigFromFile must not error")
	c.DataDirectory, c.Exchanges = filepath.Join(dir, "config"), c.Exchanges[:1]
	c.Database.Enabled, c.Database.Database = true, database.DefaultSQLiteDatabase
	if change != nil {
		change(c)
	}
	path := filepath.Join(dir, "config.json")
	require.NoError(t, c.SaveConfigToFile(path), "SaveConfigToFile must not error")
	return path
}

// databases lists the database files of each data directory in dir, whose own path is kept out of the pattern as it can hold brackets
func databases(t *testing.T, dir string) string {
	t.Helper()
	files, err := fs.Glob(os.DirFS(dir), "*/database/*")
	require.NoError(t, err, "Glob must not error")
	return strings.Join(files, " ")
}

// TestMainExitStatus runs main in a subprocess, since its exit status is what a script reads
func TestMainExitStatus(t *testing.T) {
	t.Parallel()
	if os.Getenv("DBMIGRATE_TEST_MAIN") != "" {
		os.Args = append([]string{"dbmigrate"}, flag.Args()...)
		main()
		return
	}
	for _, tc := range []struct {
		name        string
		arguments   []string
		withDataDir bool
		output      string
		database    string
		status      int
	}{
		{name: "a command", arguments: []string{"-command", "up-to", "-args", firstVersion}, withDataDir: true, output: "current version: " + firstVersion, database: "flag/database/gocryptotrader.db"},
		{name: "every migration", arguments: []string{"-command", "up"}, withDataDir: true, output: "no further migrations to run", database: "flag/database/gocryptotrader.db"},
		{name: "a command without its argument", arguments: []string{"-command", "up-to"}, output: "version must be a number", status: 1},
		{name: "a command that fails", arguments: []string{"-command", "up-to", "-args", firstVersion, "-migrationdir", "missing"}, output: "missing directory does not exists", status: 1},
		{name: "no command", output: "Pending", database: "config/database/gocryptotrader.db"},
		{name: "no command or migrations", arguments: []string{"-migrationdir", "missing"}, output: "missing directory does not exists", status: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			arguments := append([]string{"-test.run=^TestMainExitStatus$", "--", "-config", saveTestConfig(t, dir, nil)}, tc.arguments...)
			if tc.withDataDir {
				arguments = append(arguments, "-datadir", filepath.Join(dir, "flag"))
			}
			cmd := exec.CommandContext(t.Context(), os.Args[0], arguments...) //nolint:gosec // re-runs this test binary to exercise main
			cmd.Env = append(os.Environ(), "DBMIGRATE_TEST_MAIN=1")
			out, err := cmd.CombinedOutput()
			assert.Equalf(t, tc.status, cmd.ProcessState.ExitCode(), "main should exit with the expected status: %v\n%s", err, out)
			assert.Contains(t, string(out), tc.output, "main should print the expected line")
			assert.Equal(t, tc.database, databases(t, dir), "main should use the expected data directory's database")
		})
	}
}

func TestRun(t *testing.T) {
	// Serial, as run works on the flags' variables and the global database
	unusable := filepath.Join(t.TempDir(), "unusable") // Even root can't make a folder in a link to nowhere
	if os.Symlink("missing", unusable) != nil {        // Windows can refuse a link, but a file does the same there
		require.NoError(t, os.WriteFile(unusable, nil, 0o600), "WriteFile must not error")
	}
	mkdirErr := os.MkdirAll(filepath.Join(unusable, "database"), 0o700)
	require.Error(t, mkdirErr, "MkdirAll must error")
	for _, tc := range []struct {
		name     string
		change   func(*config.Config)
		database string
		err      error
		text     string
	}{
		{name: "a data directory given, with the driver's other name", change: func(c *config.Config) { c.Database.Driver = database.DBSQLite3 }, database: "flag/database/gocryptotrader.db"},
		{name: "no data directory given", change: func(*config.Config) { dataDir = "" }, database: "config/database/gocryptotrader.db"},
		{name: "a data directory that can't be made", change: func(*config.Config) { dataDir = unusable }, text: "error configuring database: " + mkdirErr.Error()},
		{name: "a missing config", change: func(*config.Config) { configFile = "missing.json" }, err: config.ErrFailureOpeningConfig, text: "(missing.json): open missing.json"},
		{name: "a config that fails its checks", change: func(c *config.Config) { c.Exchanges = nil }, text: "no exchanges enabled"},
		{name: "database support disabled", change: func(c *config.Config) { c.Database.Enabled = false }, err: database.ErrDatabaseSupportDisabled},
		{name: "an unsupported driver", change: func(c *config.Config) { c.Database.Driver = "mssql" }, err: database.ErrDatabaseSupportDisabled},
		{name: "no database name", change: func(c *config.Config) { c.Database.Database = "" }, err: database.ErrNoDatabaseProvided},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dbConn, database.DB = nil, new(database.Instance)
			configFile, dataDir, migrationDir = filepath.Join(dir, "config.json"), filepath.Join(dir, "flag"), database.MigrationDir
			command, args = "up-to", firstVersion
			saveTestConfig(t, dir, tc.change)

			err := run()
			if dbConn != nil {
				t.Cleanup(func() { assert.NoError(t, dbConn.CloseConnection(), "CloseConnection should not error") })
			}
			if tc.text != "" {
				assert.ErrorContains(t, err, tc.text, "run should say what failed")
			}
			if tc.err != nil || tc.text == "" {
				assert.ErrorIs(t, err, tc.err, "run should return the expected error")
			}
			assert.Equal(t, tc.database, databases(t, dir), "run should use the expected data directory's database")
			if dataDir != "" {
				assert.NoDirExists(t, filepath.Join(dir, "config"), "run should leave the config file's data directory alone")
			}
		})
	}
}
