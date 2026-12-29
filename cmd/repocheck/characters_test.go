package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCharacterIssues(t *testing.T) {
	t.Parallel()
	hidden := string(rune(0x200b))
	contents := "plain\n\xff " + string(rune(0xe9)) + hidden + hidden + "\nplain\n" + hidden
	assert.Equal(t, []string{
		"x.txt:2:5: remove or escape the invisible character U+200B",
		"x.txt:4:1: remove or escape the invisible character U+200B",
	}, characterIssues("x.txt", []byte(contents)), "characterIssues should report each line with an invisible character")

	t.Run("binary file", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, characterIssues("x.png", []byte(strings.Repeat(hidden, 2)+"\x00")), "characterIssues should skip a binary file")
	})
}

func TestIsInvisible(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		r    rune
		exp  bool
	}{
		{"no-break space", 0xa0, true},
		{"soft hyphen", 0xad, true},
		{"combining accent", 0x301, true},
		{"Hangul choseong filler", 0x115f, true},
		{"zero width space", 0x200b, true},
		{"right-to-left override", 0x202e, true},
		{"braille blank", 0x2800, true},
		{"Hangul filler", 0x3164, true},
		{"variation selector", 0xfe0f, true},
		{"byte order mark", 0xfeff, true},
		{"halfwidth Hangul filler", 0xffa0, true},
		{"tag character", 0xe0041, true},
		{"space", ' ', false},
		{"tab", '\t', false},
		{"escape", 0x1b, false},
		{"accented letter", 0xe9, false},
		{"Chinese character", 0x4e2d, false},
		{"emoji", 0x1f31e, false},
		{"replacement character", 0xfffd, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, isInvisible(tc.r), "isInvisible should report only a character that can hide in text")
		})
	}
}
