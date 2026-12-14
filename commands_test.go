package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// cmdTestBuf is a concurrency-safe output buffer filled from a pipe.
type cmdTestBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

// Write appends p to the buffer.
func (b *cmdTestBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

// String returns the output written so far.
func (b *cmdTestBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// Reset clears the buffer.
func (b *cmdTestBuf) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.b.Reset()
}

// cmdTestIO holds the captured stdout and stderr buffers of one test.
type cmdTestIO struct {
	out, err *cmdTestBuf
	oldOut   *os.File
	oldErr   *os.File
	wOut     *os.File
	wErr     *os.File
	wg       sync.WaitGroup
}

// cmdTestCapture replaces os.Stdout and os.Stderr until the test ends.
func cmdTestCapture(t *testing.T) *cmdTestIO {
	t.Helper()
	ro, wo, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	re, we, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	c := &cmdTestIO{out: &cmdTestBuf{}, err: &cmdTestBuf{}, oldOut: os.Stdout, oldErr: os.Stderr, wOut: wo, wErr: we}
	os.Stdout, os.Stderr = wo, we
	c.wg.Add(2)
	go func() { defer c.wg.Done(); io.Copy(c.out, ro) }()
	go func() { defer c.wg.Done(); io.Copy(c.err, re) }()
	t.Cleanup(func() {
		wo.Close()
		we.Close()
		os.Stdout, os.Stderr = c.oldOut, c.oldErr
		c.wg.Wait()
		ro.Close()
		re.Close()
	})
	return c
}

// cmdTestState sets up an isolated temp HOME and cwd, resets globals and captures output.
func cmdTestState(t *testing.T, c config, h []map[string]any) (*cmdState, chan byte, *cmdTestIO) {
	t.Helper()
	cfgTestSetup(t)
	t.Chdir(t.TempDir())
	oldMode, oldShow, oldStats := codeMode, showReasoning, sessionStats
	oldSess, oldClock, oldPrompt := sessActive, sessClock, systemPromptCache
	oldMenu, oldArgs, oldCfg := slashMenu, slashArgs, cmdCfg
	t.Cleanup(func() {
		codeMode, showReasoning, sessionStats = oldMode, oldShow, oldStats
		sessActive, sessClock, systemPromptCache = oldSess, oldClock, oldPrompt
		slashMenu, slashArgs, cmdCfg = oldMenu, oldArgs, oldCfg
	})
	codeMode, showReasoning, sessionStats = false, false, usage{}
	sessActive, sessClock, systemPromptCache = sessCurrent{}, time.Time{}, ""
	slashMenu, slashArgs, cmdCfg = nil, nil, nil
	keys := make(chan byte, 4096)
	e := cmdTestCapture(t)
	return &cmdState{cfg: &c, history: &h, keys: keys}, keys, e
}

// cmdTestSend queues the bytes of s on keys.
func cmdTestSend(keys chan byte, s string) {
	for i := 0; i < len(s); i++ {
		keys <- s[i]
	}
}

// cmdTestWait polls w until it contains sub or the timeout expires.
func cmdTestWait(t *testing.T, w *cmdTestBuf, sub string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if strings.Contains(w.String(), sub) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %q in output %q", sub, w.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// cmdTestContains waits briefly and reports whether w contains sub.
func cmdTestContains(t *testing.T, w *cmdTestBuf, sub string) bool {
	t.Helper()
	deadline := time.Now().Add(200 * time.Millisecond)
	for {
		if strings.Contains(w.String(), sub) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// cmdTestModelsJSON builds a /models response for the given ids, all with low/high levels.
func cmdTestModelsJSON(ids ...string) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprintf(`{"id":%q,"name":%q,"capabilities":{"reasoning":{"effort":["low","high"]}}}`, id, id+" model")
	}
	return `{"data":[` + strings.Join(parts, ",") + `]}`
}

// cmdTestModelServer serves GET /models with data and closes with the test.
func cmdTestModelServer(t *testing.T, data string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/models" {
			fmt.Fprint(w, data)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// cmdTestConfig writes the config text for a test.
func cmdTestConfig(t *testing.T, text string) {
	t.Helper()
	cfgTestWrite(t, text)
}

func TestMenuAndCompletion(t *testing.T) {
	cfg := config{provider: "opencode", baseURL: "http://models", model: "m1", effort: "high", key: "k"}
	st, _, _ := cmdTestState(t, cfg, nil)
	cmdTestConfig(t, "[openai]\nkey=stored\n[opencode]\nurl=http://models\n")
	modelCacheMu.Lock()
	modelCache[cfg.baseURL] = []modelInfo{{id: "m1", levels: []string{"low", "high"}}, {id: "m2"}}
	modelCacheMu.Unlock()
	cmdSync(st.cfg)
	if slashMenu == nil || len(slashMenu) != len(cmdSpecs) {
		t.Fatalf("menu has %d rows, want %d", len(slashMenu), len(cmdSpecs))
	}
	labels := map[string]bool{}
	for i, it := range slashMenu {
		if it.label != cmdSpecs[i].name || it.note == "" {
			t.Errorf("menu row %d = %+v", i, it)
		}
		labels[it.label] = true
		if !containsString(slashNames, it.label) {
			t.Errorf("%s missing from slashNames", it.label)
		}
	}
	for _, s := range cmdSpecs {
		for _, a := range s.aliases {
			if !containsString(slashNames, a) {
				t.Errorf("alias %s missing from slashNames", a)
			}
			for label := range labels {
				if label != a && strings.HasPrefix(label, a) {
					t.Errorf("alias %s is a strict prefix of %s", a, label)
				}
			}
		}
	}
	if len(slashNames) != len(cmdAllNames()) || containsString(slashNames, "/think") || containsString(slashNames, "//think") {
		t.Errorf("slashNames = %v", slashNames)
	}
	got := slashArgs("/model")
	for _, want := range []string{"m1", "m2", "opencode/", "openai/", "ollama/"} {
		if !containsString(got, want) {
			t.Errorf("/model args %v missing %s", got, want)
		}
	}
	for _, cmd := range []string{"/thinking", "/effort"} {
		if a, b := slashArgs(cmd), modelLevels(*st.cfg); strings.Join(a, ",") != strings.Join(b, ",") {
			t.Errorf("%s args = %v, want %v", cmd, a, b)
		}
	}
	if !containsString(slashArgs("/login"), "opencode") || !containsString(slashArgs("/login"), "openai") {
		t.Errorf("/login args = %v", slashArgs("/login"))
	}
	if got := slashArgs("/logout"); len(got) != 1 || got[0] != "openai" {
		t.Errorf("/logout args = %v, want [openai]", got)
	}
	if slashArgs("/help") != nil || slashArgs("/export") != nil {
		t.Error("other commands should have nil argument completion")
	}
}

func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func TestThinkingCommand(t *testing.T) {
	st, keys, e := cmdTestState(t, config{provider: "opencode", model: "m", effort: "high"}, nil)
	if out := cmdExec(st, "/thinking low"); out.quit {
		t.Fatal("/thinking quit")
	}
	cmdTestWait(t, e.err, "thinking: low")
	if st.cfg.effort != "low" || !strings.Contains(cfgTestRead(t), "MINI_EFFORT=low") {
		t.Errorf("effort = %q config = %q", st.cfg.effort, cfgTestRead(t))
	}
	cmdExec(st, "/thinking bogus")
	cmdTestWait(t, e.err, "not available")
	if st.cfg.effort != "low" {
		t.Errorf("invalid level changed effort to %s", st.cfg.effort)
	}
	cmdTestSend(keys, "max\r")
	cmdExec(st, "/thinking")
	cmdTestWait(t, e.err, "thinking: max")
	if st.cfg.effort != "max" {
		t.Errorf("picker effort = %q, want max", st.cfg.effort)
	}
	keys <- 0x1b
	cmdExec(st, "/thinking")
	if st.cfg.effort != "max" {
		t.Errorf("Esc changed effort to %q", st.cfg.effort)
	}
	cmdExec(st, "/effort high")
	cmdTestWait(t, e.err, "thinking: high")
	if st.cfg.effort != "high" {
		t.Errorf("alias effort = %q", st.cfg.effort)
	}
}

func TestModelCommand(t *testing.T) {
	t.Run("ref clamp and env warning", func(t *testing.T) {
		st, _, e := cmdTestState(t, config{provider: "opencode", baseURL: "http://models", model: "m", effort: "high"}, nil)
		cmdTestConfig(t, "[opencode]\nurl=http://models\n")
		modelCacheMu.Lock()
		modelCache["http://models"] = []modelInfo{{id: "m2", levels: []string{"low", "medium"}}}
		modelCacheMu.Unlock()
		t.Setenv("MINI_MODEL", "env-model")
		cmdExec(st, "/model m2")
		cmdTestWait(t, e.err, "model: opencode/m2 · thinking: medium")
		cmdTestWait(t, e.err, "clamped")
		cmdTestWait(t, e.err, "MINI_MODEL")
		cmdTestWait(t, e.err, "next start")
		if st.cfg.model != "m2" || st.cfg.effort != "medium" {
			t.Errorf("cfg = %+v", st.cfg)
		}
		conf := cfgTestRead(t)
		if !strings.Contains(conf, "MINI_MODEL=m2") || !strings.Contains(conf, "MINI_EFFORT=medium") {
			t.Errorf("config = %q", conf)
		}
	})
	t.Run("picker and provider login switch", func(t *testing.T) {
		srv1 := cmdTestModelServer(t, cmdTestModelsJSON("m1", "m2"))
		srv2 := cmdTestModelServer(t, cmdTestModelsJSON("o1", "o2"))
		cfg := config{provider: "opencode", baseURL: srv1.URL, model: "m1", effort: "high", key: "k"}
		st, keys, e := cmdTestState(t, cfg, nil)
		cmdTestConfig(t, fmt.Sprintf("MINI_PROVIDER=opencode\nMINI_MODEL=m1\n[opencode]\nurl=%s\n[openai]\nurl=%s\n", srv1.URL, srv2.URL))
		done := make(chan cmdOutcome, 1)
		go func() { done <- cmdExec(st, "/model") }()
		cmdTestWait(t, e.out, "model for opencode")
		if !cmdTestContains(t, e.out, "no key") || !cmdTestContains(t, e.out, "openai/") {
			t.Errorf("provider row missing no key note: %q", e.out.String())
		}
		cmdTestSend(keys, "\x1b[B\r")
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("model picker timed out")
		}
		cmdTestWait(t, e.err, "model: opencode/m2")
		if st.cfg.model != "m2" || !strings.Contains(cfgTestRead(t), "MINI_MODEL=m2") {
			t.Errorf("after pick cfg=%+v config=%q", st.cfg, cfgTestRead(t))
		}
		e.out.Reset()
		e.err.Reset()
		go func() { done <- cmdExec(st, "/model") }()
		cmdTestWait(t, e.out, "model for opencode")
		cmdTestSend(keys, "openai/\r")
		cmdTestWait(t, e.out, "API key for openai: ")
		cmdTestSend(keys, "okey\r")
		cmdTestWait(t, e.out, "model for openai")
		cmdTestSend(keys, "o2\r")
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("provider switch timed out")
		}
		cmdTestWait(t, e.err, "logged in to openai (2 models)")
		cmdTestWait(t, e.err, "model: openai/o2")
		if st.cfg.provider != "openai" || st.cfg.model != "o2" || st.cfg.key != "okey" || st.cfg.baseURL != srv2.URL {
			t.Errorf("switched cfg = %+v", st.cfg)
		}
		conf := cfgTestRead(t)
		if !strings.Contains(conf, "MINI_PROVIDER=openai") || !strings.Contains(conf, "key=okey") {
			t.Errorf("switched config = %q", conf)
		}
	})
	t.Run("list failure", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer srv.Close()
		st, _, e := cmdTestState(t, config{provider: "opencode", baseURL: srv.URL, model: "m", effort: "high", key: "k"}, nil)
		cmdTestConfig(t, fmt.Sprintf("[opencode]\nurl=%s\n", srv.URL))
		cmdExec(st, "/model")
		cmdTestWait(t, e.err, "type /model <id> to set a model by name")
		if st.cfg.model != "m" {
			t.Errorf("model changed to %s", st.cfg.model)
		}
	})
}

