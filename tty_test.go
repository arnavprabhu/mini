package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestStatusText(t *testing.T) {
	oldMode, oldStats := codeMode, sessionStats
	defer func() { codeMode, sessionStats = oldMode, oldStats }()
	codeMode = true
	sessionStats = usage{prompt: 12345, completion: 450, cached: 9100, cost: 0.0012, last: 54321}
	got := statusText(config{model: "m1", effort: "low"}, []map[string]any{{"role": "user"}})
	want := "model: m1\n" +
		"effort: low\n" +
		"codemode: on\n" +
		"messages: 1\n" +
		"context: 54.3k\n" +
		"session: 12.3k in (9.1k cached) · 450 out · $0.0012"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestSlashNamesComplete(t *testing.T) {
	for _, name := range []string{"/exit", "/quit", "/clear", "/compact", "/code", "/effort", "/model", "/status", "/think", "/help"} {
		if !slices.Contains(slashNames, name) {
			t.Errorf("%s is missing from slashNames", name)
		}
	}
}

func TestSlashEffortAndThink(t *testing.T) {
	cfg := config{effort: "high"}
	var history []map[string]any
	old := showReasoning
	defer func() { showReasoning = old }()

	if !slashCommand("/effort low", &cfg, &history) {
		t.Fatal("/effort quit the session")
	}
	if cfg.effort != "low" {
		t.Errorf("effort = %q, want low", cfg.effort)
	}
	slashCommand("/effort", &cfg, &history)
	if cfg.effort != "low" {
		t.Errorf("bare /effort changed the effort to %q", cfg.effort)
	}
	before := showReasoning
	slashCommand("/think", &cfg, &history)
	if showReasoning == before {
		t.Error("/think did not toggle the reasoning display")
	}
}

func TestBangCommand(t *testing.T) {
	needsBash(t)
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	var history []map[string]any
	bangCommand(context.Background(), "!echo hello", &history)
	if len(history) != 1 {
		t.Fatalf("history = %v", history)
	}
	if history[0]["role"] != "user" {
		t.Errorf("role = %v", history[0]["role"])
	}
	if want := "I ran `echo hello`:\nhello\n"; history[0]["content"] != want {
		t.Errorf("content = %q, want %q", history[0]["content"], want)
	}
	bangCommand(context.Background(), "!  ", &history)
	if len(history) != 1 {
		t.Errorf("an empty ! command appended a message")
	}
}

func TestBangCommandInterrupted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	var history []map[string]any
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	bangCommand(ctx, "!sleep 5", &history)
	if len(history) != 1 {
		t.Fatalf("history = %v", history)
	}
	content, _ := history[0]["content"].(string)
	if !strings.Contains(content, "[interrupted by the user]") {
		t.Errorf("missing the interrupt marker: %q", content)
	}
	if strings.Contains(content, "[exit -1]") {
		t.Errorf("still reports an exit code: %q", content)
	}
}

func TestSessionSavedAfterActions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	oldStats := sessionStats
	defer func() { sessionStats = oldStats }()
	cfg := config{}

	// A ! line saves the message it added.
	var history []map[string]any
	bangCommand(context.Background(), "!echo saved-marker", &history)
	got := loadSession()
	if len(got) != 1 || !strings.Contains(got[0]["content"].(string), "saved-marker") {
		t.Fatalf("after !: %v", got)
	}

	// A successful /compact saves the summary.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"the summary\"}}]}\n\n"+
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2}}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg.baseURL, cfg.model, cfg.effort, cfg.key = srv.URL, "m", "none", "k"
	history = []map[string]any{{"role": "user", "content": "do it"}}
	if err := compactAndSave(context.Background(), &history, cfg); err != nil {
		t.Fatal(err)
	}
	got = loadSession()
	if len(got) != 1 || !strings.HasPrefix(got[0]["content"].(string), "Summary of the conversation so far:\nthe summary") {
		t.Fatalf("after /compact: %v", got)
	}

	// A failed compaction leaves the saved session alone.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadRequest)
	}))
	defer bad.Close()
	cfg.baseURL = bad.URL
	history = []map[string]any{{"role": "user", "content": "unchanged"}}
	if err := compactAndSave(context.Background(), &history, cfg); err == nil {
		t.Fatal("expected an error")
	}
	if got := loadSession(); len(got) != 1 || !strings.HasPrefix(got[0]["content"].(string), "Summary of the conversation") {
		t.Fatalf("after a failed /compact: %v", got)
	}

	// /clear clears the history; an empty history is not written, so the
	// existing session file stays as it is.
	if !slashCommand("/clear", &cfg, &history) {
		t.Fatal("/clear quit the session")
	}
	if got := loadSession(); len(got) != 1 || !strings.HasPrefix(got[0]["content"].(string), "Summary of the conversation") {
		t.Fatalf("after /clear (the saved session should stay): %v", got)
	}
}

func TestKeyText(t *testing.T) {
	for _, c := range []struct {
		name string
		in   string
		want string
		stop bool
	}{
		{"plain", "abc", "abc", false},
		{"utf8", "héllo 日本", "héllo 日本", false},
		{"arrow", "a\x1b[Db", "ab", false},
		{"enter", "a\rb\n", "ab", false},
		{"paste", "x\x1b[200~one\r\ntwo\x1b[201~y", "xone\ntwoy", false},
		{"ctrl-c", "abc\x03def", "abc", true},
		{"lone esc", "abc\x1b", "abc", true},
		{"alt key", "a\x1bb", "a", false},
		{"backspace", "abc\x7f", "ab", false},
		{"backspace ctrl-h", "abc\x08", "ab", false},
		{"backspace utf8", "é\x7f", "", false},
		{"backspace empty", "\x7f", "", false},
		{"backspace mixed", "a\x7fb", "b", false},
		{"incomplete csi", "a\x1b[", "a", false},
	} {
		got, stop := keyText([]byte(c.in))
		if got != c.want || stop != c.stop {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", c.name, got, stop, c.want, c.stop)
		}
	}
}

func TestWatchCancelCollectsText(t *testing.T) {
	keys := make(chan byte, 16)
	for _, b := range []byte("hi\x1b[A") {
		keys <- b
	}
	close(keys)
	typed := make(chan string, 1)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watchCancel(keys, cancel, done, typed)
	if got := <-typed; got != "hi" {
		t.Errorf("typed = %q, want hi", got)
	}
	if ctx.Err() == nil {
		t.Error("a closed stdin must cancel the run")
	}
}
