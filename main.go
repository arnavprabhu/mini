package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

type param struct {
	name, typ, desc string // typ is "string", "integer" or "boolean"
	req             bool
}

type tool struct {
	name, desc string
	params     []param // order matters: it is the positional order on the command line
	fn         func(ctx context.Context, a map[string]any) (string, error)
}

type call struct {
	id, name, arguments string
}

type usage struct {
	prompt, completion int
	cost               float64
}

type config struct {
	baseURL, model, key, session string
}

func str(a map[string]any, k string) string {
	s, _ := a[k].(string)
	return s
}

func num(a map[string]any, k string, def int) int {
	if f, ok := a[k].(float64); ok {
		return int(f)
	}
	return def
}

func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	half := max / 2
	return s[:half] + fmt.Sprintf("\n…[%d bytes clipped]…\n", len(s)-max) + s[len(s)-half:]
}

// short returns the first n runes of s followed by "…" if s has more than n runes.
func short(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// stdinNotTerminal reports whether os.Stdin.Stat() succeeded and stdin is a pipe or a file.
func stdinNotTerminal() bool {
	st, err := os.Stdin.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice == 0
}

// endedNL records whether the last thing printed (stdout or stderr) ended with a newline.
var endedNL = true

// needNL prints a single newline if the last output did not end with one. Never a blank line.
func needNL() {
	if !endedNL {
		fmt.Fprint(os.Stderr, "\n")
		endedNL = true
	}
}

// shell runs a bash script in its own process group, killing the whole group on timeout.
func shell(ctx context.Context, script string, seconds int) (string, error) {
	if seconds <= 0 {
		seconds = 120
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	if exe, err := os.Executable(); err == nil {
		cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(exe)+":"+os.Getenv("PATH"))
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return string(out) + fmt.Sprintf("\n[timed out after %ds]", seconds), nil
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out) + fmt.Sprintf("\n[exit %d]", ee.ExitCode()), nil
		}
		return "", err // only a failure to start the process is a Go error
	}
	return string(out), nil
}

func toolBash(ctx context.Context, a map[string]any) (string, error) {
	return shell(ctx, str(a, "cmd"), num(a, "timeout", 120))
}

func toolCode(ctx context.Context, a map[string]any) (string, error) {
	return shell(ctx, str(a, "script"), num(a, "timeout", 120))
}

func toolRead(ctx context.Context, a map[string]any) (string, error) {
	data, err := os.ReadFile(str(a, "path"))
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(data), "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	start, limit := num(a, "offset", 1), num(a, "limit", 2000)
	if start < 1 {
		start = 1
	}
	if limit < 1 {
		limit = 1
	}
	end := min(start-1+limit, len(lines))
	var b strings.Builder
	for i := start - 1; i < end; i++ {
		fmt.Fprintf(&b, "%6d\t%s\n", i+1, lines[i])
	}
	if end < len(lines) {
		fmt.Fprintf(&b, "[%d more lines]", len(lines)-end)
	}
	return b.String(), nil
}

func toolWrite(ctx context.Context, a map[string]any) (string, error) {
	path, content := str(a, "path"), str(a, "content")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %d bytes to %s", len(content), path), nil
}

