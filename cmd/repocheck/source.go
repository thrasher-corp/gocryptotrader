package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	quotedString     = regexp.MustCompile("['`]%s['`]")
	testFailure      = regexp.MustCompile(`^((t|tb|b|f)\.(Error|Fatal|Fail)(f|Now)?|(assert|require)\.Fail(Now)?f?)\(`)
	pairConstructors = map[string]string{
		"currency.NewPair(currency.BTC, currency.USD)":  "currency.NewBTCUSD()",
		"currency.NewPair(currency.BTC, currency.USDC)": "currency.NewBTCUSDC()",
		"currency.NewPair(currency.BTC, currency.USDT)": "currency.NewBTCUSDT()",
	}
)

// sourceIssues describes each place to change in a Go file's syntax tree
func sourceIssues(path string, src []byte) []string {
	if filepath.Ext(path) != ".go" {
		return nil
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		return []string{err.Error()}
	}
	var issues []string
	report := func(n ast.Node, issue string) {
		issues = append(issues, fmt.Sprintf("%s: %s", fset.Position(n.Pos()), issue))
	}
	for n := range ast.Preorder(file) {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if isMisplacedBenchmark(path, n) {
				report(n, "move "+n.Name.Name+" to a _bench_test.go file")
			}
		case *ast.IfStmt:
			if checksError(n.Body.List, n.Cond) {
				report(n, "use a testify assertion instead of errors.Is")
			}
		case *ast.CaseClause:
			if checksError(n.Body, n.List...) {
				report(n, "use a testify assertion instead of errors.Is")
			}
		case *ast.BasicLit:
			if text, _ := strconv.Unquote(n.Value); quotedString.MatchString(text) {
				report(n, "use %q instead of quoting %s")
			}
		case *ast.CallExpr:
			if constructor, ok := pairConstructors[types.ExprString(n)]; ok {
				report(n, "use "+constructor)
			}
			for _, issue := range messageIssues(n) {
				report(n, issue)
			}
		}
	}
	return issues
}

// isMisplacedBenchmark reports whether fn is a benchmark among the tests in the file at path
func isMisplacedBenchmark(path string, fn *ast.FuncDecl) bool {
	return strings.HasSuffix(path, "_test.go") && !strings.HasSuffix(path, "_bench_test.go") &&
		fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Benchmark") && strings.HasSuffix(types.ExprString(fn.Type), "*testing.B)")
}

// checksError reports whether body, which runs when one of conditions holds, fails a test over an errors.Is result
func checksError(body []ast.Stmt, conditions ...ast.Expr) bool {
	return slices.ContainsFunc(conditions, func(c ast.Expr) bool { return strings.Contains(types.ExprString(c), "errors.Is(") }) &&
		slices.ContainsFunc(body, func(s ast.Stmt) bool {
			x, ok := s.(*ast.ExprStmt)
			return ok && testFailure.MatchString(types.ExprString(x.X))
		})
}
