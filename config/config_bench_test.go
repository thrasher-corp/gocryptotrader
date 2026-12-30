package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkUpdateConfig(b *testing.B) {
	var c Config
	require.NoError(b, c.LoadConfig(TestFile, true), "LoadConfig must not error")

	newCfg := c
	for b.Loop() {
		if err := c.UpdateConfig(TestFile, &newCfg, true); err != nil {
			b.Fatal(err)
		}
	}
}
