package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"text/template"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/livetest"
)

func TestRunTemplateNormalisesMarkdown(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "prose whitespace",
			input:    "# Heading\r\n\r\n\r\nbefore\tafter  \r\n\r\n",
			expected: "# Heading\n\nbefore  after\n",
		},
		{
			name:     "fenced whitespace",
			input:    "```go\r\n\tfirst  \r\n\r\n\r\n\tsecond\r\n```\r\n",
			expected: "```go\n\tfirst  \n\n\n\tsecond\n```\n",
		},
		{
			name:     "tilde fence",
			input:    "~~~text\n\tcontent\n~~~~\n",
			expected: "~~~text\n\tcontent\n~~~~\n",
		},
		{
			name:     "fence-like content",
			input:    "````text\n```not a closing fence\n\tcontent\n````\n",
			expected: "````text\n```not a closing fence\n\tcontent\n````\n",
		},
		{
			name:     "indented fence",
			input:    "   ```text\n\tcontent  \n   ```\n",
			expected: "   ```text\n\tcontent  \n   ```\n",
		},
		{
			name:     "unmatched fence",
			input:    "```text\n\tcontent  \n\n\n",
			expected: "```text\n\tcontent  \n",
		},
		{
			name:     "code-indented fence",
			input:    "    ```text  \n\tprose  \n",
			expected: "    ```text  \n\tprose  \n",
		},
		{
			name:     "fence delimiter whitespace",
			input:    "```text   \n\tcontent  \n```   \n",
			expected: "```text\n\tcontent  \n```\n",
		},
		{
			name:     "list nested fence",
			input:    "1. Example\n\n    ```make\n    all:\n    \t@echo ok\n    ```\n",
			expected: "1. Example\n\n    ```make\n    all:\n    \t@echo ok\n    ```\n",
		},
		{
			name:     "blockquote nested fence",
			input:    "> ```make\n> all:\n> \t@echo ok\n> ```\n",
			expected: "> ```make\n> all:\n> \t@echo ok\n> ```\n",
		},
		{
			name:     "list marker inside fence",
			input:    "```text\n- ```\n\tcontent  \n```\n",
			expected: "```text\n- ```\n\tcontent  \n```\n",
		},
		{
			name:     "blockquote marker inside fence",
			input:    "```text\n> ```\n\tcontent  \n```\n",
			expected: "```text\n> ```\n\tcontent  \n```\n",
		},
		{
			name:     "ordered list marker inside fence",
			input:    "```text\n1. ```\n\tcontent  \n```\n",
			expected: "```text\n1. ```\n\tcontent  \n```\n",
		},
		{
			name:     "blockquote ends before fence",
			input:    "# Probe\n\n> ```text\n> content\n\n## Heading\n\n\n\nprose\twith tab  \n",
			expected: "# Probe\n\n> ```text\n> content\n\n## Heading\n\nprose   with tab\n",
		},
		{
			name:     "tab-indented list fence",
			input:    "- item\n\n\t```make\n\tall:\n\t\t@echo ok\n\t```\n",
			expected: "- item\n\n    ```make\n\tall:\n\t\t@echo ok\n    ```\n",
		},
		{
			name:     "empty list item converges",
			input:    "- \n    ```make\n    all:\n    \t@echo ok\n    ```\n",
			expected: "-\n    ```make\n    all:\n    \t@echo ok\n    ```\n",
		},
		{
			name:     "ordered list fence in blockquote",
			input:    "> 1. item\n>     ```make\n>     all:\n>     \t@echo ok\n>     ```\n",
			expected: "> 1. item\n>     ```make\n>     all:\n>     \t@echo ok\n>     ```\n",
		},
		{
			name:     "non-closing fence preserves whitespace",
			input:    "```text\n```not closing   \n\tcontent  \n```\n",
			expected: "```text\n```not closing   \n\tcontent  \n```\n",
		},
		{
			name:     "list item ends before fence",
			input:    "- item\n\n  ```text\n  code\n\n## Heading\n\n\n\nprose\twith tab   \n",
			expected: "- item\n\n  ```text\n  code\n\n## Heading\n\nprose   with tab\n",
		},
		{
			name:     "unindented fence after list fence",
			input:    "- ```make\n```\nall:\n\t@echo ok\n```\n",
			expected: "- ```make\n```\nall:\n\t@echo ok\n```\n",
		},
		{
			name:     "tab-indented closer after list fence",
			input:    "- ```\n```go\n\t```\n\tcode\n",
			expected: "- ```\n```go\n\t```\n\tcode\n",
		},
		{
			name:     "blockquote tab before fence",
			input:    "> \t```make\n> \tall:\n> \t\t@echo ok\n> \t```\n",
			expected: ">   ```make\n> \tall:\n> \t\t@echo ok\n>   ```\n",
		},
		{
			name:     "blockquote tab before fence character at end of input",
			input:    "> \t~",
			expected: ">   ~\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tmpl := template.Must(template.New("documentation").Parse("{{define \"documentation\"}}" + tt.input + "{{end}}"))
			outputPath := filepath.Join(t.TempDir(), "README.md")
			err := runTemplate(DocumentationDetails{Tmpl: tmpl}, outputPath, "documentation")
			require.NoError(t, err, "runTemplate must not error")

			contents, err := os.ReadFile(outputPath)
			require.NoError(t, err, "reading generated documentation must not error")
			assert.Equal(t, tt.expected, string(contents), "runTemplate should normalise generated Markdown")
			assert.Equal(t, tt.expected, normaliseMarkdown(tt.expected), "normaliseMarkdown should be idempotent")

			info, err := os.Stat(outputPath)
			require.NoError(t, err, "stat generated documentation must not error")
			assert.Zero(t, info.Mode().Perm()&0o111, "generated documentation should not be executable")
		})
	}
}

func TestRelativeRepoRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	tests := []struct {
		name     string
		path     string
		expected string
	}{
		{name: "root", path: filepath.Join(root, "README.md"), expected: "."},
		{name: "nested", path: filepath.Join(root, "backtester", "btcli", "README.md"), expected: "../.."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			actual, err := relativeRepoRoot(tt.path, root)
			require.NoError(t, err, "relativeRepoRoot must not error")
			assert.Equal(t, tt.expected, actual, "relativeRepoRoot should return the README-relative repository root")
		})
	}
}

func TestRunTemplateKeepsExistingFileOnTemplateError(t *testing.T) {
	t.Parallel()
	outputPath := filepath.Join(t.TempDir(), "README.md")
	require.NoError(t, os.WriteFile(outputPath, []byte("old contents\n"), 0o644), "fixture must be written")

	tmpl := template.Must(template.New("documentation").Parse(`{{define "documentation"}}new contents {{.Missing}}{{end}}`))
	err := runTemplate(DocumentationDetails{Tmpl: tmpl}, outputPath, "documentation")
	var execErr template.ExecError
	require.ErrorAs(t, err, &execErr, "runTemplate must return the template execution error")

	contents, err := os.ReadFile(outputPath)
	require.NoError(t, err, "existing documentation must still be readable")
	assert.Equal(t, "old contents\n", string(contents), "a template error should leave existing documentation untouched")
}

func TestRunTemplateReplacesExistingFile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not expose executable and read-only permission bits consistently")
	}

	for _, permissions := range []os.FileMode{0o444, 0o755} {
		t.Run(permissions.String(), func(t *testing.T) {
			t.Parallel()
			outputPath := filepath.Join(t.TempDir(), "README.md")
			require.NoError(t, os.WriteFile(outputPath, []byte("old contents"), permissions), "fixture must be written")
			require.NoError(t, os.Chmod(outputPath, permissions), "fixture permissions must be applied")

			tmpl := template.Must(template.New("documentation").Parse(`{{define "documentation"}}new contents{{end}}`))
			err := runTemplate(DocumentationDetails{Tmpl: tmpl}, outputPath, "documentation")
			require.NoError(t, err, "runTemplate must replace an existing file")

			contents, err := os.ReadFile(outputPath)
			require.NoError(t, err, "generated documentation must be readable")
			assert.Equal(t, "new contents\n", string(contents), "generated documentation should replace existing contents")

			info, err := os.Stat(outputPath)
			require.NoError(t, err, "generated documentation must be statable")
			assert.Zero(t, info.Mode().Perm()&0o111, "generated documentation should not be executable")
			assert.NotZero(t, info.Mode().Perm()&0o200, "generated documentation should not stay read-only")
		})
	}
}

