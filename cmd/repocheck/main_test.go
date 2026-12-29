package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMainExitStatus runs main in a subprocess, since its exit status is what make misc_checks reads
func TestMainExitStatus(t *testing.T) {
	t.Parallel()
	if os.Getenv("REPOCHECK_TEST_MAIN") != "" {
		main()
		os.Exit(0) // Before the test binary prints its own result
	}
	self, err := os.Executable()
	require.NoError(t, err, "os.Executable must not error")
	const plain, hidden, issue = "package x", "package x // \u200b", ":1:14: remove or escape the invisible character U+200B\n"
	for _, tc := range []struct {
		name     string
		tracked  []string
		contents string // What each tracked file holds
		later    string // A file to write hidden to after git add
		out      string
		exit     int
	}{
		{"nothing to change", []string{"x.go"}, plain, "untracked", "", 0},
		{"one file to change", []string{"x.go"}, hidden, "untracked", "x.go" + issue, 1},
		{"two files to change", []string{"a/é", "x.go"}, hidden, "untracked", "a/é" + issue + "x.go" + issue, 1}, // Without -z, git ls-files quotes é
		{"index git cannot read", []string{"x.go"}, plain, ".git/index", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			write := func(path, contents string) {
				path = filepath.Join(root, path)
				require.NoErrorf(t, os.MkdirAll(filepath.Dir(path), 0o700), "creating the folder of %s must not error", path)
				require.NoErrorf(t, os.WriteFile(path, []byte(contents), 0o600), "writing %s must not error", path)
			}
			command := func(name string, args ...string) *exec.Cmd {
				cmd := exec.CommandContext(t.Context(), name, args...)
				cmd.Dir = root
				// Leaves out a git hook's variables, which name the hook's repository, and the user's git settings
				cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "GIT_CONFIG_NOSYSTEM=1", "REPOCHECK_TEST_MAIN=1"}
				cmd.Stderr = t.Output()
				return cmd
			}
			for _, path := range tc.tracked {
				write(path, tc.contents)
			}
			require.NoError(t, command("git", "init", "-q").Run(), "git init must not error")
			require.NoError(t, command("git", "add", ".").Run(), "git add must not error")
			write(tc.later, hidden)
			cmd := command(self, "-test.run=^TestMainExitStatus$")
			out, err := cmd.Output()
			assert.Equalf(t, tc.exit, cmd.ProcessState.ExitCode(), "main should fail only with something to change or files it cannot list: %v", err)
			assert.Equal(t, tc.out, string(out), "main should print what to change in the files git tracks")
		})
	}
}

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
