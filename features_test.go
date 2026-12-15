package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGrepAndGlobFallback(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package main\nfunc HelloWorld() {}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "sub", "b.go"), []byte("package sub\n// hello there\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "sub", "note.txt"), []byte("hello text\n"), 0o644)

	// Force pure-Go fallback by setting PATH to an empty directory and fake HOME.
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	out, err := toolGrep(context.Background(), map[string]any{
		"pattern":     "hello",
		"ignore_case": true,
		"glob":        "*.go",
	})
	if err != nil {
		t.Fatalf("toolGrep: %v", err)
	}
	if !strings.Contains(out, "a.go:2:") || !strings.Contains(out, "b.go:2:") {
		t.Errorf("unexpected grep output:\n%s", out)
	}
	if strings.Contains(out, "note.txt") {
		t.Errorf("glob filter *.go leaked note.txt:\n%s", out)
	}

	gout, err := toolGlob(context.Background(), map[string]any{
		"pattern": "**/*.go",
	})
	if err != nil {
		t.Fatalf("toolGlob: %v", err)
	}
	if !strings.Contains(gout, "a.go") || !strings.Contains(gout, filepath.Join("sub", "b.go")) {
		t.Errorf("unexpected glob output:\n%s", gout)
	}
	if strings.Contains(gout, "note.txt") {
		t.Errorf("glob **/*.go leaked note.txt:\n%s", gout)
	}
}

func TestGrepUsesBgrepBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mock script is unix-only")
	}
	binDir := t.TempDir()
	script := filepath.Join(binDir, "bgrep")
	err := os.WriteFile(script, []byte("#!/bin/sh\necho \"bgrep-hit:1:$*\"\n"), 0o755)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("HOME", t.TempDir())

	if kind, got := findSearchBin(); kind != "bgrep" || got != script {
		t.Fatalf("findSearchBin() = (%q, %q), want (\"bgrep\", %q)", kind, got, script)
	}
	out, err := toolGrep(context.Background(), map[string]any{"pattern": "needle"})
	if err != nil {
		t.Fatalf("toolGrep with bgrep: %v", err)
	}
	if !strings.Contains(out, "bgrep-hit:1:") || !strings.Contains(out, "needle") {
		t.Errorf("bgrep output = %q", out)
	}
}

