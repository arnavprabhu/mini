package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAssistantMessage(t *testing.T) {
	msg := assistantMessage("hi", "why", "reasoning_content", nil)
	if msg["role"] != "assistant" || msg["content"] != "hi" || msg["reasoning_content"] != "why" {
		t.Errorf("msg = %v", msg)
	}
	if _, ok := msg["tool_calls"]; ok {
		t.Errorf("no calls must omit tool_calls: %v", msg)
	}
	msg = assistantMessage("", "", "reasoning", []call{{id: "c1", name: "bash", arguments: `{"command":"ls"}`}})
	if _, ok := msg["reasoning"]; ok {
		t.Errorf("empty reasoning must not be stored: %v", msg)
	}
	tcs, ok := msg["tool_calls"].([]map[string]any)
	if !ok || len(tcs) != 1 || tcs[0]["id"] != "c1" {
		t.Fatalf("tool_calls = %v", msg["tool_calls"])
	}
	fn := tcs[0]["function"].(map[string]any)
	if fn["name"] != "bash" || fn["arguments"] != `{"command":"ls"}` {
		t.Errorf("function = %v", fn)
	}
}

func TestPromptIntroLines(t *testing.T) {
	lines := strings.Split(promptIntro, "\n")
	for _, c := range []struct {
		after string
		line  string
	}{
		{
			"- Prefer edit over rewriting",
			"- Commands and relative paths start in the working directory. Do not cd into it, and use relative paths for files inside it.",
		},
		{
			"- Never run destructive commands",
			"- Instruction files (shown below, when there are any) are rules of this project. Follow every rule in them on every change, including rules about files to update alongside your change.",
		},
	} {
		found := 0
		for i, line := range lines {
			if !strings.HasPrefix(line, c.after) {
				continue
			}
			found++
			next := ""
			if i+1 < len(lines) {
				next = lines[i+1]
			}
			if next != c.line {
				t.Errorf("line after %q = %q, want %q", c.after, next, c.line)
			}
		}
		if found != 1 {
			t.Errorf("%d lines start with %q, want exactly one", found, c.after)
		}
	}
}

func TestSystemPromptCached(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)
	resetSystemPrompt()
	defer resetSystemPrompt()

	first := systemPrompt()
	if !strings.Contains(first, "Working directory: "+dir) {
		t.Fatalf("prompt misses the working directory: %q", first)
	}
	other := t.TempDir()
	t.Chdir(other)
	if got := systemPrompt(); got != first {
		t.Errorf("prompt was rebuilt without a reset:\n%q\n%q", first, got)
	}
	resetSystemPrompt()
	if got := systemPrompt(); !strings.Contains(got, "Working directory: "+other) {
		t.Errorf("prompt was not rebuilt after the reset: %q", got)
	}
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestInstructionPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	user := filepath.Join(home, ".config", "mini", "AGENTS.md")
	writeFile(t, user, "user")

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	mid := filepath.Join(root, "a")
	cwd := filepath.Join(mid, "b")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}
	rootAgents := filepath.Join(root, "AGENTS.md")
	midClaude := filepath.Join(mid, "CLAUDE.md")
	cwdAgents := filepath.Join(cwd, "AGENTS.md")
	writeFile(t, rootAgents, "root")
	writeFile(t, midClaude, "mid")
	writeFile(t, cwdAgents, "cwd")
	// AGENTS.md wins over CLAUDE.md in the same directory.
	writeFile(t, filepath.Join(mid, "AGENTS.md"), "mid agents")
	writeFile(t, filepath.Join(cwd, "CLAUDE.md"), "cwd claude")

	want := []string{user, rootAgents, filepath.Join(mid, "AGENTS.md"), cwdAgents}
	if got := instructionPaths(cwd); !slices.Equal(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
}

func TestInstructionPathsNoGit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	p := filepath.Join(dir, "CLAUDE.md")
	writeFile(t, p, "here")
	if got := instructionPaths(dir); !slices.Equal(got, []string{p}) {
		t.Errorf("got %v, want only the working directory's file", got)
	}
}

