package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheck(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "docs"), 0o700), "creating the docs directory must not error")
	for path, contents := range map[string]string{
		"b.go":           "package b\n\n// 5 ns/op\nvar p = currency.NewPair(currency.BTC, currency.USD)\n",
		"docs/README.md": "[missing](x.md)" + string(rune(0x200b)) + "\n",
		"docs/x.txt":     "// 5 ns/op [missing](x.md)\n",
	} {
		require.NoErrorf(t, os.WriteFile(filepath.Join(root, path), []byte(contents), 0o600), "writing %s must not error", path)
	}
	issues := check(root, []string{"docs/README.md", "deleted.go", "docs/x.txt", "b.go", "docs"})
	require.Len(t, issues, 5, "check must report every issue, and nothing for a deleted file")
	assert.Equal(t, []string{
		"docs/README.md:1:16: remove or escape the invisible character U+200B",
		"docs/README.md: repository destination does not exist: x.md",
		"b.go:4:9: use currency.NewBTCUSD()",
		"b.go:3: remove the benchmark result: // 5 ns/op",
	}, issues[:4], "check should report issues in the order of the paths")
	assert.Contains(t, issues[4], "docs", "check should report a path it cannot read")
}