// contributorsWithin calls GetContributorList and fails the test if it hasn't returned within ten seconds, so a pager
// that never stops fails the test rather than holding it until go test's timeout
func contributorsWithin(t *testing.T, repo string) ([]Contributor, error) {
	t.Helper()
	type result struct {
		contributors []Contributor
		err          error
	}
	done := make(chan result, 1)
	go func() {
		contributors, err := GetContributorList(t.Context(), repo, false)
		done <- result{contributors, err}
	}()
	select {
	case r := <-done:
		return r.contributors, r.err
	case <-time.After(10 * time.Second):
		require.FailNow(t, "GetContributorList must return within ten seconds")
		return nil, nil
	}
}

func TestGetContributorList(t *testing.T) {
	t.Parallel()

	t.Run("pages until a short page", func(t *testing.T) {
		t.Parallel()
		full := make([]Contributor, defaultGithubAPIPerPageLimit)
		for i := range full {
			full[i] = Contributor{Login: fmt.Sprintf("contributor-%d", i+1), Contributions: 1}
		}
		last := []Contributor{{Login: "contributor-last", Contributions: 1}}
		var (
			mu    sync.Mutex
			pages []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/repos/thrasher-corp/gocryptotrader/contributors", r.URL.Path, "GetContributorList should request the contributors path")
			assert.Equal(t, "100", r.URL.Query().Get("per_page"), "GetContributorList should request full pages")
			mu.Lock()
			pages = append(pages, r.URL.Query().Get("page"))
			requests := len(pages)
			mu.Unlock()
			if requests > 2 {
				http.Error(w, "more requests than pages", http.StatusTooManyRequests)
				return
			}
			var page []Contributor
			switch r.URL.Query().Get("page") {
			case "1":
				page = full
			case "2":
				page = last
			default:
				http.Error(w, "unexpected page", http.StatusBadRequest)
				return
			}
			assert.NoError(t, json.NewEncoder(w).Encode(page), "encoding the page should not error")
		}))
		t.Cleanup(server.Close)
		c, err := contributorsWithin(t, server.URL+"/repos/thrasher-corp/gocryptotrader")
		require.NoError(t, err, "GetContributorList must not error")
		assert.Equal(t, slices.Concat(full, last), c, "GetContributorList should return every page's contributors in order")
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"1", "2"}, pages, "GetContributorList should request each page once and stop after the short page")
	})

	t.Run("GitHub error", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if requests.Add(1) > 1 {
				http.Error(w, "more requests than the error", http.StatusTooManyRequests)
				return
			}
			_, err := w.Write([]byte(`{"message":"API rate limit exceeded","status":"403"}`))
			assert.NoError(t, err, "writing the error should not error")
		}))
		t.Cleanup(server.Close)
		_, err := contributorsWithin(t, server.URL)
		assert.ErrorContains(t, err, "API rate limit exceeded", "GetContributorList should return GitHub's error message")
		assert.Equal(t, int32(1), requests.Load(), "GetContributorList should stop at GitHub's error")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if livetest.Mock {
			t.Skip("calls the GitHub API; build with the mock_test_off tag to run it")
		}
		c, err := GetContributorList(t.Context(), DefaultRepo, true)
		require.NoError(t, err, "GetContributorList must not error")
		require.NotEmpty(t, c, "GetContributorList must not return empty list")
	})
}
