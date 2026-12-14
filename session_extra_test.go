package main

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessLoadRejectsBadIDs(t *testing.T) {
	sessTestHome(t)
	history := []map[string]any{{"role": "user", "content": "keep"}}
	saveSession(history)
	id := sessID()
	for _, bad := range []string{"../escape", "a/b", `a\b`, ".", "..", ""} {
		if _, err := sessLoad(bad); err == nil {
			t.Errorf("sessLoad(%q) succeeded, want an error", bad)
		}
	}
	if sessID() != id {
		t.Errorf("a rejected load changed the current session to %q, want %q", sessID(), id)
	}
}

func TestSessExportDefaultsToMarkdown(t *testing.T) {
	sessTestHome(t)
	history := []map[string]any{
		{"role": "user", "content": "please list"},
		{"role": "assistant", "content": "done"},
	}
	saveSession(history)
	sessSetName("Demo Session", history)
	path, err := sessExport(history, "export.txt")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if !strings.Contains(got, "## User") || !strings.Contains(got, "## Assistant") || !strings.Contains(got, "# Demo Session") {
		t.Errorf("non-.jsonl export is not Markdown:\n%s", got)
	}
}

func TestSessCopyHelpers(t *testing.T) {
	wantUTF16 := []byte{0xFF, 0xFE, 'h', 0, 'i', 0}
	if got := sessUTF16LE("hi"); !bytes.Equal(got, wantUTF16) {
		t.Errorf("sessUTF16LE(hi) = %v, want %v", got, wantUTF16)
	}
	wantOSC := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("hi")) + "\x07"
	if got := sessOSC52("hi"); got != wantOSC {
		t.Errorf("sessOSC52(hi) = %q, want %q", got, wantOSC)
	}
}

func TestSessListAfterNewSession(t *testing.T) {
	sessTestHome(t)
	h1 := []map[string]any{{"role": "user", "content": "one"}}
	saveSession(h1)
	id1 := sessID()
	sessNew()
	h2 := []map[string]any{{"role": "user", "content": "two"}}
	saveSession(h2)
	id2 := sessID()
	if id1 == id2 {
		t.Fatalf("two sessions got the same id %q", id1)
	}
	if infos := sessList(); len(infos) != 2 {
		t.Errorf("sessList = %+v, want both sessions", infos)
	}
}

func TestSessLoadNewest(t *testing.T) {
	sessTestHome(t)
	h1 := []map[string]any{
		{"role": "user", "content": "first line\nsecond line"},
		{"role": "assistant", "content": "ok"},
	}
	saveSession(h1)
	sessSetName("alpha", h1)
	time.Sleep(2 * time.Millisecond)
	sessNew()
	h2 := []map[string]any{{"role": "user", "content": "second prompt"}}
	saveSession(h2)
	id2 := sessID()
	sessNew()
	got := loadSession()
	if len(got) != 1 || got[0]["content"] != "second prompt" {
		t.Errorf("loadSession loaded %v, want the newest session", got)
	}
	if sessID() != id2 || sessName() != "" {
		t.Errorf("current session = (%q, %q), want (%q, empty)", sessID(), sessName(), id2)
	}
}

func TestSessEmptyHistoryWritesNothing(t *testing.T) {
	home := sessTestHome(t)
	saveSession(nil)
	saveSession([]map[string]any{})
	if _, err := os.Stat(sessDir()); !os.IsNotExist(err) {
		t.Errorf("empty saves created the session directory: %v", err)
	}
	if err := filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != home {
			t.Errorf("empty saves wrote %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