func toolEdit(ctx context.Context, a map[string]any) (string, error) {
	path, old, newS := str(a, "path"), str(a, "old"), str(a, "new")
	all, _ := a["all"].(bool)
	if old == "" {
		return "", errors.New("old text is empty")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := string(data)
	n := strings.Count(s, old)
	if n == 0 {
		return "", fmt.Errorf("old text not found in %s", path)
	}
	if n > 1 && !all {
		return "", fmt.Errorf("old text matches %d times in %s; add more context or set all", n, path)
	}
	if all {
		s = strings.ReplaceAll(s, old, newS)
	} else {
		s = strings.Replace(s, old, newS, 1)
	}
	if err := os.WriteFile(path, []byte(s), 0644); err != nil {
		return "", err
	}
	return fmt.Sprintf("edited %s (%d replacement(s))", path, n), nil
}

var (
	htmlDropRe   = regexp.MustCompile(`(?is)<script.*?</script>|<style.*?</style>|<head.*?</head>|<noscript.*?</noscript>|<svg.*?</svg>|<!--.*?-->`)
	htmlBlockRe  = regexp.MustCompile(`(?i)</?(?:p|div|br|li|tr|h[1-6]|pre|table|ul|ol|section|article)(?:\s[^>]*)?/?>`)
	htmlTagRe    = regexp.MustCompile(`(?s)<[^>]+>`)
	htmlSpaceRe  = regexp.MustCompile(`[ \t]+`)
	htmlNLOverRe = regexp.MustCompile(`\n{3,}`)
	searchRe     = regexp.MustCompile(`(?s)class="result__a"[^>]*href="([^"]*)"[^>]*>(.*?)</a>.*?class="result__snippet"[^>]*>(.*?)</a>`)
	htmlTitleRe  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

// html2text converts an HTML page to readable plain text, keeping the page title first.
func html2text(s string) string {
	title := ""
	if m := htmlTitleRe.FindStringSubmatch(s); m != nil {
		title = plainText(m[1])
	}
	s = htmlDropRe.ReplaceAllString(s, "")
	s = htmlBlockRe.ReplaceAllString(s, "\n")
	s = htmlTagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = htmlSpaceRe.ReplaceAllString(s, " ")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	s = htmlNLOverRe.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
	s = strings.TrimSpace(s)
	if title != "" {
		s = title + "\n\n" + s
	}
	return s
}

// searchURL turns a duckduckgo redirect href into the real URL.
func searchURL(href string) string {
	u := html.UnescapeString(href)
	if !strings.Contains(u, "uddg=") {
		return u
	}
	if p, err := url.Parse("https:" + u); err == nil {
		return p.Query().Get("uddg")
	}
	return u
}

func plainText(s string) string {
	return strings.TrimSpace(html.UnescapeString(htmlTagRe.ReplaceAllString(s, "")))
}

// parseSearch formats the results of a duckduckgo HTML search page.
func parseSearch(htmlText string) string {
	m := searchRe.FindAllStringSubmatch(htmlText, 8)
	var b strings.Builder
	for i, g := range m {
		fmt.Fprintf(&b, "%d. %s\n   %s\n   %s\n", i+1, plainText(g[2]), searchURL(g[1]), plainText(g[3]))
	}
	return b.String()
}

// httpGet fetches u with a timeout and a byte limit, prefixing https:// when u has no scheme.
func httpGet(ctx context.Context, u string, timeout time.Duration, limit int64) (int, string, string, error) {
	if !strings.Contains(u, "://") {
		u = "https://" + u
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return 0, "", "", err
	}
	r.Header.Set("User-Agent", "mini/0.1")
	resp, err := apiClient.Do(r)
	if err != nil {
		return 0, "", "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return resp.StatusCode, "", "", err
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(b), nil
}

func toolSearch(ctx context.Context, a map[string]any) (string, error) {
	u := "https://html.duckduckgo.com/html/?q=" + url.QueryEscape(str(a, "query"))
	status, _, body, err := httpGet(ctx, u, 20*time.Second, 1<<20)
	if err != nil {
		return "", err
	}
	res := ""
	if status >= 200 && status < 400 {
		res = parseSearch(body)
	}
	if res == "" {
		return fmt.Sprintf("no results (HTTP %d)", status), nil
	}
	return res, nil
}

func toolFetch(ctx context.Context, a map[string]any) (string, error) {
	status, ctype, body, err := httpGet(ctx, str(a, "url"), 30*time.Second, 2<<20)
	if err != nil {
		return "", err
	}
	if status >= 400 {
		return "", fmt.Errorf("HTTP %d", status)
	}
	if strings.Contains(ctype, "html") {
		return html2text(body), nil
	}
	return body, nil
}

var tools = []tool{
	{"bash", "Run a bash command and return its output", []param{
		{"cmd", "string", "bash script to run", true},
		{"timeout", "integer", "timeout in seconds (default 120)", false},
	}, toolBash},
	{"read", "Read lines of a file", []param{
		{"path", "string", "file to read", true},
		{"offset", "integer", "first line, 1-based (default 1)", false},
		{"limit", "integer", "max lines (default 2000)", false},
	}, toolRead},
	{"write", "Write content to a file, creating parent directories", []param{
		{"path", "string", "file to write", true},
		{"content", "string", "file content", true},
	}, toolWrite},
	{"edit", "Exact string replacement in a file", []param{
		{"path", "string", "file to edit", true},
		{"old", "string", "text to find", true},
		{"new", "string", "replacement text", true},
		{"all", "boolean", "replace every occurrence", false},
	}, toolEdit},
	{"search", "Search the web", []param{
		{"query", "string", "search query", true},
	}, toolSearch},
	{"fetch", "Fetch a URL as readable text", []param{
		{"url", "string", "url to fetch", true},
	}, toolFetch},
	{"code", "Run a bash script; every mini tool is available as a command", []param{
		{"script", "string", "bash script to run", true},
		{"timeout", "integer", "timeout in seconds (default 120)", false},
	}, toolCode},
}

// codeMode is on with -code or MINI_CODE=1; the model is then offered only the code tool.
var codeMode bool

// offered returns the tools offered to the model in the current mode.
func offered() []tool {
	var out []tool
	for _, t := range tools {
		if (t.name == "code") == codeMode {
			out = append(out, t)
		}
	}
	return out
}

func findTool(name string) *tool {
	for i := range tools {
		if tools[i].name == name {
			return &tools[i]
		}
	}
	return nil
}

// parseStream consumes server-sent events, calling onText/onReason as they arrive.
func parseStream(r io.Reader, onText, onReason func(string)) (string, []call, usage, error) {
	var text string
	var tcs []call
	var u usage
	br := bufio.NewReader(r)
	for {
		line, rerr := br.ReadString('\n')
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return text, nil, u, rerr // read error: the stream is not complete
		}
		if !strings.HasPrefix(line, "data:") {
			if rerr != nil {
				break
			}
			continue
		}
		payload := strings.TrimSpace(line[5:])
		if payload == "[DONE]" {
			break
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content          string
					Reasoning        *string `json:"reasoning"`
					ReasoningContent *string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int
						ID       string
						Function struct {
							Name      string
							Arguments string
						}
					} `json:"tool_calls"`
				}
			}
			Usage *struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
				Cost             *float64
			}
			Error *struct {
				Message string
			}
		}
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			return text, nil, u, err
		}
		if ev.Error != nil {
			return text, nil, u, errors.New(ev.Error.Message)
		}
		if ev.Usage != nil {
			u.prompt, u.completion = ev.Usage.PromptTokens, ev.Usage.CompletionTokens
			if ev.Usage.Cost != nil {
				u.cost = *ev.Usage.Cost
			}
		}
		for _, ch := range ev.Choices {
			if ch.Delta.Content != "" {
				text += ch.Delta.Content
				onText(ch.Delta.Content)
			}
			for _, rc := range []*string{ch.Delta.Reasoning, ch.Delta.ReasoningContent} {
				if rc != nil && *rc != "" {
					onReason(*rc)
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				for len(tcs) <= tc.Index {
					tcs = append(tcs, call{})
				}
				c := &tcs[tc.Index]
				if tc.ID != "" {
					c.id = tc.ID
				}
				if tc.Function.Name != "" {
					c.name = tc.Function.Name
				}
				c.arguments += tc.Function.Arguments
			}
		}
		if rerr != nil {
			break
		}
	}
	return text, tcs, u, nil
}

