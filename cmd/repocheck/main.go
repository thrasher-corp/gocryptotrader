// Command repocheck checks the files git tracks against the coding guidelines and prints each place to change.
// `make misc_checks` runs it from the repository's root.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

func main() {
	cmd := exec.CommandContext(context.Background(), "git", "ls-files", "-z")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error listing the repository's files:", err)
		os.Exit(1)
	}
	issues := check(".", strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"))
	for _, issue := range issues {
		fmt.Println(issue)
	}
	if len(issues) > 0 {
		os.Exit(1)
	}
}

// check describes each place to change in the files at paths, which are relative to root
func check(root string, paths []string) []string {
	issues := make([][]string, len(paths))
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	var wg sync.WaitGroup
	for i, path := range paths {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			contents, err := os.ReadFile(filepath.Join(root, path))
			switch {
			case errors.Is(err, fs.ErrNotExist): // Deleted, but still in git's index
			case err != nil:
				issues[i] = []string{err.Error()}
			default:
				issues[i] = slices.Concat(
					sourceIssues(path, contents),
					commentIssues(path, contents),
					characterIssues(path, contents),
					markdownIssues(root, path, contents),
				)
			}
		})
	}
	wg.Wait()
	return slices.Concat(issues...)
}