func TestSystemPromptInstructions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)
	p := filepath.Join(dir, "AGENTS.md")
	writeFile(t, p, strings.Repeat("x", 25000))
	resetSystemPrompt()
	defer resetSystemPrompt()

	got := systemPrompt()
	if !strings.Contains(got, "Instructions from "+p+":\n") {
		t.Errorf("missing instruction heading: %q", got)
	}
	if strings.Contains(got, strings.Repeat("x", 20001)) {
		t.Errorf("instruction file was not clipped to 20000 bytes")
	}
	if !strings.Contains(got, "…[5000 bytes clipped]…") {
		t.Errorf("missing the clip marker: %q", got)
	}
}

func TestSaveCut(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
	if got := saveCut("short", 10); got != "short" {
		t.Errorf("short text changed: %q", got)
	}
	long := strings.Repeat("0123456789", 10)
	got := saveCut(long, 20)
	if !strings.HasPrefix(got, long[:10]) || !strings.HasSuffix(got, long[90:]) {
		t.Errorf("head or tail missing: %q", got)
	}
	const marker = "…[80 bytes cut; full output in "
	i := strings.Index(got, marker)
	if i < 0 {
		t.Fatalf("marker missing: %q", got)
	}
	path := got[i+len(marker):]
	if j := strings.Index(path, "]…"); j >= 0 {
		path = path[:j]
	} else {
		t.Fatalf("marker not closed: %q", got)
	}
	if filepath.Dir(path) != os.TempDir() || !strings.HasPrefix(filepath.Base(path), "mini-") || !strings.HasSuffix(path, ".txt") {
		t.Errorf("unexpected file path %q, want it in %q", path, os.TempDir())
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != long {
		t.Errorf("saved file = %q, %v", data, err)
	}
}

func TestRunCall(t *testing.T) {
	needsBash(t)
	ctx := context.Background()
	if got := runCall(ctx, call{name: "nope", arguments: "{}"}); got != "error: unknown tool nope" {
		t.Errorf("unknown tool: %q", got)
	}
	if got := runCall(ctx, call{name: "bash", arguments: "not json"}); !strings.HasPrefix(got, "error: arguments are not valid JSON: ") {
		t.Errorf("bad JSON: %q", got)
	}
	if got := runCall(ctx, call{name: "bash", arguments: `{"cmd":"echo hi"}`}); !strings.HasPrefix(got, `error: unknown parameter "cmd"`) {
		t.Errorf("unknown parameter: %q", got)
	}
	if got := runCall(ctx, call{name: "bash", arguments: `{"command":"echo hi"}`}); got != "hi\n" {
		t.Errorf("bash: %q", got)
	}
	if got := runCall(ctx, call{name: "bash", arguments: `{"command":"true"}`}); got != "(no output)" {
		t.Errorf("empty result: %q", got)
	}
	if got := runCall(ctx, call{name: "bash", arguments: `{"command":"true","timeout":"1"}`}); got != "(no output)" {
		t.Errorf("timeout as digits: %q", got)
	}
}

func TestRunCallSavesCutOutput(t *testing.T) {
	needsBash(t)
	ctx := context.Background()
	script := `for i in {1..20000}; do echo line-$i; done`
	full, err := toolBash(ctx, map[string]any{"command": script})
	if err != nil || len(full) <= 30000 {
		t.Fatalf("full output: %d bytes, %v", len(full), err)
	}
	got := runCall(ctx, call{name: "bash", arguments: `{"command":"` + script + `"}`})
	const marker = "bytes cut; full output in "
	i := strings.Index(got, marker)
	if i < 0 {
		t.Fatalf("marker missing: %q", got)
	}
	rest := got[i+len(marker):]
	j := strings.Index(rest, "]…")
	if j < 0 {
		t.Fatalf("marker not closed: %q", got)
	}
	path := rest[:j]
	t.Logf("marker file: %s", path)
	data, err := os.ReadFile(path)
	if err != nil || string(data) != full {
		t.Errorf("saved file: %d bytes, %v; want %d bytes", len(data), err, len(full))
	}
	os.Remove(path)
}

func TestStepLimit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	settings = nil
	defer func() { settings = nil }()
	t.Setenv("MINI_STEPS", "")
	if got := stepLimit(); got != 200 {
		t.Errorf("default = %d, want 200", got)
	}
	t.Setenv("MINI_STEPS", "7")
	if got := stepLimit(); got != 7 {
		t.Errorf("from env = %d, want 7", got)
	}
	t.Setenv("MINI_STEPS", "nope")
	if got := stepLimit(); got != 200 {
		t.Errorf("invalid = %d, want 200", got)
	}
}

