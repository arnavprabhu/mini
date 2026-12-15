package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStatusText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MINI_CONTEXT", "")
	t.Chdir(t.TempDir())
	oldMode, oldStats, oldSess := codeMode, sessionStats, sessActive
	defer func() { codeMode, sessionStats, sessActive = oldMode, oldStats, oldSess }()
	sessActive = sessCurrent{}
	codeMode = true
	sessionStats = usage{prompt: 12345, completion: 450, cached: 9100, cost: 0.0012, last: 54321}
	got := statusText(config{provider: "opencode", model: "m1", effort: "low"}, []map[string]any{{"role": "user"}})
	want := "model: m1\n" +
		"provider: opencode\n" +
		"thinking: low\n" +
		"codemode: on\n" +
		"messages: 1\n" +
		"context: 54.3k / 200.0k (27%)\n" +
		"session: 12.3k in (9.1k cached) · 450 out · $0.0012\n" +
		"session: not saved yet"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestSlashNamesComplete(t *testing.T) {
	for _, name := range []string{"/model", "/thinking", "/effort", "/login", "/logout", "/settings", "/skills",
		"/new", "/clear", "/resume", "/name", "/session", "/status", "/fork", "/clone", "/compact", "/undo",
		"/copy", "/export", "/reload", "/hotkeys", "/code", "/reasoning", "/show-thinking", "/help", "/quit", "/exit"} {
		if !slices.Contains(slashNames, name) {
			t.Errorf("%s is missing from slashNames", name)
		}
	}
	if slices.Contains(slashNames, "/think") {
		t.Error("/think must not be in slashNames")
	}
}

func TestSlashEffortAndThink(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	settings = nil
	defer func() { settings = nil }()
	cfg := config{provider: "opencode", baseURL: "http://models", model: "m", effort: "high"}
	modelCacheMu.Lock()
	modelCache["http://models"] = []modelInfo{{id: "m", levels: []string{"low", "high"}}}
	modelCacheMu.Unlock()
	t.Cleanup(func() {
		modelCacheMu.Lock()
		modelCache = map[string][]modelInfo{}
		modelCacheMu.Unlock()
	})
	var history []map[string]any
	keys := make(chan byte, 8)
	st := &cmdState{cfg: &cfg, history: &history, keys: keys}
	old := showReasoning
	defer func() { showReasoning = old }()

	if out := cmdExec(st, "/effort low"); out.quit {
		t.Fatal("/effort quit the session")
	}
	if cfg.effort != "low" {
		t.Errorf("effort = %q, want low", cfg.effort)
	}
	keys <- 0x1b // Esc cancels the bare /effort picker.
	cmdExec(st, "/effort")
	if cfg.effort != "low" {
		t.Errorf("bare /effort changed the effort to %q", cfg.effort)
	}
	before := showReasoning
	cmdExec(st, "/reasoning")
	if showReasoning == before {
		t.Error("/reasoning did not toggle the reasoning display")
	}
	before = showReasoning
	cmdExec(st, "/think")
	if showReasoning != before {
		t.Error("/think must not toggle the reasoning display")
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

	// /new clears the history; an empty history is not written, so the
	// existing session file stays as it is.
	keys := make(chan byte, 8)
	st := &cmdState{cfg: &cfg, history: &history, keys: keys}
	if out := cmdExec(st, "/new"); out.quit {
		t.Fatal("/new quit the session")
	}
	if got := loadSession(); len(got) != 1 || !strings.HasPrefix(got[0]["content"].(string), "Summary of the conversation") {
		t.Fatalf("after /new (the saved session should stay): %v", got)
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

func TestInteractiveFirstRun(t *testing.T) {
	var mu sync.Mutex
	auth, chat := "", ""
	gets := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/models":
			mu.Lock()
			gets++
			mu.Unlock()
			fmt.Fprint(w, cmdTestModelsJSON("test-model", "other-model"))
		case r.Method == http.MethodPost && r.URL.Path == "/chat/completions":
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			auth, chat = r.Header.Get("Authorization"), string(b)
			mu.Unlock()
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello back\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	_, keys, e := cmdTestState(t, config{}, nil)
	cmdTestConfig(t, fmt.Sprintf("[opencode]\nurl=%s\nmodel=test-model\n", srv.URL))
	cfg, err := loadConfig()
	if err == nil || cfgKeyError(cfg) == nil {
		t.Fatalf("expected no key: cfg=%+v err=%v", cfg, err)
	}
	done := make(chan struct{})
	go func() { interactiveLoop(&cfg, nil, false, keys); close(done) }()
	cmdTestWait(t, e.err, "no API key is set")
	cmdTestWait(t, e.err, "press Esc to continue")
	cmdTestSend(keys, "\r")
	cmdTestWait(t, e.out, "API key for opencode: ")
	cmdTestSend(keys, "test-key\r")
	cmdTestWait(t, e.err, "logged in to opencode (2 models)")
	cmdTestWait(t, e.err, "opencode/test-model · thinking high · / for commands")
	cmdTestSend(keys, "hello\r")
	cmdTestWait(t, e.out, "hello back")
	time.Sleep(30 * time.Millisecond)
	cmdTestSend(keys, "\x04")
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("interactive loop did not exit")
	}
	mu.Lock()
	gotAuth, gotChat, gotGets := auth, chat, gets
	mu.Unlock()
	if gotGets == 0 || gotAuth != "Bearer test-key" || !strings.Contains(gotChat, `"model":"test-model"`) {
		t.Errorf("gets=%d auth=%q chat=%q", gotGets, gotAuth, gotChat)
	}
	conf := cfgTestRead(t)
	if !strings.Contains(conf, "key=test-key") || !strings.Contains(conf, "MINI_MODEL=test-model") {
		t.Errorf("config after first run = %q", conf)
	}
	if got := loadSession(); len(got) != 2 || got[0]["content"] != "hello" || got[1]["content"] != "hello back" {
		t.Errorf("saved session = %v", got)
	}
}

func TestInteractiveBlockedModelCall(t *testing.T) {
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
		}
		fmt.Fprint(w, cmdTestModelsJSON("test-model"))
	}))
	defer srv.Close()
	_, keys, e := cmdTestState(t, config{}, nil)
	cmdTestConfig(t, fmt.Sprintf("[opencode]\nurl=%s\nmodel=test-model\n", srv.URL))
	cfg, _ := loadConfig()
	done := make(chan struct{})
	go func() { interactiveLoop(&cfg, nil, false, keys); close(done) }()
	cmdTestWait(t, e.err, "no API key is set")
	keys <- 0x1b
	cmdTestWait(t, e.err, "opencode/test-model · thinking high · / for commands")
	cmdTestSend(keys, "blocked message\r")
	cmdTestWait(t, e.err, "error:")
	cmdTestWait(t, e.err, "no API key for opencode")
	deadline := time.Now().Add(2 * time.Second)
	for strings.Count(e.out.String(), "blocked message") < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if strings.Count(e.out.String(), "blocked message") < 2 {
		t.Errorf("typed message was not restored as initial text: %q", e.out.String())
	}
	cmdTestSend(keys, "\x15\x04")
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("interactive loop did not exit")
	}
	if posts != 0 {
		t.Errorf("model was called %d times without a key", posts)
	}
	if len(sessList()) != 0 {
		t.Errorf("blocked message was saved: %v", sessList())
	}
	if cfg.key != "" {
		t.Errorf("cfg.key changed to %q", cfg.key)
	}
}

