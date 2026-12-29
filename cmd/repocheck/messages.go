package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/stretchr/testify/assert"
)

var (
	mustWord   = regexp.MustCompile(`(?i)\bmust(n.t)?\b`)
	shouldWord = regexp.MustCompile(`(?i)\bshould(n.t)?\b`)
	formatVerb = regexp.MustCompile(`%[-+#0-9.*\[\]]*[a-zA-Z%]`)
)

// messageIssues describes what an assert or require call's message has wrong: the other package's word instead of its
// own, or a message that does not suit the function's f suffix. It leaves a message with neither word alone.
func messageIssues(call *ast.CallExpr) []string {
	fn, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	pkg, ok := fn.X.(*ast.Ident)
	if !ok || pkg.Name != "assert" && pkg.Name != "require" {
		return nil
	}
	text, complete := message(fn.Sel.Name, call.Args)
	word, own, other := "must", mustWord, shouldWord
	if pkg.Name == "assert" {
		word, own, other = "should", shouldWord, mustWord
	}
	var issues []string
	report := func(issue string) {
		issues = append(issues, fmt.Sprintf("%s.%s %s: %q", pkg.Name, fn.Sel.Name, issue, text))
	}
	if other.MatchString(text) && !own.MatchString(text) {
		report("message needs " + strconv.Quote(word))
	}
	if plain, f := strings.CutSuffix(fn.Sel.Name, "f"); f && complete && !strings.Contains(text, "%") {
		report("has nothing to format, use " + plain)
	} else if !f && formatVerb.MatchString(text) {
		report("formats its message, use " + plain + "f")
	}
	return issues
}

// message returns the string literals in the message of a call to an assert or require function, and whether they are
// all of it
func message(fn string, args []ast.Expr) (text string, complete bool) {
	// An Assertions method has its receiver where the package function of the same name has t
	m, ok := reflect.TypeFor[*assert.Assertions]().MethodByName(fn)
	if !ok {
		return "", false
	}
	end := m.Type.NumIn()
	if strings.HasSuffix(fn, "f") {
		end-- // The values to format follow the message
	}
	start := end - 1
	if strings.HasPrefix(fn, "Fail") {
		start = 1 // The failure message comes before the optional detail
	}
	var literals []string
	complete = true
	for _, arg := range args[min(start, len(args)):min(end, len(args))] {
		_, ok := arg.(*ast.BasicLit)
		complete = complete && ok
		ast.Inspect(arg, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok {
				s, _ := strconv.Unquote(lit.Value) // Empty for a number
				literals = append(literals, s)
			}
			// fmt's Sprint functions build the message from what they take; other functions may not
			call, ok := n.(*ast.CallExpr)
			return !ok || strings.HasPrefix(types.ExprString(call.Fun), "fmt.Sprint")
		})
	}
	return strings.Join(literals, " "), complete
}