func TestLoginCommand(t *testing.T) {
	t.Run("provider picker", func(t *testing.T) {
		var gotAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			fmt.Fprint(w, cmdTestModelsJSON("m1", "m2"))
		}))
		defer srv.Close()
		st, keys, e := cmdTestState(t, config{provider: "opencode", baseURL: srv.URL, model: "old", effort: "high"}, nil)
		cmdTestConfig(t, fmt.Sprintf("[opencode]\nurl=%s\n", srv.URL))
		cmdTestSend(keys, "\rtest-key\r")
		cmdExec(st, "/login")
		cmdTestWait(t, e.out, "add a custom provider")
		if !cmdTestContains(t, e.out, "no key needed") || !cmdTestContains(t, e.out, "no key") {
			t.Errorf("login picker notes missing: %q", e.out.String())
		}
		cmdTestWait(t, e.err, "logged in to opencode (2 models)")
		if st.cfg.key != "test-key" || st.cfg.provider != "opencode" || st.cfg.model != "deepseek-v4.1-flash" {
			t.Errorf("cfg = %+v", st.cfg)
		}
		if gotAuth != "Bearer test-key" || !strings.Contains(cfgTestRead(t), "key=test-key") {
			t.Errorf("auth=%q config=%q", gotAuth, cfgTestRead(t))
		}
	})
	t.Run("check failure and cancel", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "denied", http.StatusUnauthorized)
		}))
		defer srv.Close()
		st, keys, e := cmdTestState(t, config{provider: "opencode", baseURL: srv.URL, model: "old", effort: "high"}, nil)
		cmdTestConfig(t, fmt.Sprintf("[opencode]\nurl=%s\n", srv.URL))
		cmdTestSend(keys, "\rtest-key\r")
		cmdExec(st, "/login")
		cmdTestWait(t, e.err, "the key was saved; /logout opencode removes it")
		srv2 := cmdTestModelServer(t, cmdTestModelsJSON("m1"))
		st2, keys2, _ := cmdTestState(t, config{provider: "opencode", baseURL: srv2.URL, model: "m1", effort: "high"}, nil)
		cmdTestConfig(t, fmt.Sprintf("[opencode]\nurl=%s\n", srv2.URL))
		cmdTestSend(keys2, "\r\r")
		cmdExec(st2, "/login")
		if st2.cfg.key != "" || strings.Contains(cfgTestRead(t), "key=") {
			t.Errorf("empty answer saved a key: cfg=%+v config=%q", st2.cfg, cfgTestRead(t))
		}
	})
	t.Run("custom provider", func(t *testing.T) {
		srv := cmdTestModelServer(t, cmdTestModelsJSON("c1", "c2"))
		st, keys, e := cmdTestState(t, config{provider: "opencode", baseURL: "http://old", model: "m", effort: "high", key: "k"}, nil)
		cmdTestConfig(t, "[opencode]\nurl=http://old\nkey=k\n")
		cmdTestSend(keys, "add\rmyprov\r"+srv.URL+"\rck\r")
		done := make(chan cmdOutcome, 1)
		go func() { done <- cmdExec(st, "/login") }()
		cmdTestWait(t, e.out, "model for myprov")
		cmdTestSend(keys, "c2\r")
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("custom login timed out")
		}
		cmdTestWait(t, e.err, "logged in to myprov (2 models)")
		cmdTestWait(t, e.err, "model: myprov/c2")
		conf := cfgTestRead(t)
		for _, want := range []string{"[myprov]", "url=" + srv.URL, "key=ck", "model=c2"} {
			if !strings.Contains(conf, want) {
				t.Errorf("config %q missing %q", conf, want)
			}
		}
		if st.cfg.provider != "myprov" || st.cfg.model != "c2" || st.cfg.key != "ck" {
			t.Errorf("cfg = %+v", st.cfg)
		}
	})
}

