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
	{"a *italic* and _also_ word\n", "a \x1b[3mitalic\x1b[0m and \x1b[3malso\x1b[0m word\n"},
	{"keep snake_case_name intact\n", "keep snake_case_name intact\n"},
	{"__bold__ and ***both***\n", "\x1b[1mbold\x1b[0m and \x1b[1m\x1b[3mboth\x1b[0m\n"},
	{"~~removed~~ text\n", "\x1b[9mremoved\x1b[0m text\n"},
	{"`code *not italic* ~~not strike~~`\n", "\x1b[36mcode *not italic* ~~not strike~~\x1b[0m\n"},
	{"see [mini](https://github.com/arnavprabhu/mini) now\n", "see \x1b[4mmini\x1b[0m \x1b[2m(https://github.com/arnavprabhu/mini)\x1b[0m now\n"},
	{"> quoted line\n", "\x1b[2m│\x1b[0m quoted line\n"},
	{"---\n", "\x1b[2m" + strings.Repeat("─", 16) + "\x1b[0m\n"},
	{"***\n", "\x1b[2m" + strings.Repeat("─", 16) + "\x1b[0m\n"},
	{"___\n", "\x1b[2m" + strings.Repeat("─", 16) + "\x1b[0m\n"},
	{"- [ ] todo\n- [x] done\n+ plus\n", "☐ todo\n☑ done\n• plus\n"},
	{"~~~\ncode\n~~~\n", "\x1b[2m~~~\x1b[0m\n\x1b[36mcode\x1b[0m\n\x1b[2m~~~\x1b[0m\n"},
	{
		"| a | b |\n|---|---|\n",
		"\x1b[2m┌───┬───┐\x1b[0m\n" +
			"\x1b[2m│\x1b[0m \x1b[1ma\x1b[0m \x1b[2m│\x1b[0m \x1b[1mb\x1b[0m \x1b[2m│\x1b[0m\n" +
			"\x1b[2m├───┼───┤\x1b[0m\n" +
			"\x1b[2m└───┴───┘\x1b[0m\n",
	},
	{
		"| Name | Value |\n|:---|---:|\n| `mini` | **42** |\n| go | 1000 |\n\nAfter table\n",
		"\x1b[2m┌──────┬───────┐\x1b[0m\n" +
			"\x1b[2m│\x1b[0m \x1b[1mName\x1b[0m \x1b[2m│\x1b[0m \x1b[1mValue\x1b[0m \x1b[2m│\x1b[0m\n" +
			"\x1b[2m├──────┼───────┤\x1b[0m\n" +
			"\x1b[2m│\x1b[0m \x1b[36mmini\x1b[0m \x1b[2m│\x1b[0m    \x1b[1m42\x1b[0m \x1b[2m│\x1b[0m\n" +
			"\x1b[2m│\x1b[0m go   \x1b[2m│\x1b[0m  1000 \x1b[2m│\x1b[0m\n" +
			"\x1b[2m└──────┴───────┘\x1b[0m\n" +
			"\nAfter table\n",
	},
	{
		"| Col |\n|:---:|\n| hi |\n| center |\n",
		"\x1b[2m┌────────┐\x1b[0m\n" +
			"\x1b[2m│\x1b[0m  \x1b[1mCol\x1b[0m   \x1b[2m│\x1b[0m\n" +
			"\x1b[2m├────────┤\x1b[0m\n" +
			"\x1b[2m│\x1b[0m   hi   \x1b[2m│\x1b[0m\n" +
			"\x1b[2m│\x1b[0m center \x1b[2m│\x1b[0m\n" +
			"\x1b[2m└────────┘\x1b[0m\n",
	},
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

