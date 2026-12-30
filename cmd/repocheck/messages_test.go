package main

import (
	"go/ast"
	"go/parser"
	"go/types"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessageIssues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, call, exp string
	}{
		{"should in a require message", `require.NoError(t, err, "X should work")`, `require.NoError message needs "must": "X should work"`},
		{"must in an assert message", `assert.NoErrorf(t, err, "%s must work", name)`, `assert.NoErrorf message needs "should": "%s must work"`},
		{"capitalised contraction in a require message", `require.True(t, ok, "Shouldn't fail")`, `require.True message needs "must": "Shouldn't fail"`},
		{"capitalised contraction in an assert message", `assert.True(t, ok, "Mustn’t fail")`, `assert.True message needs "should": "Mustn’t fail"`},
		{"message on its own line", "require.NoError(t, err,\n`X should work`)", `require.NoError message needs "must": "X should work"`},
		{"both words", `require.Error(t, err, "X must fail, as no account should hold Y")`, ""},
		{"neither word", `require.NoError(t, err, "X works")`, ""},
		{"message from a variable", `assert.Equalf(t, 1, 1, msg)`, ""},
		{"nested call", `assert.NotPanics(t, func() { require.NoError(t, err, "X must work") }, "X should not panic")`, ""},
		{"function of another package", `check.NoError(t, err, "X should work")`, ""},
		{"nothing to format", `assert.Equalf(t, 1, 1, "X should match")`, `assert.Equalf has nothing to format, use Equal: "X should match"`},
		{"verb without the f suffix", `require.Equal(t, 1, 1, "X must match %d", 1)`, `require.Equal formats its message, use Equalf: "X must match %d"`},
		{"verb with flags, a width and a precision", `require.Equal(t, 1, 1, "X must be %-+#09.2E", 1.5)`, `require.Equal formats its message, use Equalf: "X must be %-+#09.2E"`},
		{"verb with its width and precision in arguments", `require.Equal(t, 1, 1, "X must be %[3]*.[2]*[1]f", 1.5, 2, 9)`, `require.Equal formats its message, use Equalf: "X must be %[3]*.[2]*[1]f"`},
		{"message formatted with fmt.Sprintf", `require.NoError(t, err, fmt.Sprintf("read %s must succeed", name))`, `require.NoError formats its message, use NoErrorf: "read %s must succeed"`},
		{"message ending with a call to fmt.Sprint", `require.NoError(t, err, "X: "+fmt.Sprint(name, " should load"))`, `require.NoError message needs "must": "X:   should load"`},
		{"escaped percent sign", `assert.Equalf(t, 1, 1, "X should be 100%%")`, ""},
		{"escaped percent sign without the f suffix", `assert.Equal(t, 1, 1, "X should be 100%%")`, `assert.Equal formats its message, use Equalf: "X should be 100%%"`},
		{"literal percent sign", `assert.Equal(t, 1, 1, "X should be 100% of Y")`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.exp != "" {
				tc.exp = "x.go:4:1: " + tc.exp
			}
			assert.Equal(t, tc.exp, strings.Join(sourceIssues("x.go", inFunc(tc.call)), "\n"), "messageIssues should report only a message that breaks the guidelines")
		})
	}
}

func TestMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, call, text string
		complete         bool
	}{
		{"none", `assert.Equal(t, "must", got)`, "", true},
		{"partly from a variable", `require.NoError(t, err, name+" should work")`, " should work", false},
		{"after an expected value", `assert.ErrorContains(t, err, "must be positive", "X should reject zero")`, "X should reject zero", true},
		{"after an expected value with a percent sign", `assert.Contains(t, query, "BTC%2FUSDT", "X should escape the pair")`, "X should escape the pair", true},
		{"after a function call", `assert.Equal(t, "a", mustParse("b"), "X should match")`, "X should match", true},
		{"with what another function returns", `assert.Contains(t, m, k, "X should hold "+strings.TrimSuffix(k, ":%s"))`, "X should hold ", false},
		{"failure alone", `require.FailNow(t, "X should return")`, "X should return", true},
		{"failure with a formatted detail", `require.FailNowf(t, "X must return", "it should take %s", "5s")`, "X must return it should take %s", true},
		{"failure from a variable", `assert.Fail(t, diff, "X should match")`, "X should match", false},
		{"function that takes none", `assert.ObjectsAreEqual("must", "should")`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			expr, err := parser.ParseExpr(tc.call)
			require.NoError(t, err, "parsing the call must not error")
			call, ok := expr.(*ast.CallExpr)
			require.True(t, ok, "the code must be a call")
			_, fn, _ := strings.Cut(types.ExprString(call.Fun), ".")
			text, complete := message(fn, call.Args)
			assert.Equal(t, tc.text, text, "message should return the string literals in the message alone")
			assert.Equal(t, tc.complete, complete, "message should report whether the literals are all of it")
		})
	}
}