func TestLogoutCommand(t *testing.T) {
	t.Run("current with key file", func(t *testing.T) {
		srv := cmdTestModelServer(t, cmdTestModelsJSON("m1"))
		st, keys, e := cmdTestState(t, config{provider: "opencode", baseURL: srv.URL, model: "m1", effort: "high", key: "stored"}, nil)
		cmdTestConfig(t, fmt.Sprintf("[opencode]\nurl=%s\nkey=stored\n", srv.URL))
		keyPath := filepath.Join(homeDir(), ".config", "mini", "key")
		if err := os.WriteFile(keyPath, []byte("file-key\n"), 0600); err != nil {
			t.Fatal(err)
		}
		cmdTestSend(keys, "\r")
		cmdExec(st, "/logout")
		cmdTestWait(t, e.err, "logged out of opencode")
		cmdTestWait(t, e.err, "still comes from the environment or ~/.config/mini/key")
		if st.cfg.key != "file-key" {
			t.Errorf("cfg.key = %q, want file-key", st.cfg.key)
		}
		if b, err := os.ReadFile(keyPath); err != nil || string(b) != "file-key\n" {
			t.Errorf("key file changed: %q %v", b, err)
		}
		if strings.Contains(cfgTestRead(t), "key=stored") {
			t.Errorf("stored key remained: %q", cfgTestRead(t))
		}
	})
	t.Run("arg and env fallback", func(t *testing.T) {
		srv := cmdTestModelServer(t, cmdTestModelsJSON("m1"))
		st, _, e := cmdTestState(t, config{provider: "openai", baseURL: srv.URL, model: "m1", effort: "high", key: "old"}, nil)
		cmdTestConfig(t, fmt.Sprintf("[openai]\nurl=%s\nkey=old\n", srv.URL))
		t.Setenv("OPENAI_API_KEY", "env-key")
		cmdExec(st, "/logout openai")
		cmdTestWait(t, e.err, "logged out of openai")
		cmdTestWait(t, e.err, "still comes from the environment")
		if st.cfg.key != "env-key" || strings.Contains(cfgTestRead(t), "key=old") {
			t.Errorf("cfg=%+v config=%q", st.cfg, cfgTestRead(t))
		}
		cmdExec(st, "/logout")
		cmdTestWait(t, e.err, "no saved provider keys")
		cmdExec(st, "/logout nope")
		cmdTestWait(t, e.err, "unknown provider nope")
	})
}