// apiClient is shared so connections stay alive; no timeout, cancellation comes from the context.
var apiClient = &http.Client{}

func streamChat(ctx context.Context, cfg config, history []map[string]any, onText, onReason func(string)) (string, []call, usage, error) {
	msgs := append([]map[string]any{{"role": "system", "content": systemPrompt()}}, history...)
	var schemas []map[string]any
	for _, t := range offered() {
		props := map[string]any{}
		var req []string
		for _, p := range t.params {
			props[p.name] = map[string]any{"type": p.typ, "description": p.desc}
			if p.req {
				req = append(req, p.name)
			}
		}
		schemas = append(schemas, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t.name,
				"description": t.desc,
				"parameters": map[string]any{
					"type":       "object",
					"properties": props,
					"required":   req,
				},
			},
		})
	}
	body := map[string]any{
		"model":    cfg.model,
		"messages": msgs,
		"tools":    schemas,
		"stream":   true,
		"stream_options": map[string]any{
			"include_usage": true,
		},
	}
	if e := os.Getenv("MINI_EFFORT"); e != "" {
		body["reasoning_effort"] = e
	}
	b, err := json.Marshal(body)
	if err != nil {
		return "", nil, usage{}, err
	}
	var lastErr error
	for attempt := 0; ; attempt++ {
		r, err := http.NewRequestWithContext(ctx, "POST", cfg.baseURL+"/chat/completions", bytes.NewReader(b))
		if err != nil {
			return "", nil, usage{}, err
		}
		r.Header.Set("Authorization", "Bearer "+cfg.key)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("User-Agent", "mini/0.1")
		r.Header.Set("X-Title", "mini")
		r.Header.Set("x-opencode-session", cfg.session)
		resp, err := apiClient.Do(r)
		if err != nil {
			lastErr = err // network error before any chunk: retry
		} else if resp.StatusCode != 200 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, clip(string(b), 500))
			if resp.StatusCode != 429 && resp.StatusCode < 500 {
				return "", nil, usage{}, lastErr
			}
		} else {
			text, calls, u, err := parseStream(resp.Body, onText, onReason)
			resp.Body.Close()
			return text, calls, u, err
		}
		if attempt >= 3 {
			break
		}
		d := time.Duration(1<<uint(attempt)) * time.Second // 1s, 2s, 4s
		select {
		case <-ctx.Done():
			return "", nil, usage{}, ctx.Err()
		case <-time.After(d):
		}
	}
	return "", nil, usage{}, lastErr
}

