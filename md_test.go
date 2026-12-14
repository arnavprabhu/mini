package main

import (
	"strings"
	"testing"
)

// mdCases are Markdown samples and their rendered output.
var mdCases = []struct{ in, want string }{
	{"plain text, no markdown\n", "plain text, no markdown\n"},
	{"plain text without a newline", "plain text without a newline"},
	{"# Title\n", "\x1b[1mTitle\x1b[0m\n"},
	{"# a `b` c\n", "\x1b[1ma \x1b[36mb\x1b[0m\x1b[1m c\x1b[0m\n"},
	{"###### Six hashes\n", "\x1b[1mSix hashes\x1b[0m\n"},
	{"####### Seven is not a heading\n", "####### Seven is not a heading\n"},
	{"#no space\n", "#no space\n"},
	{"- one\n* two\n  - indented\n", "• one\n• two\n  • indented\n"},
	{"a **bold** word\n", "a \x1b[1mbold\x1b[0m word\n"},
	{"a `code` word\n", "a \x1b[36mcode\x1b[0m word\n"},
	{"`one` and **two**\n", "\x1b[36mone\x1b[0m and \x1b[1mtwo\x1b[0m\n"},
	{"a * b\n", "a * b\n"},
	{"**unclosed at the end\n", "\x1b[1munclosed at the end\x1b[0m\n"},
	{
		"```\n**not bold**\n# not a heading\n```\n",
		"\x1b[2m```\x1b[0m\n\x1b[36m**not bold**\x1b[0m\n\x1b[36m# not a heading\x1b[0m\n\x1b[2m```\x1b[0m\n",
	},
	{
		"```go\nfmt.Println(1)\n```\n",
		"\x1b[2m```go\x1b[0m\n\x1b[36mfmt.Println(1)\x1b[0m\n\x1b[2m```\x1b[0m\n",
	},
	{"after a fence\n", "after a fence\n"},
}

// renderAll feeds s in one piece.
func renderAll(s string) string {
	var m mdRender
	return m.feed(s) + m.flush()
}

// renderBytes feeds s one byte at a time.
func renderBytes(s string) string {
	var m mdRender
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		b.WriteString(m.feed(s[i : i+1]))
	}
	b.WriteString(m.flush())
	return b.String()
}

func TestMdRender(t *testing.T) {
	for _, c := range mdCases {
		if got := renderAll(c.in); got != c.want {
			t.Errorf("render %q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestMdRenderChunking(t *testing.T) {
	for _, c := range mdCases {
		all, each := renderAll(c.in), renderBytes(c.in)
		if all != each {
			t.Errorf("chunking changed %q:\n all at once %q\n one byte    %q", c.in, all, each)
		}
	}
}

func TestMdRenderFlush(t *testing.T) {
	var m mdRender
	got := m.feed("**open") + m.flush()
	if want := "\x1b[1mopen\x1b[0m"; got != want {
		t.Errorf("flush: got %q, want %q", got, want)
	}
	if got := m.feed("plain"); got != "plain" {
		t.Errorf("renderer not reset after flush: %q", got)
	}
}