func TestSessionCommands(t *testing.T) {
	t.Run("new keeps old file", func(t *testing.T) {
		st, _, _ := cmdTestState(t, config{session: "old"}, []map[string]any{{"role": "user", "content": "old message"}})
		saveSession(*st.history)
		oldID, oldPath := sessID(), cmdSessionPath()
		sessionStats = usage{prompt: 99, last: 88}
		systemPromptCache = "cached"
		cmdExec(st, "/clear")
		if len(*st.history) != 0 || sessionStats != (usage{}) || st.cfg.session == "old" || systemPromptCache != "" || sessID() != "" {
			t.Errorf("after /clear: history=%v stats=%+v session=%q prompt=%q id=%q", *st.history, sessionStats, st.cfg.session, systemPromptCache, sessID())
		}
		if _, err := os.Stat(oldPath); err != nil {
			t.Errorf("old session file gone: %v", err)
		}
		*st.history = append(*st.history, map[string]any{"role": "user", "content": "new message"})
		saveSession(*st.history)
		if sessID() == oldID {
			t.Error("new save reused the old session id")
		}
		if got := loadSession(); len(got) != 1 || got[0]["content"] != "new message" {
			t.Errorf("after old+new saves, newest history = %v", got)
		}
	})
	t.Run("name", func(t *testing.T) {
		st, _, e := cmdTestState(t, config{}, []map[string]any{{"role": "user", "content": "hi"}})
		cmdExec(st, "/name")
		cmdTestWait(t, e.err, "this session has no name; use /name <name>")
		cmdExec(st, "/name my session")
		cmdExec(st, "/name")
		cmdTestWait(t, e.err, "my session")
		if sessName() != "my session" {
			t.Errorf("sessName = %q", sessName())
		}
	})
	t.Run("resume", func(t *testing.T) {
		st, keys, e := cmdTestState(t, config{}, nil)
		cmdExec(st, "/resume")
		cmdTestWait(t, e.err, "no saved sessions for this directory")
		sessSave := func(h []map[string]any) string {
			sessNew()
			saveSession(h)
			return sessID()
		}
		id1 := sessSave([]map[string]any{{"role": "user", "content": "first task"}, {"role": "assistant", "content": "done"}})
		id2 := sessSave([]map[string]any{
			{"role": "user", "content": "second task"},
			{"role": "assistant", "content": "ok"},
			{"role": "user", "content": "more"},
		})
		*st.history = []map[string]any{{"role": "user", "content": "current"}}
		sessionStats = usage{prompt: 5}
		cmdTestSend(keys, "\x1b[B\r")
		cmdExec(st, "/resume")
		cmdTestWait(t, e.err, "resumed 2 messages")
		if len(*st.history) != 2 || sessID() != id1 || sessionStats != (usage{}) || id2 == id1 {
			t.Errorf("resume: history=%v id=%q want %q stats=%+v", *st.history, sessID(), id1, sessionStats)
		}
		if !cmdTestContains(t, e.out, "first task") || !cmdTestContains(t, e.out, "2 messages") {
			t.Errorf("resume picker output = %q", e.out.String())
		}
	})
	t.Run("fork", func(t *testing.T) {
		full := "first line\nsecond line"
		st, keys, e := cmdTestState(t, config{}, []map[string]any{
			{"role": "user", "content": full},
			{"role": "assistant", "content": "a1"},
			{"role": "user", "content": "newer"},
			{"role": "assistant", "content": "a2"},
		})
		cmdTestSend(keys, "\x1b[B\r")
		out := cmdExec(st, "/fork")
		if out.initial != full {
			t.Errorf("fork initial = %q, want %q", out.initial, full)
		}
		if len(*st.history) != 0 {
			t.Errorf("fork history = %v, want empty", *st.history)
		}
		if !cmdTestContains(t, e.out, "newer") || !cmdTestContains(t, e.out, "first line second line") {
			t.Errorf("fork picker = %q", e.out.String())
		}
		st2, _, e2 := cmdTestState(t, config{}, nil)
		cmdExec(st2, "/fork")
		cmdTestWait(t, e2.err, "no messages to fork")
	})
	t.Run("clone", func(t *testing.T) {
		st, _, e := cmdTestState(t, config{}, []map[string]any{{"role": "user", "content": "copy me"}})
		saveSession(*st.history)
		oldID, oldPath := sessID(), cmdSessionPath()
		cmdExec(st, "/clone")
		newID := sessID()
		cmdTestWait(t, e.err, newID)
		if newID == "" || newID == oldID {
			t.Errorf("clone id = %q, old %q", newID, oldID)
		}
		if _, err := os.Stat(oldPath); err != nil {
			t.Errorf("old session gone: %v", err)
		}
		if _, err := os.Stat(cmdSessionPath()); err != nil {
			t.Errorf("clone file missing: %v", err)
		}
	})
}