// runToolCLI maps positional args onto params and runs one tool.
func runToolCLI(ctx context.Context, t tool, args []string) (string, error) {
	a := map[string]any{}
	stdinUsed := false
	for i, p := range t.params {
		var v string
		switch {
		case i < len(args) && i == len(t.params)-1 && len(args) > len(t.params):
			v = strings.Join(args[i:], " ") // extras join the last param
		case i < len(args):
			v = args[i]
		case !p.req:
			continue
		case !stdinUsed && stdinNotTerminal():
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				return "", err
			}
			v = string(b)
			stdinUsed = true
		default:
			fmt.Fprintf(os.Stderr, "usage: mini %s <param> [param]...\n", t.name)
			os.Exit(2)
		}
		switch p.typ {
		case "integer":
			n, err := strconv.Atoi(v)
			if err != nil {
				return "", fmt.Errorf("param %s: not an integer", p.name)
			}
			a[p.name] = float64(n)
		case "boolean":
			n, err := strconv.ParseBool(v)
			if err != nil {
				return "", fmt.Errorf("param %s: not a boolean", p.name)
			}
			a[p.name] = n
		default:
			a[p.name] = v
		}
	}
	return t.fn(ctx, a)
}

func loadConfig() (config, error) {
	cfg := config{
		baseURL: envOr("MINI_BASE_URL", "https://openrouter.ai/api/v1"),
		model:   envOr("MINI_MODEL", "deepseek/deepseek-v4.1-flash-1017"),
		session: fmt.Sprintf("%016x", rand.Int63()),
	}
	if cfg.key = os.Getenv("MINI_API_KEY"); cfg.key == "" {
		k, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".config", "mini", "key"))
		if err != nil {
			return cfg, err
		}
		cfg.key = strings.TrimSpace(string(k))
	}
	return cfg, nil
}

// codemodeSection lists the tools available inside code scripts, generated from the tool table.
func codemodeSection() string {
	var b strings.Builder
	b.WriteString("Codemode: you have one tool, `code`, which runs a bash script. Do as much as possible per script:\n" +
		"chain steps, loop, filter output, and print only what you need. These commands are available inside scripts:\n")
	for _, t := range tools {
		if t.name == "bash" || t.name == "code" {
			continue
		}
		var parts []string
		for _, p := range t.params {
			if p.req {
				parts = append(parts, "<"+p.name+">")
			} else {
				parts = append(parts, "["+p.name+"]")
			}
		}
		note := ""
		if t.name == "write" {
			note = "   (content can come from stdin: cat <<'EOF' | mini write <path>)"
		}
		fmt.Fprintf(&b, "  mini %s %s — %s%s\n", t.name, strings.Join(parts, " "), t.desc, note)
	}
	b.WriteString("plus every normal Unix command.\n")
	return b.String()
}

func systemPrompt() string {
	cwd, _ := os.Getwd()
	var b strings.Builder
	b.WriteString("You are mini, a coding agent working in the user's terminal. Be concise. " +
		"Use the tools to inspect and change files rather than guessing; prefer edit over rewriting whole files; " +
		"verify your work by running it.\n")
	fmt.Fprintf(&b, "Working directory: %s\nOS: %s\nDate: %s\n", cwd, runtime.GOOS, time.Now().Format("2006-01-02"))
	if data, err := os.ReadFile("AGENTS.md"); err == nil {
		fmt.Fprintf(&b, "Project instructions (AGENTS.md):\n%s\n", clip(string(data), 20000))
	}
	if codeMode {
		b.WriteString(codemodeSection())
	}
	return b.String()
}