func TestGitBranchNoRepo(t *testing.T) {
	if got := gitBranch(t.TempDir()); got != "" {
		t.Errorf("branch of a non-repo = %q, want empty", got)
	}
}

func TestInterrupted(t *testing.T) {
	if got := interrupted(""); got != "[interrupted by the user]" {
		t.Errorf("empty: %q", got)
	}
	if got := interrupted("half an answer\n"); got != "half an answer\n[interrupted by the user]" {
		t.Errorf("text: %q", got)
	}
}

func TestRunCallInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := runCall(ctx, call{name: "bash", arguments: `{"command":"echo hi"}`}); got != "[interrupted by the user]" {
		t.Errorf("not started: %q", got)
	}

	// A tool that is running when the user interrupts keeps its output so far.
	started := make(chan struct{})
	fake := tool{name: "fakewait", params: []param{{name: "x", typ: "string", req: true}},
		fn: func(ctx context.Context, a map[string]any) (string, error) {
			close(started)
			<-ctx.Done()
			return "partial output", nil
		}}
	tools = append(tools, fake)
	defer func() { tools = tools[:len(tools)-1] }()
	ctx, cancel = context.WithCancel(context.Background())
	done := make(chan string, 1)
	go func() { done <- runCall(ctx, call{name: "fakewait", arguments: `{"x":"y"}`}) }()
	<-started
	cancel()
	if got := <-done; got != "partial output\n[interrupted by the user]" {
		t.Errorf("running tool: %q", got)
	}
}

func TestBashInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan string, 1)
	go func() {
		done <- runCall(ctx, call{name: "bash", arguments: `{"command":"echo started; sleep 5"}`})
	}()
	time.Sleep(200 * time.Millisecond)
	cancel()
	got := <-done
	if strings.Contains(got, "[exit -1]") {
		t.Errorf("cancelled command still reports an exit code: %q", got)
	}
	if !strings.HasSuffix(got, "[interrupted by the user]") {
		t.Errorf("missing the interrupt marker: %q", got)
	}
}

func TestToolMessages(t *testing.T) {
	calls := []call{{id: "a"}, {id: "b"}, {id: "c"}}
	got := toolMessages(calls, []string{"one", "", "three"})
	if len(got) != 3 {
		t.Fatalf("%d results for %d calls", len(got), len(calls))
	}
	for i, m := range got {
		if m["role"] != "tool" || m["tool_call_id"] != calls[i].id {
			t.Errorf("%d: %v", i, m)
		}
	}
	if got[0]["content"] != "one" || got[1]["content"] != "[interrupted by the user]" || got[2]["content"] != "three" {
		t.Errorf("contents: %v", got)
	}
}

func TestUsageAdd(t *testing.T) {
	var u usage
	u.add(usage{prompt: 10, completion: 2, cached: 3, cost: 0.5, last: 100})
	u.add(usage{prompt: 5, completion: 1})
	if u.prompt != 15 || u.completion != 3 || u.cached != 3 || u.cost != 0.5 || u.last != 100 {
		t.Errorf("u = %+v", u)
	}
	u.add(usage{last: 7})
	if u.last != 7 {
		t.Errorf("last = %d, want the newest context size", u.last)
	}
}

