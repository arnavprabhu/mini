package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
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

func str(a map[string]any, k string) string {
	s, _ := a[k].(string)
	return s
}

func num(a map[string]any, k string, def int) int {
	switch v := a[k].(type) {
	case float64:
		return int(v)
	case string: // the model sometimes sends a number as a string of digits
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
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

// sysPickShell chooses the first Git Bash candidate, then PowerShell.
func sysPickShell(bash []string, pwsh bool) (string, string) {
	if len(bash) > 0 {
		return bash[0], "bash"
	}
	if pwsh {
		return "pwsh.exe", "powershell"
	}
	return "powershell.exe", "powershell"
}

// shell runs a script in its own process group, killing the whole group on timeout.
func shell(ctx context.Context, script string, seconds int) (string, error) {
	if seconds <= 0 {
		seconds = 120
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	name, args := sysShell(script)
	cmd := exec.CommandContext(ctx, name, args...)
	sysProcSetup(cmd)
	cmd.WaitDelay = 2 * time.Second
	if exe, err := os.Executable(); err == nil {
		cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(exe)+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() == context.Canceled {
			return interrupted(string(out)), nil // the user interrupted it
		}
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
	return shell(ctx, str(a, "command"), num(a, "timeout", 120))
}

func toolCode(ctx context.Context, a map[string]any) (string, error) {
	return shell(ctx, str(a, "script"), num(a, "timeout", 120))
}

// readError adds the names of similarly named files when path's directory exists.
func readError(path string, err error) error {
	if !os.IsNotExist(err) {
		return err
	}
	ents, derr := os.ReadDir(filepath.Dir(path))
	if derr != nil {
		return err
	}
	base := filepath.Base(path)
	prefix := base
	if len(prefix) > 3 {
		prefix = prefix[:3]
	}
	var names []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), prefix) {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return err
	}
	return fmt.Errorf("%v (similar: %s)", err, strings.Join(names, ", "))
}

func toolRead(ctx context.Context, a map[string]any) (string, error) {
	path := str(a, "path")
	fi, err := os.Stat(path)
	if err != nil {
		return "", readError(path, err)
	}
	if fi.IsDir() {
		ents, err := os.ReadDir(path)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		for _, e := range ents {
			name := e.Name()
			if e.IsDir() {
				name += "/"
			}
			b.WriteString(name + "\n")
		}
		return b.String(), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", readError(path, err)
	}
	head := data
	if len(head) > 8000 {
		head = head[:8000]
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return fmt.Sprintf("binary file, %d bytes", len(data)), nil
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
		line := lines[i]
		if len(line) > 2000 {
			line = line[:2000] + "…[line cut]"
		}
		fmt.Fprintf(&b, "%6d\t%s\n", i+1, line)
	}
	if end < len(lines) {
		fmt.Fprintf(&b, "[%d more lines]", len(lines)-end)
	}
	return b.String(), nil
}

func toolWrite(ctx context.Context, a map[string]any) (string, error) {
	path, content := str(a, "path"), str(a, "content")
	undoRecord(path)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %d bytes to %s", len(content), path), nil
}

// trimLineEnd removes what a tolerant edit match ignores at the end of a line.
func trimLineEnd(s string) string {
	return strings.TrimRight(s, " \t\r")
}

// splitLines splits s into lines; the empty element after a final newline is dropped.
func splitLines(s string) []string {
	lines := strings.Split(s, "\n")
	if n := len(lines); n > 1 && lines[n-1] == "" {
		return lines[:n-1]
	}
	return lines
}

// matchLines returns the start indexes where old matches lines, comparing whole
// lines with their trailing spaces, tabs and \r ignored.
func matchLines(lines, old []string) []int {
	var hits []int
	for i := 0; i+len(old) <= len(lines); i++ {
		ok := true
		for j := range old {
			if trimLineEnd(lines[i+j]) != trimLineEnd(old[j]) {
				ok = false
				break
			}
		}
		if ok {
			hits = append(hits, i)
		}
	}
	return hits
}

// lineOf is the 1-based line number of byte index i in s.
func lineOf(s string, i int) int {
	return strings.Count(s[:i], "\n") + 1
}

// lineNumbers lists the 1-based line numbers of every occurrence of sub in s.
func lineNumbers(s, sub string) string {
	var nums []string
	for off := 0; ; {
		i := strings.Index(s[off:], sub)
		if i < 0 {
			break
		}
		nums = append(nums, strconv.Itoa(lineOf(s, off+i)))
		off += i + len(sub)
	}
	return strings.Join(nums, ", ")
}

// editedMsg reports the lines of the file that the new text occupies.
func editedMsg(path string, line int, newText string) string {
	n := strings.Count(newText, "\n") + 1
	if n > 1 && strings.HasSuffix(newText, "\n") {
		n--
	}
	if n <= 1 {
		return fmt.Sprintf("edited %s: line %d", path, line)
	}
	return fmt.Sprintf("edited %s: lines %d-%d", path, line, line+n-1)
}

// closestLine returns the index of the first line equal to the first non-blank
// line of old, or -1.
func closestLine(lines, old []string) int {
	target := ""
	for _, l := range old {
		if t := strings.TrimSpace(l); t != "" {
			target = t
			break
		}
	}
	if target == "" {
		return -1
	}
	for i, l := range lines {
		if strings.TrimSpace(l) == target {
			return i
		}
	}
	return -1
}

// crlfLines gives every line a carriage return that has none, so a CRLF file
// keeps its line-ending style when lines are replaced.
func crlfLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		if !strings.HasSuffix(l, "\r") {
			l += "\r"
		}
		out[i] = l
	}
	return out
}