// showCallLine prints the one-line tool call header on stderr.
func showCallLine(c call) {
	t := findTool(c.name)
	parts := []string{c.arguments}
	if t != nil {
		var args map[string]any
		if json.Unmarshal([]byte(c.arguments), &args) == nil {
			parts = nil
			for _, p := range t.params {
				if v, ok := args[p.name]; ok {
					parts = append(parts, fmt.Sprint(v))
				}
			}
		}
	}
	needNL()
	fmt.Fprintf(os.Stderr, "\x1b[36m● %s\x1b[0m %s\n", c.name,
		short(strings.ReplaceAll(strings.Join(parts, " "), "\n", "⏎"), 100))
	endedNL = true
}

// showCallResult prints the first lines of a tool result, dim, on stderr.
func showCallResult(res string) {
	lines := strings.Split(strings.TrimRight(res, "\n"), "\n")
	for i, l := range lines {
		if i == 3 {
			fmt.Fprintf(os.Stderr, "\x1b[2m… (%d more lines)\x1b[0m\n", len(lines)-3)
			break
		}
		fmt.Fprintf(os.Stderr, "\x1b[2m%s\x1b[0m\n", short(l, 120))
	}
	endedNL = true
}

// runCall runs one tool call and returns its clipped result.
func runCall(ctx context.Context, c call) string {
	t := findTool(c.name)
	args := map[string]any{}
	var aerr error
	if t != nil {
		aerr = json.Unmarshal([]byte(c.arguments), &args)
	}
	switch {
	case t == nil:
		return "error: unknown tool " + c.name
	case aerr != nil:
		return "error: invalid arguments: " + aerr.Error()
	case ctx.Err() != nil:
		return "interrupted"
	default:
		res, err := t.fn(ctx, args)
		if err != nil {
			return "error: " + err.Error()
		}
		return clip(res, 30000)
	}
}

// readOnlyBatch reports whether every call is a read-only tool, safe to run concurrently.
func readOnlyBatch(calls []call) bool {
	if len(calls) == 0 {
		return false
	}
	for _, c := range calls {
		if c.name != "read" && c.name != "search" && c.name != "fetch" {
			return false
		}
	}
	return true
}

func run(ctx context.Context, history *[]map[string]any, cfg config) error {
	var tot usage
	start := time.Now()
	defer func() {
		needNL()
		fmt.Fprintf(os.Stderr, "\x1b[2m[%d in · %d out · $%.4f · %.1fs]\x1b[0m\n",
			tot.prompt, tot.completion, tot.cost, time.Since(start).Seconds())
		endedNL = true
	}()
	reasoning := false
	for step := 0; step < 50; step++ {
		text, calls, u, err := streamChat(ctx, cfg, *history,
			func(s string) {
				if reasoning {
					fmt.Fprint(os.Stderr, "\x1b[0m")
					reasoning = false
					endedNL = false
					needNL()
				}
				fmt.Print(s)
				endedNL = strings.HasSuffix(s, "\n")
			},
			func(s string) {
				if !reasoning {
					needNL()
					fmt.Fprint(os.Stderr, "\x1b[2m")
					reasoning = true
				}
				fmt.Fprint(os.Stderr, s)
				endedNL = strings.HasSuffix(s, "\n")
			})
		if reasoning {
			fmt.Fprint(os.Stderr, "\x1b[0m")
			reasoning = false
			endedNL = false
		}
		tot.prompt += u.prompt
		tot.completion += u.completion
		tot.cost += u.cost
		if err != nil {
			return err // nothing appended for a failed or cancelled stream
		}
		msg := map[string]any{"role": "assistant", "content": text}
		if len(calls) > 0 {
			var tcs []map[string]any
			for _, c := range calls {
				tcs = append(tcs, map[string]any{
					"id":   c.id,
					"type": "function",
					"function": map[string]any{
						"name":      c.name,
						"arguments": c.arguments,
					},
				})
			}
			msg["tool_calls"] = tcs
		}
		*history = append(*history, msg)
		if len(calls) == 0 {
			if text != "" && !strings.HasSuffix(text, "\n") {
				fmt.Print("\n")
				endedNL = true
			}
			return nil
		}
		results := make([]string, len(calls))
		if readOnlyBatch(calls) {
			var wg sync.WaitGroup
			for i := range calls {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					results[i] = runCall(ctx, calls[i])
				}(i)
			}
			wg.Wait()
			for i := range calls {
				showCallLine(calls[i])
				showCallResult(results[i])
			}
		} else {
			for i, c := range calls {
				showCallLine(c)
				results[i] = runCall(ctx, c)
				showCallResult(results[i])
			}
		}
		for i, c := range calls {
			*history = append(*history, map[string]any{
				"role":         "tool",
				"tool_call_id": c.id,
				"content":      results[i],
			})
		}
	}
	return errors.New("step limit (50) reached")
}