func TestContextLimit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	settings = nil
	defer func() { settings = nil }()
	t.Setenv("MINI_CONTEXT", "")
	if got := contextLimit(); got != 200000 {
		t.Errorf("default = %d, want 200000", got)
	}
	t.Setenv("MINI_CONTEXT", "1000")
	if got := contextLimit(); got != 1000 {
		t.Errorf("from env = %d, want 1000", got)
	}
	t.Setenv("MINI_CONTEXT", "nope")
	if got := contextLimit(); got != 200000 {
		t.Errorf("invalid = %d, want 200000", got)
	}
}

func TestCompact(t *testing.T) {
	var req map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req = nil
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("request body: %v", err)
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"did X; next Y\"}}]}\n\n"+
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":40,\"completion_tokens\":5}}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := config{baseURL: srv.URL, model: "m", effort: "low", key: "k"}
	history := []map[string]any{
		{"role": "user", "content": "do the thing"},
		{"role": "assistant", "content": "done"},
	}
	sessionStats.last = 123
	if err := compact(context.Background(), &history, cfg); err != nil {
		t.Fatal(err)
	}
	// The request is built like a normal one, so the provider cache still hits.
	msgs, _ := req["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("request has %d messages, want the system prompt, the history and the question", len(msgs))
	}
	if first, _ := msgs[0].(map[string]any); first["role"] != "system" || first["content"] == "" {
		t.Errorf("first request message = %v", msgs[0])
	}
	if msgs[1].(map[string]any)["content"] != "do the thing" || msgs[2].(map[string]any)["content"] != "done" {
		t.Errorf("history changed in the request: %v", msgs[1:3])
	}
	if last, _ := msgs[3].(map[string]any); last["content"] != summaryPrompt {
		t.Errorf("last request message = %v", msgs[3])
	}
	if _, ok := req["tools"]; !ok {
		t.Errorf("compaction request must offer the same tools")
	}
	if req["tool_choice"] != "none" {
		t.Errorf("tool_choice = %v, want none", req["tool_choice"])
	}
	if req["reasoning_effort"] != "low" {
		t.Errorf("reasoning_effort = %v, want low", req["reasoning_effort"])
	}
	if len(history) != 1 || history[0]["role"] != "user" {
		t.Fatalf("history = %v", history)
	}
	if want := "Summary of the conversation so far:\ndid X; next Y"; history[0]["content"] != want {
		t.Errorf("summary message = %q, want %q", history[0]["content"], want)
	}
	if sessionStats.last != 0 {
		t.Errorf("context size = %d, want it reset after compaction", sessionStats.last)
	}
}

func TestCompactFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadRequest)
	}))
	defer srv.Close()
	cfg := config{baseURL: srv.URL, model: "m", effort: "none", key: "k"}
	history := []map[string]any{{"role": "user", "content": "hi"}}
	if err := compact(context.Background(), &history, cfg); err == nil {
		t.Fatal("expected an error")
	}
	if len(history) != 1 || history[0]["content"] != "hi" {
		t.Errorf("history changed on failure: %v", history)
	}
}

func TestCompactEmpty(t *testing.T) {
	var history []map[string]any
	// An empty history makes no request: an empty base URL would fail.
	if err := compact(context.Background(), &history, config{}); err != nil {
		t.Errorf("empty history: %v", err)
	}
	if len(history) != 0 {
		t.Errorf("history = %v, want it still empty", history)
	}
}

func TestCompactedLine(t *testing.T) {
	for _, c := range []struct {
		n    int
		want string
	}{
		{1, "compacted 1 message"},
		{2, "compacted 2 messages"},
		{17, "compacted 17 messages"},
	} {
		if got := compactedLine(c.n); got != c.want {
			t.Errorf("compactedLine(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

func TestCompactCancelled(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer srv.Close()
	defer close(release)
	cfg := config{baseURL: srv.URL, model: "m", effort: "none", key: "k"}
	history := []map[string]any{{"role": "user", "content": "hi"}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- compact(ctx, &history, cfg) }()
	time.Sleep(100 * time.Millisecond) // let the request start
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("compact did not stop after the cancel")
	}
	if len(history) != 1 || history[0]["content"] != "hi" {
		t.Errorf("history changed on cancellation: %v", history)
	}
}