func TestAtMentionsFileDirAndImage(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("line1\nline2\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, "pkg"), 0o755)
	os.WriteFile(filepath.Join(dir, "pkg", "x.go"), []byte("package pkg\n"), 0o644)
	// Minimal valid 1x1 PNG header bytes.
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	os.WriteFile(filepath.Join(dir, "shot.png"), pngBytes, 0o644)

	// Text-only mention returns plain string content.
	msg, attached := buildUserMessage("explain @hello.txt and @pkg")
	if len(attached) != 2 {
		t.Fatalf("attached = %v, want 2 items", attached)
	}
	text, ok := msg["content"].(string)
	if !ok {
		t.Fatalf("expected plain string content for text-only attachments, got %T", msg["content"])
	}
	if !strings.Contains(text, "line1") || !strings.Contains(text, "x.go") {
		t.Errorf("expanded content missing file/dir info:\n%s", text)
	}

	// Image mention returns multimodal content parts and translates cleanly for Codex Responses API.
	imsg, iattached := buildUserMessage("check @shot.png")
	if len(iattached) != 1 || iattached[0] != "shot.png" {
		t.Fatalf("iattached = %v", iattached)
	}
	parts, ok := imsg["content"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("expected 2 multimodal parts, got %T (%v)", imsg["content"], imsg["content"])
	}
	imgPart := parts[1].(map[string]any)
	wantURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	if imgPart["image_url"].(map[string]any)["url"] != wantURL {
		t.Errorf("image url mismatch")
	}

	// Verify session helpers handle multimodal user messages.
	if got := sessContent(imsg); !strings.Contains(got, "check @shot.png") {
		t.Errorf("sessContent(multimodal) = %q", got)
	}
	if !sessIsTypedUser(imsg) {
		t.Error("sessIsTypedUser(multimodal) = false, want true")
	}

	// Verify Codex Responses API translation includes input_image.
	_, input := responsesInput([]map[string]any{imsg})
	if len(input) != 1 {
		t.Fatalf("responsesInput len = %d", len(input))
	}
	rparts := input[0]["content"].([]map[string]any)
	if len(rparts) != 2 || rparts[1]["type"] != "input_image" || rparts[1]["image_url"] != wantURL {
		t.Errorf("responsesInput parts = %#v", rparts)
	}
}

func TestEditorAtPathCompletion(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	os.WriteFile(filepath.Join(dir, "alpha.go"), []byte("package main\n"), 0o644)

	buf := []rune("@alp")
	got, pos, cands := edComplete(buf, len(buf), edListDir)
	if string(got) != "@alpha.go" || pos != len(got) || len(cands) != 0 {
		t.Errorf("edComplete = (%q, %d, %v), want (%q, 9, nil)", string(got), pos, cands, "@alpha.go")
	}
}

func TestUndoRevertsWriteAndEdit(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	undoClear()
	defer undoClear()

	existing := filepath.Join(dir, "file.txt")
	created := filepath.Join(dir, "new.txt")
	os.WriteFile(existing, []byte("original\n"), 0o644)

	undoBeginTurn()
	if _, err := toolEdit(context.Background(), map[string]any{
		"path": existing, "old": "original", "new": "changed",
	}); err != nil {
		t.Fatalf("toolEdit: %v", err)
	}
	if _, err := toolWrite(context.Background(), map[string]any{
		"path": created, "content": "fresh\n",
	}); err != nil {
		t.Fatalf("toolWrite: %v", err)
	}
	// Second edit in same turn must preserve the original snapshot, not overwrite it.
	if _, err := toolEdit(context.Background(), map[string]any{
		"path": existing, "old": "changed", "new": "changed-twice",
	}); err != nil {
		t.Fatalf("second toolEdit: %v", err)
	}
	undoCommitTurn()

	restored, removed, err := undoPop()
	if err != nil {
		t.Fatalf("undoPop: %v", err)
	}
	if len(restored) != 1 || len(removed) != 1 {
		t.Fatalf("undoPop = (restored=%v, removed=%v), want 1 each", restored, removed)
	}
	data, err := os.ReadFile(existing)
	if err != nil || string(data) != "original\n" {
		t.Errorf("existing file = %q (err=%v), want original\\n", string(data), err)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Errorf("created file should have been removed by undo, err=%v", err)
	}
	if _, _, err := undoPop(); err == nil {
		t.Errorf("second undoPop expected nothing-to-undo error")
	}
}

func TestFooterLineContextMeter(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MINI_CONTEXT", "100000")
	settings = nil
	defer func() { settings = nil }()

	normal := footerLine(usage{prompt: 50000, completion: 1000, last: 50000}, 1, 2*time.Second, 120)
	if !strings.Contains(normal, "ctx 50%") || strings.Contains(normal, "near compact") {
		t.Errorf("normal footer = %q", normal)
	}
	high := footerLine(usage{prompt: 85000, completion: 1000, last: 85000}, 1, 2*time.Second, 120)
	if !strings.Contains(high, "ctx 85% (near compact)") {
		t.Errorf("high footer = %q", high)
	}
}

func TestPromptCacheControl(t *testing.T) {
	msgs := []map[string]any{
		{"role": "system", "content": "sys prompt"},
		{"role": "user", "content": "first"},
		{"role": "assistant", "content": "reply"},
		{"role": "user", "content": "second"},
	}

	// Non-Claude OpenCode model: untouched.
	plain := applyCacheControl(config{provider: "opencode", model: "deepseek-v4.1-flash"}, msgs)
	if _, ok := plain[0]["content"].(string); !ok {
		t.Errorf("opencode deepseek should keep plain string system content, got %T", plain[0]["content"])
	}

	// Claude model (or OpenRouter Claude/Gemini): adds ephemeral breakpoints without mutating original.
	cached := applyCacheControl(config{provider: "openrouter", model: "anthropic/claude-sonnet-4"}, msgs)
	sysParts, ok := cached[0]["content"].([]map[string]any)
	if !ok || len(sysParts) != 1 || sysParts[0]["cache_control"].(map[string]any)["type"] != "ephemeral" {
		t.Errorf("system cache_control missing: %#v", cached[0]["content"])
	}
	prevParts, ok := cached[2]["content"].([]map[string]any)
	if !ok || len(prevParts) != 1 || prevParts[0]["cache_control"].(map[string]any)["type"] != "ephemeral" {
		t.Errorf("prefix message cache_control missing: %#v", cached[2]["content"])
	}
	// Original slice must not be mutated.
	if _, ok := msgs[0]["content"].(string); !ok {
		t.Error("applyCacheControl mutated original messages")
	}
}

func TestCodexClientVersionAndVisibilityFilter(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MINI_CODEX_VERSION", "")
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"models":[
			{"slug":"codex-auto-review","display_name":"Codex Auto Review","visibility":"hide","supported_reasoning_levels":["high"]},
			{"slug":"gpt-6.3-astra","display_name":"GPT-6.3 Astra","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]}
		]}`)
	}))
	defer srv.Close()

	cfg := config{provider: "codex", baseURL: srv.URL, key: "tok"}
	models, err := listModels(context.Background(), cfg)
	if err != nil {
		t.Fatalf("listModels: %v", err)
	}
	if !strings.Contains(gotQuery, "client_version="+codexClientVersion) {
		t.Errorf("query = %q, want client_version=%s", gotQuery, codexClientVersion)
	}
	if len(models) != 1 || models[0].id != "gpt-6.3-astra" {
		t.Errorf("models = %#v, want only gpt-6.3-astra (hidden models filtered)", models)
	}
	if p, ok := provBuiltin("codex"); !ok || p.label != "ChatGPT Sub" {
		t.Errorf("codex label = %q, want ChatGPT Sub", p.label)
	}
}

func TestSubagentToolReadOnlyAndIsolation(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("42\n"), 0o644)

	var reqCount atomic.Int32
	var sawTools []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		n := reqCount.Add(1)
		if n == 1 {
			if ts, ok := body["tools"].([]any); ok {
				for _, item := range ts {
					fn := item.(map[string]any)["function"].(map[string]any)
					sawTools = append(sawTools, fn["name"].(string))
				}
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"path\\\":\\\"secret.txt\\\"}\"}}]}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"the answer is 42\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := config{provider: "opencode", baseURL: srv.URL, model: "m", effort: "off", key: "k"}
	ctx := context.WithValue(context.Background(), ctxKeyConfig, cfg)
	res, err := toolAgent(ctx, map[string]any{"prompt": "read secret.txt", "read_only": true})
	if err != nil {
		t.Fatalf("toolAgent: %v", err)
	}
	if res != "the answer is 42" {
		t.Errorf("res = %q, want %q", res, "the answer is 42")
	}
	for _, name := range sawTools {
		if name == "bash" || name == "write" || name == "edit" || name == "agent" {
			t.Errorf("read_only subagent was offered disallowed tool %q", name)
		}
	}

	// Verify nested subagent call is rejected.
	nestedCtx := context.WithValue(ctx, ctxKeySubagent, true)
	if _, err := toolAgent(nestedCtx, map[string]any{"prompt": "recurse"}); err == nil {
		t.Error("expected error for nested subagent call")
	}
}

// TestHelperMCPServer acts as a minimal stdio MCP server when invoked as a test subprocess.
func TestHelperMCPServer(t *testing.T) {
	if os.Getenv("MINI_TEST_MCP_SERVER") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || len(req.ID) == 0 {
			continue
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{
				"tools": []map[string]any{{
					"name":        "echo",
					"description": "echo back message",
					"inputSchema": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"msg": map[string]any{"type": "string"},
						},
						"required": []string{"msg"},
					},
				}},
			}
		case "tools/call":
			msg, _ := req.Params.Arguments["msg"].(string)
			result = map[string]any{
				"content": []map[string]any{{"type": "text", "text": "echo:" + msg}},
			}
		}
		resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		fmt.Println(string(resp))
	}
	os.Exit(0)
}

func TestMCPStdioClientEndToEnd(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("HOME", home)
	defer mcpCloseAll()

	// Write project .mini/mcp.json pointing back to this test binary as a stdio MCP server.
	if err := os.MkdirAll(filepath.Join(proj, ".mini"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgJSON, _ := json.Marshal(mcpFile{
		MCPServers: map[string]mcpServerCfg{
			"demo": {
				Command: os.Args[0],
				Args:    []string{"-test.run=^TestHelperMCPServer$"},
				Env:     map[string]string{"MINI_TEST_MCP_SERVER": "1"},
			},
		},
	})
	if err := os.WriteFile(filepath.Join(proj, ".mini", "mcp.json"), cfgJSON, 0o644); err != nil {
		t.Fatal(err)
	}

	// Untrusted project must NOT load .mini/mcp.json.
	mcpInit(context.Background(), proj, false)
	if len(mcpTools()) != 0 {
		t.Fatalf("untrusted project loaded MCP tools: %v", mcpTools())
	}

	// Trusted project starts the server, exposes mcp_demo_echo, and executes tools/call.
	mcpInit(context.Background(), proj, true)
	ts := mcpTools()
	if len(ts) != 1 || ts[0].name != "mcp_demo_echo" {
		t.Fatalf("mcpTools() = %#v, want [mcp_demo_echo]", ts)
	}
	if schema := mcpToolSchema("mcp_demo_echo"); schema == nil || schema["type"] != "object" {
		t.Errorf("mcpToolSchema = %#v", schema)
	}
	res := runCall(context.Background(), call{id: "1", name: "mcp_demo_echo", arguments: `{"msg":"hi"}`})
	if res != "echo:hi" {
		t.Errorf("mcp tool call result = %q, want echo:hi", res)
	}
	mcpCloseAll()
	if len(mcpTools()) != 0 {
		t.Error("mcpCloseAll did not clear tools")
	}
}
