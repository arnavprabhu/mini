package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestEdWidth(t *testing.T) {
	for _, c := range []struct {
		r    rune
		want int
	}{
		{'a', 1},
		{' ', 1},
		{'☀', 1}, // U+2600 is not wide
		{'漢', 2},
		{'あ', 2},
		{'カ', 2},
		{'한', 2},
		{'Ａ', 2}, // fullwidth form
		{'￥', 2}, // fullwidth yen
		{'😀', 2},
		{'\u0301', 0}, // combining acute
		{'\u200d', 0}, // zero-width joiner
		{'\ufe0f', 0}, // variation selector
	} {
		if got := edWidth(c.r); got != c.want {
			t.Errorf("edWidth(%q) = %d, want %d", c.r, got, c.want)
		}
	}
}

func TestLayoutWide(t *testing.T) {
	// Two wide runes after the 2-column prompt fill width 6 exactly and wrap.
	if cr, cc, er, ec := layout([]rune("漢漢"), 2, 6, edWidth); cr != 1 || cc != 0 || er != 1 || ec != 0 {
		t.Errorf("exact wide wrap: %d %d %d %d", cr, cc, er, ec)
	}
	// Width 5: prompt + "ab" is 4 columns, so 漢 does not fit and wraps whole.
	if cr, cc, er, ec := layout([]rune("ab漢"), 2, 5, edWidth); cr != 0 || cc != 4 || er != 1 || ec != 2 {
		t.Errorf("wide wrap whole: %d %d %d %d", cr, cc, er, ec)
	}
	// A combining mark adds no column.
	if cr, cc, er, ec := layout([]rune("a\u0301"), 2, 80, edWidth); cr != 0 || cc != 3 || er != 0 || ec != 3 {
		t.Errorf("combining: %d %d %d %d", cr, cc, er, ec)
	}
	// The width rule is a parameter: with everything 2 columns wide, "aa"
	// after the prompt fills width 6 and wraps.
	two := func(rune) int { return 2 }
	if cr, cc, er, ec := layout([]rune("aa"), 1, 6, two); cr != 0 || cc != 4 || er != 1 || ec != 0 {
		t.Errorf("custom rule: %d %d %d %d", cr, cc, er, ec)
	}
}

func TestEdMoveUpDown(t *testing.T) {
	buf := []rune("ab\ncd")
	if p, ok := edMoveUp(buf, 5); !ok || p != 2 {
		t.Errorf("up from the end: (%d, %v), want (2, true)", p, ok)
	}
	if p, ok := edMoveDown(buf, 2); !ok || p != 5 {
		t.Errorf("down from line 1 end: (%d, %v), want (5, true)", p, ok)
	}
	if _, ok := edMoveUp(buf, 0); ok {
		t.Errorf("up on the first line moved")
	}
	if _, ok := edMoveDown(buf, 5); ok {
		t.Errorf("down on the last line moved")
	}
	// The column is kept, and clamped to the shorter line.
	long := []rune("ab\ncde")
	if p, ok := edMoveUp(long, 6); !ok || p != 2 {
		t.Errorf("clamped up: (%d, %v), want (2, true)", p, ok)
	}
	if p, ok := edMoveDown(long, 2); !ok || p != 5 {
		t.Errorf("down to a longer line: (%d, %v), want (6, true)", p, ok)
	}
	// A wide rune is never split: column 1 on the line "漢x" lands before 漢,
	// column 2 lands after it.
	wide := []rune("ab\n漢x")
	if p, _ := edMoveDown(wide, 1); p != 3 {
		t.Errorf("wide column 1: got %d, want 3 (before 漢)", p)
	}
	if p, _ := edMoveDown(wide, 2); p != 4 {
		t.Errorf("wide column 2: got %d, want 4 (after 漢)", p)
	}
}

func TestEdWord(t *testing.T) {
	buf := []rune("hello world")
	if p := edWordLeft(buf, 11); p != 6 {
		t.Errorf("word left: %d, want 6", p)
	}
	if p := edWordRight(buf, 0); p != 5 {
		t.Errorf("word right: %d, want 5", p)
	}
	path := []rune("foo/bar")
	if p := edWordLeft(path, 7); p != 4 {
		t.Errorf("word left over punctuation: %d, want 4", p)
	}
	if p := edWordRight(path, 0); p != 3 {
		t.Errorf("word right over punctuation: %d, want 3", p)
	}
}