// numberedContext shows the lines around index i, numbered like read.
func numberedContext(lines []string, i int) string {
	var b strings.Builder
	for k := max(0, i-2); k <= min(len(lines)-1, i+4); k++ {
		fmt.Fprintf(&b, "%6d\t%s\n", k+1, lines[k])
	}
	return b.String()
}

func toolEdit(ctx context.Context, a map[string]any) (string, error) {
	path, old, newText := str(a, "path"), str(a, "old"), str(a, "new")
	all, _ := a["all"].(bool)
	if old == "" {
		return "", errors.New("old text is empty")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := string(data)
	if n := strings.Count(s, old); n > 0 {
		if n > 1 && !all {
			return "", fmt.Errorf("old text matches %d times in %s (lines %s); add more context or set all", n, path, lineNumbers(s, old))
		}
		out := strings.Replace(s, old, newText, 1)
		if all {
			out = strings.ReplaceAll(s, old, newText)
		}
		undoRecord(path)
		if err := os.WriteFile(path, []byte(out), 0644); err != nil {
			return "", err
		}
		if all {
			return fmt.Sprintf("edited %s: %d replacements", path, n), nil
		}
		return editedMsg(path, lineOf(s, strings.Index(s, old)), newText), nil
	}
	lines := strings.Split(s, "\n")
	oldLines := splitLines(old)
	hits := matchLines(lines, oldLines)
	if len(hits) == 1 || (len(hits) > 1 && all) {
		newLines := splitLines(newText)
		var out []string
		prev := 0
		for _, i := range hits {
			out = append(out, lines[prev:i]...)
			if strings.HasSuffix(lines[i], "\r") {
				out = append(out, crlfLines(newLines)...)
			} else {
				out = append(out, newLines...)
			}
			prev = i + len(oldLines)
		}
		out = append(out, lines[prev:]...)
		undoRecord(path)
		if err := os.WriteFile(path, []byte(strings.Join(out, "\n")), 0644); err != nil {
			return "", err
		}
		if all {
			return fmt.Sprintf("edited %s: %d replacements", path, len(hits)), nil
		}
		return editedMsg(path, hits[0]+1, newText), nil
	}
	if len(hits) > 1 {
		var nums []string
		for _, i := range hits {
			nums = append(nums, strconv.Itoa(i+1))
		}
		return "", fmt.Errorf("old text matches %d times in %s (lines %s); add more context or set all", len(hits), path, strings.Join(nums, ", "))
	}
	if i := closestLine(lines, oldLines); i >= 0 {
		return "", fmt.Errorf("old text not found in %s. Closest match at line %d:\n%s", path, i+1, numberedContext(splitLines(s), i))
	}
	return "", fmt.Errorf("old text not found in %s. Read the file again: it may have changed.", path)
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
	r.Header.Set("User-Agent", "mini/"+version)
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
		{"command", "string", "bash script to run", true},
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
	{"grep", "Search file contents with regex (uses bgrep when installed)", []param{
		{"pattern", "string", "regex pattern to search for", true},
		{"path", "string", "file or directory to search (default .)", false},
		{"glob", "string", "optional file glob filter, e.g. *.go", false},
		{"ignore_case", "boolean", "case-insensitive search", false},
	}, toolGrep},
	{"glob", "Find files matching a glob pattern (uses bgrep when installed)", []param{
		{"pattern", "string", "glob pattern, e.g. **/*.go", true},
		{"path", "string", "directory to search (default .)", false},
	}, toolGlob},
	{"search", "Search the web", []param{
		{"query", "string", "search query", true},
	}, toolSearch},
	{"fetch", "Fetch a URL as readable text", []param{
		{"url", "string", "url to fetch", true},
	}, toolFetch},
	{"agent", "Run an isolated single-turn subagent with its own context and return its final answer", []param{
		{"prompt", "string", "self-contained task for the subagent", true},
		{"read_only", "boolean", "restrict subagent to read-only tools (default false)", false},
	}, toolAgent},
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
	if !codeMode {
		out = append(out, mcpTools()...)
	}
	return out
}

func findTool(name string) *tool {
	for i := range tools {
		if tools[i].name == name {
			return &tools[i]
		}
	}
	if t, _ := mcpFindTool(name); t != nil {
		return t
	}
	return nil
}

// paramByName returns the parameter called name, or nil.
func paramByName(t tool, name string) *param {
	for i := range t.params {
		if t.params[i].name == name {
			return &t.params[i]
		}
	}
	return nil
}

// paramList describes a tool's parameters: required names first, optional ones in brackets.
func paramList(t tool) string {
	var parts []string
	for _, p := range t.params {
		if p.req {
			parts = append(parts, p.name)
		}
	}
	for _, p := range t.params {
		if !p.req {
			parts = append(parts, "["+p.name+"]")
		}
	}
	return strings.Join(parts, ", ")
}

// checkArgs checks args against the parameters of t and returns an error text, or "".
// A required string may be empty only for the content of write and the new text of
// edit. An integer may arrive as a string of digits.
func checkArgs(t tool, args map[string]any) string {
	for name := range args {
		if paramByName(t, name) == nil {
			return fmt.Sprintf("unknown parameter %q for %s; parameters are: %s", name, t.name, paramList(t))
		}
	}
	for _, p := range t.params {
		v, ok := args[p.name]
		if p.req && !ok {
			return fmt.Sprintf("missing required parameter %q for %s; parameters are: %s", p.name, t.name, paramList(t))
		}
		if !ok {
			continue
		}
		switch p.typ {
		case "string":
			s, isStr := v.(string)
			if !isStr {
				return fmt.Sprintf("parameter %q of %s must be a string", p.name, t.name)
			}
			mayBeEmpty := (t.name == "write" && p.name == "content") || (t.name == "edit" && p.name == "new")
			if p.req && s == "" && !mayBeEmpty {
				return fmt.Sprintf("missing required parameter %q for %s; parameters are: %s", p.name, t.name, paramList(t))
			}
		case "integer":
			bad := false
			switch n := v.(type) {
			case float64:
				bad = n != math.Trunc(n)
			case string:
				_, err := strconv.Atoi(n)
				bad = err != nil
			default:
				bad = true
			}
			if bad {
				return fmt.Sprintf("parameter %q of %s must be an integer", p.name, t.name)
			}
		case "boolean":
			if _, isBool := v.(bool); !isBool {
				return fmt.Sprintf("parameter %q of %s must be a boolean", p.name, t.name)
			}
		}
	}
	return ""
}