// layout computes the cursor and end row/col of prompt (2 columns) + buf.
// Every rune counts as one column; a rune reaching the last column wraps to the next row.
func layout(buf []rune, pos, width int) (curRow, curCol, endRow, endCol int) {
	row, col := 0, 2 // the prompt counts as 2 columns
	for i, r := range buf {
		if i == pos {
			curRow, curCol = row, col
		}
		if r == '\n' {
			row++
			col = 0
		} else {
			col++
			if col == width {
				row++
				col = 0
			}
		}
	}
	endRow, endCol = row, col
	if pos == len(buf) {
		curRow, curCol = endRow, endCol
	}
	return
}

// nextByte waits up to 50 ms for the next byte from keys.
func nextByte(keys <-chan byte) (byte, bool) {
	select {
	case b, ok := <-keys:
		if !ok {
			return 0, false // channel closed
		}
		return b, true
	case <-time.After(50 * time.Millisecond):
		return 0, false
	}
}

// readLine is the interactive line editor. It returns the submitted line;
// ok is false when the user quit (Ctrl-D or Ctrl-C on an empty line).
func readLine(keys <-chan byte, out io.Writer, prompt string, history []string, width int) (string, bool) {
	var buf []rune
	pos := 0
	hidx := len(history)
	prevRow := 0
	redraw := func() {
		var b strings.Builder
		if prevRow > 0 {
			fmt.Fprintf(&b, "\x1b[%dA", prevRow)
		}
		b.WriteString("\r\x1b[J\x1b[1m" + prompt + "\x1b[0m" + string(buf))
		curRow, curCol, endRow, endCol := layout(buf, pos, width)
		if endCol == 0 && len(buf) > 0 && buf[len(buf)-1] != '\n' {
			b.WriteString("\n") // force the pending wrap
		}
		if endRow > curRow {
			fmt.Fprintf(&b, "\x1b[%dA", endRow-curRow)
		}
		b.WriteString("\r")
		if curCol > 0 {
			fmt.Fprintf(&b, "\x1b[%dC", curCol)
		}
		out.Write([]byte(b.String()))
		prevRow = curRow
	}
	redraw()
	for {
		b, ok := <-keys
		if !ok {
			return "", false // stdin closed
		}
		switch {
		case b == '\r' || b == '\n':
			curRow, _, endRow, endCol := layout(buf, pos, width)
			if endRow > curRow {
				fmt.Fprintf(out, "\x1b[%dB", endRow-curRow)
			}
			fmt.Fprint(out, "\r")
			if endCol > 0 {
				fmt.Fprintf(out, "\x1b[%dC", endCol)
			}
			fmt.Fprint(out, "\n")
			return string(buf), true
		case b == 0x7f || b == 0x08:
			if pos > 0 {
				buf = append(buf[:pos-1], buf[pos:]...)
				pos--
			}
		case b == 0x15 || (b == 0x03 && len(buf) > 0): // Ctrl-U, or Ctrl-C on a non-empty line
			buf, pos = buf[:0], 0
		case b == 0x03 || (b == 0x04 && len(buf) == 0): // Ctrl-C or Ctrl-D on an empty line: quit
			return "", false
		case b == 0x17: // Ctrl-W: delete the word before the cursor
			i := pos
			for i > 0 && buf[i-1] == ' ' {
				i--
			}
			for i > 0 && buf[i-1] != ' ' {
				i--
			}
			buf = append(buf[:i], buf[pos:]...)
			pos = i
		case b == 0x01: // Ctrl-A: cursor to the start of the line
			pos = 0
		case b == 0x05: // Ctrl-E: cursor to the end of the line
			pos = len(buf)
		case b == 0x1b:
			b2, ok := nextByte(keys)
			if !ok {
				continue // lone Esc: ignore
			}
			switch b2 {
			case '\r', '\n': // Alt+Enter: insert a newline
				buf = append(buf[:pos], append([]rune{'\n'}, buf[pos:]...)...)
				pos++
			case '[':
				var seq []byte
				for {
					c, ok := nextByte(keys)
					if !ok {
						break
					}
					seq = append(seq, c)
					if c >= 0x40 && c <= 0x7e {
						break
					}
				}
				switch string(seq) {
				case "D":
					if pos > 0 {
						pos--
					}
				case "C":
					if pos < len(buf) {
						pos++
					}
				case "A": // history up
					if hidx > 0 {
						hidx--
						buf, pos = []rune(history[hidx]), 0
						pos = len(buf)
					}
				case "B": // history down
					if hidx < len(history) {
						hidx++
						if hidx == len(history) {
							buf = buf[:0]
						} else {
							buf = []rune(history[hidx])
						}
						pos = len(buf)
					}
				case "H":
					pos = 0
				case "F":
					pos = len(buf)
				case "3~": // delete the rune under the cursor
					if pos < len(buf) {
						buf = append(buf[:pos], buf[pos+1:]...)
					}
				case "200~": // bracketed paste: blocking reads, no timeout
					var paste []byte
					for {
						c, ok := <-keys
						if !ok {
							return "", false // stdin closed mid-paste
						}
						paste = append(paste, c)
						if bytes.HasSuffix(paste, []byte("\x1b[201~")) {
							break
						}
					}
					text := strings.TrimSuffix(string(paste), "\x1b[201~")
					text = strings.ReplaceAll(text, "\r\n", "\n")
					text = strings.ReplaceAll(text, "\r", "\n")
					if pr := []rune(text); len(pr) > 0 {
						buf = append(buf[:pos], append(pr, buf[pos:]...)...)
						pos += len(pr)
					}
				}
			}
		default:
			if b < 0x20 {
				continue // other control bytes: ignore
			}
			seq := []byte{b} // part of a UTF-8 rune: collect until complete
			for !utf8.FullRune(seq) {
				c, ok := nextByte(keys)
				if !ok {
					break
				}
				seq = append(seq, c)
			}
			r, _ := utf8.DecodeRune(seq)
			buf = append(buf[:pos], append([]rune{r}, buf[pos:]...)...)
			pos++
		}
		redraw()
	}
}

