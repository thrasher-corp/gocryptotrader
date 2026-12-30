package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// inFunc returns a Go file with code on the fourth line, in a function's body
func inFunc(code string) []byte {
	return []byte("package x\n\nfunc f() {\n" + code + "\n}\n")
}

// parseFunc returns the function a Go file declares
func parseFunc(t *testing.T, src []byte) *ast.FuncDecl {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "", src, parser.SkipObjectResolution)
	require.NoError(t, err, "parsing the file must not error")
	fn, ok := file.Decls[0].(*ast.FuncDecl)
	require.True(t, ok, "the file must declare a function")
	return fn
}

func TestSourceIssues(t *testing.T) {
	t.Parallel()
	const verb = "%s" // Kept apart from its quotes, as cmd/repocheck checks this file too
	for _, tc := range []struct {
		name, code, exp string
	}{
		{"BTC-USD pair", `f(currency.NewPair(currency.BTC, currency.USD))`, "x.go:4:3: use currency.NewBTCUSD()"},
		{"BTC-USDC pair", `f(currency.NewPair(currency.BTC, currency.USDC))`, "x.go:4:3: use currency.NewBTCUSDC()"},
		{"BTC-USDT pair on two lines", "f(currency.NewPair(currency.BTC,\ncurrency.USDT))", "x.go:4:3: use currency.NewBTCUSDT()"},
		{"pair without its own constructor", `f(currency.NewPair(currency.BTC, currency.EUR))`, ""},
		{"pair in a string", `f("currency.NewPair(currency.BTC, currency.USD)")`, ""},
		{"verb in single quotes", `f("open '` + verb + `': %w")`, "x.go:4:3: use %q instead of quoting %s"},
		{"verb in backticks", "f(\"open `" + verb + "`\")", "x.go:4:3: use %q instead of quoting %s"},
		{"verb in single quotes in a raw string", "f(`open\n'" + verb + "'`)", "x.go:4:3: use %q instead of quoting %s"},
		{"verb alone in a raw string", "f(`" + verb + "`)", ""},
		{"verb before an apostrophe", `f("open %s's file")`, ""},
		{"quoted verb in a comment", `// open '` + verb + `'`, ""},
		{"error checked by hand", `if !errors.Is(err, errX) { t.Errorf("got %v", err) }`, "x.go:4:1: use a testify assertion instead of errors.Is"},
		{"error checked in a case", "switch {\ncase err == nil, !errors.Is(err, errX):\nt.Fatal(err)\n}", "x.go:5:1: use a testify assertion instead of errors.Is"},
		{"error handled in a case", "switch {\ncase !errors.Is(err, errX):\nreturn err\n}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, strings.Join(sourceIssues("x.go", inFunc(tc.code)), "\n"), "sourceIssues should report only code that breaks the guidelines")
		})
	}

	t.Run("benchmark", func(t *testing.T) {
		t.Parallel()
		issues := sourceIssues("x_test.go", []byte("package x\n\nfunc BenchmarkX(b *testing.B) {}\n"))
		assert.Equal(t, []string{"x_test.go:3:1: move BenchmarkX to a _bench_test.go file"}, issues, "sourceIssues should report a benchmark among tests")
	})

	t.Run("file that does not parse", func(t *testing.T) {
		t.Parallel()
		assert.Contains(t, strings.Join(sourceIssues("x.go", []byte("package x\n\nfunc f( {\n")), "\n"), "x.go:3:9: expected ')'", "sourceIssues should report the parse error")
	})

	t.Run("file in another language", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, sourceIssues("x.txt", inFunc(`f(currency.NewPair(currency.BTC, currency.USD))`)), "sourceIssues should check only Go files")
	})
}

func TestIsMisplacedBenchmark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, code string
		exp              bool
	}{
		{"benchmark among tests", "x_test.go", "func BenchmarkX(b *testing.B) {}", true},
		{"benchmark in its own file", "x_bench_test.go", "func BenchmarkX(b *testing.B) {}", false},
		{"function outside tests", "x.go", "func BenchmarkX(b *testing.B) {}", false},
		{"helper", "x_test.go", "func benchmarkX(b *testing.B) {}", false},
		{"method", "x_test.go", "func (s) BenchmarkX(b *testing.B) {}", false},
		{"function of another type", "x_test.go", "func BenchmarkFixture() {}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fn := parseFunc(t, []byte("package x\n\n"+tc.code))
			assert.Equal(t, tc.exp, isMisplacedBenchmark(tc.path, fn), "isMisplacedBenchmark should report only a benchmark among tests")
		})
	}
}

func TestChecksError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code string
		exp        bool
	}{
		{"error checked after other code", `if _, err := g(); err != nil && !errors.Is(err, errX) { log(err); b.Fatal(err) }`, true},
		{"error that should not match", `if errors.Is(err, errX) { tb.FailNow() }`, true},
		{"error failed with assert.Fail", `if !errors.Is(err, errX) { assert.Fail(t, "X should fail") }`, true},
		{"error failed with assert.FailNowf", `if !errors.Is(err, errX) { assert.FailNowf(t, "X should fail", "got %v", err) }`, true},
		{"error failed with require.Failf", `if !errors.Is(err, errX) { require.Failf(t, "X must fail", "got %v", err) }`, true},
		{"error failed with require.FailNow", `if !errors.Is(err, errX) { require.FailNow(t, "X must fail") }`, true},
		{"error handled without failing the test", `if errors.Is(err, errX) { return }`, false},
		{"error handled with another assertion", `if errors.Is(err, errX) { assert.Empty(t, book, "X should be empty") }`, false},
		{"test failed without errors.Is", `if err != nil { t.Fatal(err) }`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stmt, ok := parseFunc(t, inFunc(tc.code)).Body.List[0].(*ast.IfStmt)
			require.True(t, ok, "the code must be an if statement")
			assert.Equal(t, tc.exp, checksError(stmt.Body.List, stmt.Cond), "checksError should report only a test failed over errors.Is")
		})
	}
}
