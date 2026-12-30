package main

import (
	"cmp"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMarkdownIssues(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	directory := filepath.Join(root, "docs")
	require.NoError(t, os.Mkdir(directory, 0o700), "docs directory must be created")
	require.NoError(t, os.WriteFile(filepath.Join(directory, "logo.png"), []byte("fixture"), 0o600), "image fixture must be written")
	percentFilename := "zz" + "%" + "probe.md"
	require.NoError(t, os.WriteFile(filepath.Join(directory, percentFilename), []byte("fixture"), 0o600), "percent fixture must be written")

	for _, test := range []struct {
		name     string
		path     string // docs/README.md if empty
		contents string
		issue    string
	}{
		{name: "relative raw HTML image", contents: `<img src="logo.png" alt="logo">`},
		{name: "encoded percent Markdown link", contents: `[percent](zz%25probe.md)`},
		{name: "inline raw HTML image", contents: `logo <img src="/docs/assets/logo.png" alt="logo"> here`, issue: "must be relative"},
		{name: "root-relative raw HTML image", contents: `<img src="/docs/assets/logo.png" alt="logo">`, issue: "must be relative"},
		{name: "root-relative raw HTML link", contents: `<a href="/docs/CODING_GUIDELINES.md">guidelines</a>`, issue: "must be relative"},
		{name: "master-pinned Markdown image", contents: `![logo](https://raw.githubusercontent.com/thrasher-corp/gocryptotrader/master/common/gctlogo.png)`, issue: "must not be pinned to master"},
		{name: "master-pinned raw HTML image", contents: `<img src="https://raw.githubusercontent.com/thrasher-corp/gocryptotrader/master/common/gctlogo.png" alt="logo">`, issue: "must not be pinned to master"},
		{name: "missing raw HTML image", contents: `<img src="missing.png" alt="logo">`, issue: "does not exist"},
		{name: "image on a raw HTML block's closing line", contents: "<pre>\n<img src=\"/docs/logo.png\"></pre>", issue: "must be relative"},
		{name: "missing Markdown link", contents: `[missing](missing.md)`, issue: "does not exist"},
		{name: "Markdown link that does not parse", contents: `[invalid](http://[::1)`, issue: "invalid destination"},
		{name: "missing link in a template", path: "docs/readme.tmpl", contents: `[missing](missing.md)`},
		{name: "root-relative link in a template", path: "docs/readme.tmpl", contents: `[absolute](/docs/README.md)`, issue: "must be relative"},
		{name: "root-relative link in a text file", path: "docs/readme.txt", contents: `[absolute](/docs/README.md)`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			issues := markdownIssues(root, cmp.Or(test.path, "docs/README.md"), []byte(test.contents))
			if test.issue == "" {
				assert.Empty(t, issues, "valid destination should pass")
				return
			}
			assert.Contains(t, strings.Join(issues, "\n"), test.issue, "invalid destination should report the expected issue")
		})
	}
}

func TestRawHTMLDestinations(t *testing.T) {
	t.Parallel()
	got, err := rawHTMLDestinations([]byte(`<p title="x.txt"><a HREF="x.md">y.md</a> <img alt="z" src="x.png"/><img src="y.png"></p>`))
	require.NoError(t, err, "rawHTMLDestinations must not error")
	assert.Equal(t, []markdownDestination{{value: "x.md"}, {value: "x.png", isImage: true}, {value: "y.png", isImage: true}}, got,
		"rawHTMLDestinations should return each link and image in order")
}

func TestIsMasterPinnedRepositoryURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, destination string
		exp               bool
	}{
		{"raw file on the branch", "https://raw.githubusercontent.com/thrasher-corp/gocryptotrader/master/common/gctlogo.png", true},
		{"raw file by the branch's ref", "https://raw.githubusercontent.com/thrasher-corp/gocryptotrader/refs/heads/master/common/gctlogo.png", true},
		{"page on the branch", "https://github.com/thrasher-corp/gocryptotrader/blob/master/common/gctlogo.png", true},
		{"other capitalisation", "https://GitHub.com/Thrasher-Corp/GoCryptoTrader/raw/master/common/gctlogo.png", true},
		{"raw file of a release", "https://raw.githubusercontent.com/thrasher-corp/gocryptotrader/v1.0/common/gctlogo.png", false},
		{"page of a release", "https://github.com/thrasher-corp/gocryptotrader/blob/v1.0/common/gctlogo.png", false},
		{"raw file of another repository", "https://raw.githubusercontent.com/thrasher-corp/other/master/common/gctlogo.png", false},
		{"page of another repository", "https://github.com/thrasher-corp/other/blob/master/common/gctlogo.png", false},
		{"another site", "https://example.com/thrasher-corp/gocryptotrader/master/common/gctlogo.png", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			destination, err := url.Parse(tc.destination)
			require.NoError(t, err, "parsing the destination must not error")
			assert.Equal(t, tc.exp, isMasterPinnedRepositoryURL(destination), "isMasterPinnedRepositoryURL should report only this repository's files on master")
		})
	}
}
