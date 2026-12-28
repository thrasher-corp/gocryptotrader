package main

import (
	"flag"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/urfave/cli/v2"
)

var (
	testConfig = filepath.Join("..", "..", "testdata", "configtest.json")
	testApp    = &cli.App{
		Name:                 "dbseed",
		Version:              core.Version(false),
		EnableBashCompletion: true,
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "config",
				Value: testConfig,
				Usage: "config file to load",
			},
			&cli.BoolFlag{
				Name:  "verbose",
				Usage: "toggle verbose output",
				Value: true,
			},
		},
		Commands: []*cli.Command{
			seedExchangeCommand,
			seedCandleCommand,
		},
	}
)

func TestLoad(t *testing.T) {
	// Serial, as load works on the global database
	loadConfig := func(path string) error {
		fs := &flag.FlagSet{}
		fs.String("config", path, "")
		return load(cli.NewContext(testApp, fs, &cli.Context{}))
	}
	t.Run("a config that loads", func(t *testing.T) {
		require.NoError(t, loadConfig(testConfig), "load must not error")
	})
	t.Run("an unsupported driver", func(t *testing.T) {
		var conf config.Config
		require.NoError(t, conf.ReadConfigFromFile(filepath.Join("..", "..", "config_example.json"), true), "ReadConfigFromFile must not error")
		conf.DataDirectory, conf.Database.Enabled, conf.Database.Driver = t.TempDir(), true, "mssql"
		path := filepath.Join(t.TempDir(), "config.json")
		require.NoError(t, conf.SaveConfigToFile(path), "SaveConfigToFile must not error")
		require.EqualError(t, loadConfig(path), `error configuring database: unsupported database driver "mssql", database disabled`, "load must say what failed")
	})
}
