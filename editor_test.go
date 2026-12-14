package main

import (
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
