package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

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