func TestReadLineMenuEnterShowsLabel(t *testing.T) {
	old := slashMenu
	slashMenu = []pickItem{{"/model", "select a model"}, {"/thinking", "set thinking level"}}
	defer func() { slashMenu = old }()
	var out bytes.Buffer
	line, ok := readLine(feedBytes("/mo\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/model" {
		t.Fatalf("got (%q, %v), want (/model, true)", line, ok)
	}
	if !strings.Contains(out.String(), "\x1b[1m› \x1b[0m/model") {
		t.Errorf("output after Enter did not show the selected label: %q", out.String())
	}
}

func TestInteractivePreloadModels(t *testing.T) {
	t.Run("key present fetches in background", func(t *testing.T) {
		srv := cmdTestModelServer(t, cmdTestModelsJSON("m1"))
		_, keys, e := cmdTestState(t, config{}, nil)
		cmdTestConfig(t, fmt.Sprintf("[opencode]\nurl=%s\nkey=k\nmodel=m1\n", srv.URL))
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { interactiveLoop(&cfg, nil, false, keys); close(done) }()
		cmdTestWait(t, e.err, "opencode/m1 · thinking high · / for commands")
		deadline := time.Now().Add(2 * time.Second)
		for {
			modelCacheMu.Lock()
			n := len(modelCache[srv.URL])
			modelCacheMu.Unlock()
			if n > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("background model list was not fetched")
			}
			time.Sleep(5 * time.Millisecond)
		}
		if strings.Contains(e.out.String(), "model for") || strings.Contains(e.err.String(), "error:") {
			t.Errorf("background fetch printed output: out=%q err=%q", e.out.String(), e.err.String())
		}
		cmdTestSend(keys, "\x04")
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("interactive loop did not exit")
		}
	})
	t.Run("missing key does not fetch", func(t *testing.T) {
		var mu sync.Mutex
		reqs := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			reqs++
			mu.Unlock()
			fmt.Fprint(w, cmdTestModelsJSON("m1"))
		}))
		defer srv.Close()
		_, keys, e := cmdTestState(t, config{}, nil)
		cmdTestConfig(t, fmt.Sprintf("[opencode]\nurl=%s\nmodel=m1\n", srv.URL))
		cfg, err := loadConfig()
		if err == nil || cfgKeyError(cfg) == nil {
			t.Fatalf("expected missing key: cfg=%+v err=%v", cfg, err)
		}
		done := make(chan struct{})
		go func() { interactiveLoop(&cfg, nil, false, keys); close(done) }()
		cmdTestWait(t, e.err, "no API key is set")
		keys <- 0x1b
		cmdTestWait(t, e.err, "opencode/m1 · thinking high · / for commands")
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		got := reqs
		mu.Unlock()
		if got != 0 {
			t.Errorf("models were requested %d times without a key", got)
		}
		cmdTestSend(keys, "\x04")
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("interactive loop did not exit")
		}
	})
}
