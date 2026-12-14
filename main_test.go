package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClip(t *testing.T) {
	if got := clip("short", 100); got != "short" {
		t.Errorf("short string changed: %q", got)
	}
	s := strings.Repeat("a", 1000)
	got := clip(s, 100)
	head, tail := s[:50], s[950:]
	if !strings.HasPrefix(got, head) || !strings.HasSuffix(got, tail) {
		t.Errorf("head/tail not kept")
	}
	if !strings.Contains(got, "900 bytes clipped") {
		t.Errorf("clipped byte count wrong: %q", got)
	}
}

func TestEdit(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	os.WriteFile(p, []byte("one two one three one"), 0644)
	a := map[string]any{"path": p, "old": "one", "new": "1"}

	if _, err := toolEdit(context.Background(), a); err == nil || !strings.Contains(err.Error(), "matches 3 times") {
		t.Errorf("ambiguous without all: %v", err)
	}
	a["all"] = true
	got, err := toolEdit(context.Background(), a)
	if err != nil || got != "edited "+p+" (3 replacement(s))" {
		t.Fatalf("all: %q %v", got, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "1 two 1 three 1" {
		t.Errorf("wrong content: %q", b)
	}
	a["old"], a["new"], a["all"] = "two", "2", false
	if got, err := toolEdit(context.Background(), a); err != nil || got != "edited "+p+" (1 replacement(s))" {
		t.Fatalf("single: %q %v", got, err)
	}
	a["old"] = "nope"
	if _, err := toolEdit(context.Background(), a); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("not found: %v", err)
	}
}

func TestRead(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	os.WriteFile(p, []byte("l1\nl2\nl3\nl4\nl5"), 0644)
	got, err := toolRead(context.Background(), map[string]any{"path": p, "offset": float64(2), "limit": float64(2)})
	if err != nil {
		t.Fatal(err)
	}
	want := "     2\tl2\n     3\tl3\n[2 more lines]"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	got, _ = toolRead(context.Background(), map[string]any{"path": p})
	if strings.Contains(got, "more lines") {
		t.Errorf("default window should cover whole file: %q", got)
	}
}

func TestWrite(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a", "b", "c.txt")
	got, err := toolWrite(context.Background(), map[string]any{"path": p, "content": "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "wrote 5 bytes to " + p; got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "hello" {
		t.Errorf("content wrong: %q %v", b, err)
	}
}

func TestBash(t *testing.T) {
	ctx := context.Background()
	if got, err := toolBash(ctx, map[string]any{"cmd": "echo hi"}); err != nil || got != "hi\n" {
		t.Errorf("echo: %q %v", got, err)
	}
	got, err := toolBash(ctx, map[string]any{"cmd": "exit 3"})
	if err != nil || !strings.HasSuffix(got, "\n[exit 3]") {
		t.Errorf("exit 3: %q %v", got, err)
	}
	start := time.Now()
	got, err = toolBash(ctx, map[string]any{"cmd": "sleep 5", "timeout": float64(1)})
	if err != nil || time.Since(start) > 3*time.Second || !strings.HasSuffix(got, "[timed out after 1s]") {
		t.Errorf("timeout: %q %v (%s)", got, err, time.Since(start))
	}
}