func TestCompactCopyExportReloadHotkeys(t *testing.T) {
	t.Run("compact instructions", func(t *testing.T) {
		var body string
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			body = string(b)
			mu.Unlock()
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"the summary\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n")
		}))
		defer srv.Close()
		st, _, e := cmdTestState(t, config{provider: "openai", baseURL: srv.URL, model: "m", effort: "off", key: "k"},
			[]map[string]any{{"role": "user", "content": "do it"}})
		cmdExec(st, "/compact keep the plan")
		cmdTestWait(t, e.err, "compacted 1 message")
		mu.Lock()
		gotBody := body
		mu.Unlock()
		if !strings.Contains(gotBody, "keep the plan") {
			t.Errorf("request body missing instructions: %q", gotBody)
		}
		if len(*st.history) != 1 || !strings.HasPrefix((*st.history)[0]["content"].(string), sessSummaryPrefix) {
			t.Errorf("history after compact = %v", *st.history)
		}
		blocked, _, e2 := cmdTestState(t, config{provider: "openai", baseURL: "http://127.0.0.1:1", model: "m", effort: "high"},
			[]map[string]any{{"role": "user", "content": "keep"}})
		cmdExec(blocked, "/compact")
		cmdTestWait(t, e2.err, "no API key")
		if len(*blocked.history) != 1 {
			t.Errorf("blocked compact changed history: %v", *blocked.history)
		}
	})
	t.Run("copy", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		st, _, e := cmdTestState(t, config{}, []map[string]any{{"role": "user", "content": "no answer"}})
		cmdExec(st, "/copy")
		cmdTestWait(t, e.err, "nothing to copy")
		*st.history = append(*st.history, map[string]any{"role": "assistant", "content": "answer text"})
		cmdExec(st, "/copy")
		cmdTestWait(t, e.err, "copied")
	})
	t.Run("export", func(t *testing.T) {
		st, _, e := cmdTestState(t, config{}, []map[string]any{{"role": "user", "content": "export me"}})
		saveSession(*st.history)
		cmdExec(st, "/export out.md")
		cmdTestWait(t, e.err, "out.md")
		if b, err := os.ReadFile("out.md"); err != nil || !strings.Contains(string(b), "export me") {
			t.Errorf("export out.md: %q %v", b, err)
		}
		cmdExec(st, "/export ~/home-export.md")
		want := filepath.Join(homeDir(), "home-export.md")
		cmdTestWait(t, e.err, want)
		if _, err := os.Stat(want); err != nil {
			t.Errorf("tilde export missing: %v", err)
		}
		cmdExec(st, "/export out.md")
		cmdTestWait(t, e.err, "already exists")
	})
	t.Run("reload", func(t *testing.T) {
		st, _, e := cmdTestState(t, config{provider: "opencode", model: "old", effort: "low", key: "oldkey", session: "keepme", baseURL: "http://old"}, nil)
		cmdTestConfig(t, "MINI_PROVIDER=openai\nMINI_MODEL=newmodel\nMINI_EFFORT=high\n[openai]\nkey=newkey\nurl=http://new\n")
		systemPromptCache = "cached"
		cmdExec(st, "/reload")
		cmdTestWait(t, e.err, "model: openai/newmodel · thinking: high")
		if st.cfg.provider != "openai" || st.cfg.model != "newmodel" || st.cfg.effort != "high" || st.cfg.key != "newkey" || st.cfg.session != "keepme" || systemPromptCache != "" {
			t.Errorf("reload cfg = %+v prompt = %q", st.cfg, systemPromptCache)
		}
	})
	t.Run("hotkeys help code reasoning quit", func(t *testing.T) {
		st, _, e := cmdTestState(t, config{provider: "opencode", model: "m", effort: "high"}, nil)
		cmdExec(st, "/hotkeys")
		for _, want := range []string{"Alt+Enter", "Backspace", "Ctrl-W", "Ctrl-U", "Ctrl-K", "Ctrl-A", "Ctrl-E", "Ctrl-L", "Ctrl-C", "Ctrl-D", "Tab", "Esc", "Alt-B/Alt-F", "Ctrl-Left/Ctrl-Right", "Home/End", "Up/Down"} {
			if !cmdTestContains(t, e.err, want) {
				t.Errorf("/hotkeys missing %q", want)
			}
		}
		e.err.Reset()
		cmdExec(st, "/help")
		for _, s := range cmdSpecs {
			if !cmdTestContains(t, e.err, s.name) || !cmdTestContains(t, e.err, s.note) {
				t.Errorf("/help missing %s / %s", s.name, s.note)
			}
		}
		cmdExec(st, "/code")
		cmdTestWait(t, e.err, "codemode on")
		if !codeMode {
			t.Error("codemode did not turn on")
		}
		cmdExec(st, "/reasoning")
		cmdTestWait(t, e.err, "reasoning on")
		if !showReasoning {
			t.Error("reasoning did not turn on")
		}
		if out := cmdExec(st, "/quit"); !out.quit {
			t.Error("/quit did not quit")
		}
		if out := cmdExec(st, "/exit"); !out.quit {
			t.Error("/exit did not quit")
		}
	})
	t.Run("session status and settings", func(t *testing.T) {
		st, keys, e := cmdTestState(t, config{provider: "opencode", model: "m", effort: "high", key: "k"},
			[]map[string]any{{"role": "user", "content": "hi"}})
		st.cfg.baseURL = "http://models"
		cmdTestConfig(t, "[opencode]\nurl=http://models\nkey=k\n")
		sessSetName("mysess", *st.history)
		cmdExec(st, "/status")
		want := []string{"provider: opencode", "thinking: high", "session id: ", "session name: mysess", "session file: " + cmdSessionPath()}
		for _, s := range want {
			if !cmdTestContains(t, e.err, s) {
				t.Errorf("/status missing %q in %q", s, e.err.String())
			}
		}
		cmdTestSend(keys, "codemode\rreasoning\rthinking\rlow\r\x1b")
		cmdExec(st, "/settings")
		cmdTestWait(t, e.err, "thinking: low")
		if !codeMode || !showReasoning || st.cfg.effort != "low" {
			t.Errorf("settings: code=%v reason=%v effort=%q", codeMode, showReasoning, st.cfg.effort)
		}
	})
}