// savedStty holds the terminal state printed by "stty -g", for restore().
var savedStty string

// sttyOut runs stty with the arguments, attached to the real stdin.
func sttyOut(args ...string) (string, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// terminalSetup saves the terminal state, switches to raw-ish input and enables bracketed paste.
func terminalSetup() error {
	saved, err := sttyOut("-g")
	if err != nil {
		return err
	}
	savedStty = saved
	if _, err := sttyOut("-icanon", "-echo", "-isig", "-icrnl"); err != nil {
		return err
	}
	fmt.Print("\x1b[?2004h")
	return nil
}

// restore puts the terminal back the way terminalSetup found it. Call before every exit.
func restore() {
	fmt.Print("\x1b[?2004l")
	if savedStty != "" {
		cmd := exec.Command("stty", savedStty)
		cmd.Stdin = os.Stdin
		cmd.Run()
	}
}

// termWidth is the current terminal width in columns, 80 when unknown.
func termWidth() int {
	out, err := sttyOut("size")
	if err != nil {
		return 80
	}
	if f := strings.Fields(out); len(f) == 2 {
		if w, err := strconv.Atoi(f[1]); err == nil && w > 4 {
			return w
		}
	}
	return 80
}

// feedKeys sends every stdin byte to keys, and closes keys when stdin fails or ends.
func feedKeys(keys chan byte) {
	b := make([]byte, 1)
	for {
		n, err := os.Stdin.Read(b)
		if n > 0 {
			keys <- b[0]
		}
		if err != nil {
			close(keys)
			return
		}
	}
}

// watchCancel drops keys while a run is in flight; Ctrl-C or a lone Esc cancels it.
func watchCancel(keys <-chan byte, cancel context.CancelFunc, done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		case b, ok := <-keys:
			if !ok {
				cancel() // stdin closed
				return
			}
			if b == 0x03 {
				cancel()
				return
			}
			if b != 0x1b {
				continue // drop
			}
			b2, ok := nextByte(keys)
			if !ok {
				cancel() // lone Esc
				return
			}
			if b2 == '[' {
				for {
					c, ok := nextByte(keys)
					if !ok || (c >= 0x40 && c <= 0x7e) {
						break
					}
				}
			}
		}
	}
}

