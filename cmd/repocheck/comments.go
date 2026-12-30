package main

import (
	"fmt"
	"go/scanner"
	"go/token"
	"path/filepath"
	"regexp"
	"strings"
)

// benchmarkResultPattern matches a measurement as go test prints one, a number then its unit, or as
// benchstat does, a value ± its spread set apart by two or more spaces. Prose naming a unit or a
// tolerance does not match.
var benchmarkResultPattern = regexp.MustCompile(
	`\d\s*(?:[nuµm]?s/op|B/op|allocs/op|[KMGT]?B/s)` +
		`|(?:^|\s\s|\t)[-+]?\d\S*\s*±\s*-?(?:\d+(?:\.\d+)?%|∞|\?)(?:\s+[\d~+\-?¹²³⁴⁵⁶⁷⁸⁹]|\s*(?:\*/\s*)?$)`)

// templateAction matches a text/template action, which can span lines
var templateAction = regexp.MustCompile(`(?s)\{\{.*?\}\}`)

// goTemplate reports whether src is a template of Go source: once its actions are removed, its first
// token outside comments is the package clause
func goTemplate(src []byte) bool {
	src = templateAction.ReplaceAll(src, nil)
	var s scanner.Scanner
	s.Init(token.NewFileSet().AddFile("", -1, len(src)), src, func(token.Position, string) {}, 0)
	_, tok, _ := s.Scan()
	return tok == token.PACKAGE
}

// commentIssues describes each comment line holding a benchmark result in a Go file or a template of one
func commentIssues(path string, src []byte) []string {
	if ext := filepath.Ext(path); ext != ".go" && (ext != ".tmpl" || !goTemplate(src)) {
		return nil
	}
	var issues []string
	fset := token.NewFileSet()
	var s scanner.Scanner
	s.Init(fset.AddFile(path, -1, len(src)), src, func(token.Position, string) {}, scanner.ScanComments)
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return issues
		}
		if tok != token.COMMENT {
			continue
		}
		start := fset.Position(pos).Line
		for i, line := range strings.Split(lit, "\n") {
			if benchmarkResultPattern.MatchString(line) {
				issues = append(issues, fmt.Sprintf("%s:%d: remove the benchmark result: %s", path, start+i, strings.TrimSpace(line)))
			}
		}
	}
}