func TestEdKillLine(t *testing.T) {
	buf := []rune("ab\ncd")
	if got := string(edKillLine(buf, 1)); got != "a\ncd" {
		t.Errorf("mid-line: %q, want %q", got, "a\ncd")
	}
	if got := string(edKillLine(buf, 2)); got != "abcd" {
		t.Errorf("at the end of a line: %q, want %q", got, "abcd")
	}
	if got := string(edKillLine(buf, 3)); got != "ab\n" {
		t.Errorf("last line: %q, want %q", got, "ab\n")
	}
}

func TestReadLineMultiline(t *testing.T) {
	var out bytes.Buffer
	type tc struct {
		name, input string
		hist        []string
		want        string
	}
	for _, c := range []tc{
		{"up keeps the column", "ab\x1b\rcd\x1b[AX\r", nil, "abX\ncd"},
		{"down keeps the column", "ab\x1b\rcd\x1b[D\x1b[D\x1b[A\x1b[BX\r", nil, "ab\nXcd"},
		{"up twice reaches the history", "ab\x1b\rcd\x1b[A\x1b[A\r", []string{"prev"}, "prev"},
		{"alt-B", "hello world\x1bbX\r", nil, "hello Xworld"},
		{"alt-F", "hello world\x01\x1bfX\r", nil, "helloX world"},
		{"ctrl-left", "hello world\x1b[1;5DX\r", nil, "hello Xworld"},
		{"option-left", "hello world\x1b[1;3DX\r", nil, "hello Xworld"},
		{"option-right", "hello world\x1b[H\x1b[1;3CX\r", nil, "helloX world"},
		{"ctrl-K mid-line", "ab\x1b\rcd\x1b[D\x1b[D\x0bX\r", nil, "ab\nX"},
	} {
		out.Reset()
		line, ok := readLine(feedBytes(c.input), &out, "› ", "", c.hist, 80)
		if !ok || line != c.want {
			t.Errorf("%s: got (%q, %v), want (%q, true)", c.name, line, ok, c.want)
		}
	}
}

func TestReadLineCtrlL(t *testing.T) {
	var out bytes.Buffer
	line, ok := readLine(feedBytes("abc\x0c\r"), &out, "› ", "", nil, 80)
	if !ok || line != "abc" {
		t.Fatalf("got (%q, %v), want (abc, true)", line, ok)
	}
	if !strings.Contains(out.String(), "\x1b[2J") {
		t.Errorf("Ctrl-L did not clear the screen: %q", out.String())
	}
}

func TestHistAppendLoad(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if got := histLoad(); got != nil {
		t.Fatalf("empty history: got %q, want nil", got)
	}
	histAppend("one")
	histAppend("two\nlines\\here")
	histAppend("two\nlines\\here") // consecutive duplicate: stored once
	histAppend("three")
	want := []string{"one", "two\nlines\\here", "three"}
	if got := histLoad(); !reflect.DeepEqual(got, want) {
		t.Fatalf("histLoad() = %q, want %q", got, want)
	}
	data, err := os.ReadFile(histPath())
	if err != nil {
		t.Fatal(err)
	}
	// Every entry is one line, with newline and backslash escaped.
	if got := strings.Count(string(data), "\n"); got != 3 {
		t.Errorf("history file has %d lines, want 3: %q", got, data)
	}
	if !strings.Contains(string(data), `two\nlines\\here`) {
		t.Errorf("escaped entry missing from %q", data)
	}
}

func TestHistAppendKeepsLast(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := histPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 0; i < histMax; i++ {
		b.WriteString("entry")
		b.WriteString(string(rune('0' + i%10)))
		b.WriteString("\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	histAppend("newest")
	got := histLoad()
	if len(got) != histMax {
		t.Fatalf("kept %d entries, want %d", len(got), histMax)
	}
	if got[len(got)-1] != "newest" {
		t.Errorf("last entry = %q, want newest", got[len(got)-1])
	}
	if got[0] != "entry1" {
		t.Errorf("first entry = %q, want entry1 (the oldest dropped)", got[0])
	}
}