// mdWrapCases are samples rendered at a width, with the wrapped output.
var mdWrapCases = []struct {
	in, want string
	width    int
}{
	{
		"The quick brown fox jumps over the lazy dog and keeps running far away\n",
		"The quick brown fox jumps over the lazy\ndog and keeps running far away\n",
		40,
	},
	{
		"  - a long bullet item that has many words and keeps going past the width\n",
		"  • a long bullet item that has many\n    words and keeps going past the width\n",
		40,
	},
	{
		"    - nested bullet with enough words to wrap around the line for sure\n",
		"    • nested bullet with enough words to\n      wrap around the line for sure\n",
		40,
	},
	{
		"10. numbered item text that is long enough to wrap at the width\n",
		"10. numbered item text that is long\n    enough to wrap at the width\n",
		40,
	},
	{
		"10. aaaa bbbb cccc dddd eeee ffff\n",
		"10. aaaa bbbb cccc\n    dddd eeee ffff\n",
		20,
	},
	{
		"  - aaaa bbbb cccc dddd eeee ffff gggg\n",
		"  • aaaa bbbb cccc\n    dddd eeee ffff\n    gggg\n",
		20,
	},
	{
		"words **bold text that crosses the wrap point here** end\n",
		"words \x1b[1mbold text that\ncrosses the wrap\npoint here\x1b[0m end\n",
		20,
	},
	{
		"words `code text that crosses the wrap` end\n",
		"words \x1b[36mcode text that\ncrosses the wrap\x1b[0m end\n",
		20,
	},
	{
		"short supercalifragilisticexpialidocious end\n",
		"short\nsupercalifragilisticexpialidocious\nend\n",
		20,
	},
	{
		"```\n" + strings.Repeat("x", 60) + "\n```\n",
		"\x1b[2m```\x1b[0m\n\x1b[36m" + strings.Repeat("x", 60) + "\x1b[0m\n\x1b[2m```\x1b[0m\n",
		20,
	},
	{
		"| a | b | a long table cell that does not wrap |\n",
		"| a | b | a long table cell that does not wrap |\n",
		20,
	},
	{
		"日本語 テキスト 漢字 もっと 長い 文章です\n",
		"日本語 テキスト 漢字\nもっと 長い 文章です\n",
		20,
	},
	{
		"12345678901234567890\n",
		"12345678901234567890\n",
		20,
	},
	{
		"12345678901234567890 next\n",
		"12345678901234567890\nnext\n",
		20,
	},
	{
		"# a heading that is long enough to wrap\n",
		"\x1b[1ma heading that is\nlong enough to wrap\x1b[0m\n",
		20,
	},
	{
		"hello world\nmore text without newline",
		"hello\nworld\nmore text\nwithout\nnewline",
		10,
	},
	{
		"> a long blockquote line that wraps cleanly under the bar\n",
		"\x1b[2m│\x1b[0m a long blockquote\n\x1b[2m│\x1b[0m line that wraps\n\x1b[2m│\x1b[0m cleanly under the\n\x1b[2m│\x1b[0m bar\n",
		20,
	},
	{
		"---\n",
		"\x1b[2m" + strings.Repeat("─", 20) + "\x1b[0m\n",
		20,
	},
}

// renderWidth feeds s in one piece at a width.
func renderWidth(s string, width int) string {
	m := mdRender{width: width}
	return m.feed(s) + m.flush()
}

// renderWidthBytes feeds s one byte at a time at a width.
func renderWidthBytes(s string, width int) string {
	m := mdRender{width: width}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		b.WriteString(m.feed(s[i : i+1]))
	}
	b.WriteString(m.flush())
	return b.String()
}

func TestMdWrap(t *testing.T) {
	for _, c := range mdWrapCases {
		got := renderWidth(c.in, c.width)
		if got != c.want {
			t.Errorf("wrap %q at %d:\n got %q\nwant %q", c.in, c.width, got, c.want)
		}
		for _, line := range strings.Split(got, "\n") {
			if strings.HasSuffix(line, " ") {
				t.Errorf("wrap %q at %d left a trailing space in %q", c.in, c.width, line)
			}
		}
	}
}

func TestMdWrapChunking(t *testing.T) {
	for _, c := range mdWrapCases {
		all, each := renderWidth(c.in, c.width), renderWidthBytes(c.in, c.width)
		if all != each {
			t.Errorf("chunking changed %q at %d:\n all at once %q\n one byte    %q", c.in, c.width, all, each)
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

func TestMdRenderBaseStyle(t *testing.T) {
	m := mdRender{base: "\x1b[2m"}
	got := m.feed("**step** and `code`\n") + m.flush()
	want := "\x1b[2m\x1b[1mstep\x1b[0m\x1b[2m and \x1b[36mcode\x1b[0m\x1b[2m\n\x1b[0m"
	if got != want {
		t.Errorf("dim base:\n got %q\nwant %q", got, want)
	}
}

func TestMdTableWideCharsAndEscapedPipe(t *testing.T) {
	in := "| Key | Desc |\n|---|---|\n| a\\|b | 日本 |\n"
	got := renderAll(in)
	each := renderBytes(in)
	if got != each {
		t.Fatalf("chunking mismatch:\nall: %q\none: %q", got, each)
	}
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 table lines, got %d:\n%s", len(lines), got)
	}
	wantW := ansiDisplayWidth(lines[0])
	for i, l := range lines {
		if w := ansiDisplayWidth(l); w != wantW {
			t.Errorf("line %d width = %d, want %d: %q", i, w, wantW, l)
		}
	}
	if !strings.Contains(got, "a|b") {
		t.Errorf("escaped pipe not preserved: %q", got)
	}
}