// slashCommand runs one /command; it returns false when the session should quit.
func slashCommand(line string, cfg *config, history *[]map[string]any) bool {
	f := strings.Fields(line)
	switch f[0] {
	case "/exit", "/quit":
		return false
	case "/clear":
		*history = nil
		cfg.session = fmt.Sprintf("%016x", rand.Int63())
	case "/code":
		codeMode = !codeMode
		state := "off"
		if codeMode {
			state = "on"
		}
		fmt.Fprintf(os.Stderr, "codemode %s\n", state)
	case "/model":
		if len(f) > 1 {
			cfg.model = f[1]
		}
		fmt.Fprintf(os.Stderr, "model: %s\n", cfg.model)
	case "/help":
		fmt.Fprint(os.Stderr, "commands: /exit /quit /clear /code /model [id] /help\n")
	default:
		fmt.Fprintf(os.Stderr, "unknown command %s (try /help)\n", f[0])
	}
	return true
}

// interactive is the terminal session loop.
func interactive(cfg config, history []map[string]any) {
	if n := len(history); n > 0 {
		fmt.Fprintf(os.Stderr, "resumed %d messages\n", n)
	}
	keys := make(chan byte, 4096)
	go feedKeys(keys)
	var input []string
	for {
		line, ok := readLine(keys, os.Stdout, "› ", input, termWidth())
		endedNL = true
		if !ok {
			return
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		input = append(input, line)
		if strings.HasPrefix(line, "/") {
			if !slashCommand(line, &cfg, &history) {
				return
			}
			continue
		}
		history = append(history, map[string]any{"role": "user", "content": line})
		xctx, cancel := context.WithCancel(context.Background())
		cdone := make(chan struct{})
		go watchCancel(keys, cancel, cdone)
		err := run(xctx, &history, cfg)
		close(cdone)
		cancelled := xctx.Err() != nil
		cancel()
		needNL()
		if cancelled {
			fmt.Fprintln(os.Stderr, "interrupted")
		} else if err != nil {
			fmt.Fprintf(os.Stderr, "\x1b[31merror: %v\x1b[0m\n", err)
		}
		saveSession(history) // the history is kept as it is, even after an error
	}
}

// sessionPath is the history file for this directory: ~/.local/share/mini/<hash>.json.
func sessionPath() string {
	cwd, _ := os.Getwd()
	sum := sha256.Sum256([]byte(cwd))
	return filepath.Join(os.Getenv("HOME"), ".local", "share", "mini", fmt.Sprintf("%x", sum)[:12]+".json")
}

// saveSession writes the history as JSON for "-c" to load later.
func saveSession(history []map[string]any) {
	b, err := json.Marshal(history)
	if err != nil {
		return
	}
	p := sessionPath()
	os.MkdirAll(filepath.Dir(p), 0755)
	os.WriteFile(p, b, 0644)
}

// loadSession reads the saved history of this directory; empty when there is none.
func loadSession() []map[string]any {
	var history []map[string]any
	b, err := os.ReadFile(sessionPath())
	if err != nil {
		return nil
	}
	json.Unmarshal(b, &history)
	return history
}

func main() {
	if len(os.Args) > 1 {
		if t := findTool(os.Args[1]); t != nil {
			res, err := runToolCLI(context.Background(), *t, os.Args[2:])
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
			fmt.Print(res)
			return
		}
	}
	prompt := flag.String("p", "", "one-shot prompt")
	model := flag.String("m", "", "model id")
	code := flag.Bool("code", false, "codemode on")
	cont := flag.Bool("c", false, "continue the last session of this directory")
	flag.Parse()
	codeMode = *code || os.Getenv("MINI_CODE") == "1"
	var history []map[string]any
	if *cont {
		history = loadSession()
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if *model != "" {
		cfg.model = *model
	}
	if *prompt == "" && stdinNotTerminal() {
		b, _ := io.ReadAll(os.Stdin)
		*prompt = string(b)
	}
	if *prompt == "" {
		if err := terminalSetup(); err != nil {
			fmt.Fprintln(os.Stderr, "error: stdin is not a terminal")
			os.Exit(1)
		}
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
		go func() {
			<-sigs
			restore()
			os.Exit(1)
		}()
		interactive(cfg, history)
		restore()
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	history = append(history, map[string]any{"role": "user", "content": *prompt})
	if err := run(ctx, &history, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	saveSession(history)
}
