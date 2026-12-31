package main

import (
	"bytes"
	"fmt"
	"unicode"
	"unicode/utf8"
)

// characterIssues describes the first invisible character on each line of a text file
func characterIssues(path string, contents []byte) []string {
	if bytes.IndexByte(contents, 0) >= 0 { // A binary file
		return nil
	}
	var issues []string
	var number int
	for line := range bytes.Lines(contents) {
		number++
		if i := bytes.IndexFunc(line, isInvisible); i >= 0 {
			r, _ := utf8.DecodeRune(line[i:])
			issues = append(issues, fmt.Sprintf("%s:%d:%d: remove or escape the invisible character %U", path, number, i+1, r))
		}
	}
	return issues
}

// isInvisible reports whether r can hide in text, as a format, separator or combining character does. It leaves out
// control characters, as the backtester's documentation shows its coloured output with them.
func isInvisible(r rune) bool {
	const brailleBlank = 0x2800
	return r > unicode.MaxASCII && (r == brailleBlank ||
		unicode.In(r, unicode.Cf, unicode.Z, unicode.M, unicode.Other_Default_Ignorable_Code_Point))
}
