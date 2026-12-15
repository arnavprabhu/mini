package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

const sampleStream = `: OPENROUTER PROCESSING
data: {"choices":[{"index":0,"delta":{"content":"","role":"assistant","reasoning":"The"},"finish_reason":null}]}
data: {"choices":[{"index":0,"delta":{"content":"I'll list the files"},"finish_reason":null}]}
data: {"choices":[{"index":0,"delta":{"content":null,"tool_calls":[{"index":0,"id":"call-f98","type":"function","function":{"name":"bash","arguments":""}}]},"finish_reason":null}]}
data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"cmd\":\""}}]},"finish_reason":null}]}
data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ls -la\"}"}}]},"finish_reason":null}]}
data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call-a01","type":"function","function":{"name":"bash","arguments":"{\"cmd\":\"date\"}"}}]},"finish_reason":null}]}
data: {"choices":[{"index":0,"delta":{"content":""},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":315,"completion_tokens":92,"cost":0.0000523}}
data: {"choices":[],"usage":{"prompt_tokens":315,"completion_tokens":92}}
data: [DONE]
`

const sampleSearch = `<h2 class="result__title">
  <a rel="nofollow" class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fpkg.go.dev%2Fbufio&amp;rut=112884ca">bufio package - bufio - Go Packages</a>
</h2>
<div class="result__extras"> ... </div>
<a class="result__snippet" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fpkg.go.dev%2Fbufio&amp;rut=112884ca">If <b>max</b> &lt;= cap (buf), <b>Scanner</b>.Scan will use this buffer only.</a>
`

func TestParseSearch(t *testing.T) {
	want := "1. bufio package - bufio - Go Packages\n   https://pkg.go.dev/bufio\n   If max <= cap (buf), Scanner.Scan will use this buffer only.\n"
	if got := parseSearch(sampleSearch); got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if got := parseSearch("<html>nothing here</html>"); got != "" {
		t.Errorf("no results: %q", got)
	}
}

const sampleHTML = `<html><head><title>T</title><style>b{}</style></head><body><script>var x=1;</script><div>Hello <b>world</b></div><p>A &amp; B<br>next</p><ul><li>one</li><li>two</li></ul><!--c--></body></html>`

func TestHtml2text(t *testing.T) {
	want := "T\n\nHello world\n\nA & B\nnext\n\none\n\ntwo"
	if got := html2text(sampleHTML); got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if got := html2text("<html><body>plain</body></html>"); got != "plain" {
		t.Errorf("no title: got %q", got)
	}
	if got := html2text("<title></title><body>x</body>"); got != "x" {
		t.Errorf("empty title: got %q", got)
	}
}

func TestModelLine(t *testing.T) {
	for _, c := range []struct {
		m    modelInfo
		want string
	}{
		{modelInfo{id: "m"}, "m"},
		{modelInfo{id: "m", name: "Model"}, "m  Model"},
		{modelInfo{id: "m", levels: []string{"low", "high"}}, "m  [low high]"},
		{modelInfo{id: "m", name: "Model", levels: []string{"low"}}, "m  Model  [low]"},
		{
			modelInfo{id: "deepseek-v4.1-flash", name: "DeepSeek V4.1 Flash 1214", levels: []string{"low", "high", "max"}},
			"deepseek-v4.1-flash  DeepSeek V4.1 Flash 1214  [low high max]",
		},
	} {
		if got := modelLine(c.m); got != c.want {
			t.Errorf("modelLine(%+v) = %q, want %q", c.m, got, c.want)
		}
	}
}

func TestVersionLine(t *testing.T) {
	want := "mini v0.3.0 " + runtime.GOOS + "/" + runtime.GOARCH
	if got := versionLine("v0.3.0"); got != want {
		t.Errorf("versionLine(v0.3.0) = %q, want %q", got, want)
	}
	if got := versionLine("dev"); got != "mini dev "+runtime.GOOS+"/"+runtime.GOARCH {
		t.Errorf("versionLine(dev) = %q", got)
	}
}

func TestHomeDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	if got := homeDir(); got != dir {
		t.Errorf("homeDir() = %q, want %q", got, dir)
	}
}

func TestSetting(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".config", "mini"), 0755); err != nil {
		t.Fatal(err)
	}
	conf := "# a comment\n\nMINI_MODEL = from-file \nMINI_BASE_URL=file-url\n"
	if err := os.WriteFile(filepath.Join(dir, ".config", "mini", "config"), []byte(conf), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("MINI_MODEL", "")
	t.Setenv("MINI_BASE_URL", "")
	settings = nil
	defer func() { settings = nil }()

	if got := setting("MINI_MODEL", "def"); got != "from-file" {
		t.Errorf("from file: got %q", got)
	}
	if got := setting("MINI_BASE_URL", "def"); got != "file-url" {
		t.Errorf("from file: got %q", got)
	}
	if got := setting("MINI_EFFORT", "high"); got != "high" {
		t.Errorf("default: got %q", got)
	}
	t.Setenv("MINI_MODEL", "from-env")
	if got := setting("MINI_MODEL", "def"); got != "from-env" {
		t.Errorf("environment wins: got %q", got)
	}
}

func TestOffered(t *testing.T) {
	codeMode = false
	defer func() { codeMode = false }()
	for _, tl := range offered() {
		if tl.name == "code" {
			t.Error("codemode off must not offer code")
		}
	}
	if n := len(offered()); n != len(tools)-1 {
		t.Errorf("codemode off: offered %d of %d tools", n, len(tools)-1)
	}
	codeMode = true
	sel := offered()
	if len(sel) != 1 || sel[0].name != "code" {
		t.Errorf("codemode on: offered %+v", sel)
	}
}

func TestParseStream(t *testing.T) {
	var text, reason string
	gotText, gotReason, field, calls, u, err := parseStream(strings.NewReader(sampleStream), func(s string) { text += s }, func(s string) { reason += s })
	if err != nil {
		t.Fatal(err)
	}
	if text != "I'll list the files" || gotText != text {
		t.Errorf("text = %q, returned %q", text, gotText)
	}
	if reason != "The" || gotReason != reason {
		t.Errorf("reasoning = %q, returned %q", reason, gotReason)
	}
	if field != "reasoning" {
		t.Errorf("reasoning field = %q", field)
	}
	want := []call{
		{id: "call-f98", name: "bash", arguments: `{"cmd":"ls -la"}`},
		{id: "call-a01", name: "bash", arguments: `{"cmd":"date"}`},
	}
	if len(calls) != 2 || calls[0] != want[0] || calls[1] != want[1] {
		t.Errorf("calls = %+v", calls)
	}
	if u.prompt != 315 || u.completion != 92 {
		t.Errorf("usage = %+v", u)
	}
}

func TestParseStreamError(t *testing.T) {
	_, _, _, _, _, err := parseStream(strings.NewReader("data: {\"error\":{\"message\":\"boom\"}}\ndata: [DONE]\n"), func(string) {}, func(string) {})
	if err == nil || err.Error() != "boom" {
		t.Errorf("err = %v", err)
	}
}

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

func TestShort(t *testing.T) {
	if got := short("abc", 5); got != "abc" {
		t.Errorf("short(abc, 5) = %q", got)
	}
	if got := short("abcdef", 3); got != "abc…" {
		t.Errorf("short(abcdef, 3) = %q", got)
	}
	if got := short("日本語テスト", 2); got != "日本…" {
		t.Errorf("short counts runes: %q", got)
	}
}

func TestEdit(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	os.WriteFile(p, []byte("one two one three one"), 0644)
	a := map[string]any{"path": p, "old": "one", "new": "1"}

	wantErr := "old text matches 3 times in " + p + " (lines 1, 1, 1); add more context or set all"
	if _, err := toolEdit(context.Background(), a); err == nil || err.Error() != wantErr {
		t.Errorf("ambiguous without all: %v, want %q", err, wantErr)
	}
	a["all"] = true
	got, err := toolEdit(context.Background(), a)
	if err != nil || got != "edited "+p+": 3 replacements" {
		t.Fatalf("all: %q %v", got, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "1 two 1 three 1" {
		t.Errorf("wrong content: %q", b)
	}
	a["old"], a["new"], a["all"] = "two", "2", false
	if got, err := toolEdit(context.Background(), a); err != nil || got != "edited "+p+": line 1" {
		t.Fatalf("single: %q %v", got, err)
	}
	a["old"] = "nope"
	if _, err := toolEdit(context.Background(), a); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("not found: %v", err)
	}
	a["old"] = ""
	if _, err := toolEdit(context.Background(), a); err == nil || err.Error() != "old text is empty" {
		t.Errorf("empty old: %v", err)
	}
}

func TestEditTolerant(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(p, []byte("start\nfoo  \nbar\t\nend\n"), 0644)
	got, err := toolEdit(context.Background(), map[string]any{"path": p, "old": "foo\nbar", "new": "new1\nnew2"})
	if err != nil || got != "edited "+p+": lines 2-3" {
		t.Fatalf("got %q %v", got, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "start\nnew1\nnew2\nend\n" {
		t.Errorf("content = %q", b)
	}
}

func TestEditTolerantCRLF(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.ini")
	os.WriteFile(p, []byte("a = 1   \r\nb = 2\r\nc = 3\r\n"), 0644)
	got, err := toolEdit(context.Background(), map[string]any{"path": p, "old": "a = 1\nb = 2", "new": "a = 1\nb = 20"})
	if err != nil || got != "edited "+p+": lines 1-2" {
		t.Fatalf("got %q %v", got, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "a = 1\r\nb = 20\r\nc = 3\r\n" {
		t.Errorf("content = %q", b)
	}

	// With all, each match keeps the line-ending style of its own first line.
	p = filepath.Join(t.TempDir(), "g.ini")
	os.WriteFile(p, []byte("x \r\ny \r\nx \ny \n"), 0644)
	got, err = toolEdit(context.Background(), map[string]any{"path": p, "old": "x\ny", "new": "z", "all": true})
	if err != nil || got != "edited "+p+": 2 replacements" {
		t.Fatalf("all: %q %v", got, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "z\r\nz\n" {
		t.Errorf("all content = %q", b)
	}
}

func TestEditTolerantLF(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(p, []byte("a = 1   \nb = 2\nc = 3\n"), 0644)
	got, err := toolEdit(context.Background(), map[string]any{"path": p, "old": "a = 1\nb = 2", "new": "a = 1\nb = 20"})
	if err != nil || got != "edited "+p+": lines 1-2" {
		t.Fatalf("got %q %v", got, err)
	}
	b, _ := os.ReadFile(p)
	if string(b) != "a = 1\nb = 20\nc = 3\n" || strings.Contains(string(b), "\r") {
		t.Errorf("content = %q", b)
	}
}

func TestCrlfLines(t *testing.T) {
	got := crlfLines([]string{"a", "b\r", ""})
	want := []string{"a\r", "b\r", "\r"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestEditTolerantAmbiguousAndAll(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(p, []byte("x \ny\nx\t\ny\n"), 0644)
	a := map[string]any{"path": p, "old": "x\ny", "new": "z"}
	wantErr := "old text matches 2 times in " + p + " (lines 1, 3); add more context or set all"
	if _, err := toolEdit(context.Background(), a); err == nil || err.Error() != wantErr {
		t.Fatalf("ambiguous: %v, want %q", err, wantErr)
	}
	a["all"] = true
	if got, err := toolEdit(context.Background(), a); err != nil || got != "edited "+p+": 2 replacements" {
		t.Fatalf("all: %q %v", got, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "z\nz\n" {
		t.Errorf("content = %q", b)
	}
}

func TestEditClosestMatch(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(p, []byte("alpha\nbravo\ncharlie\ndelta\n"), 0644)
	_, err := toolEdit(context.Background(), map[string]any{"path": p, "old": "bravo\nnope", "new": "x"})
	want := "old text not found in " + p + ". Closest match at line 2:\n" +
		"     1\talpha\n     2\tbravo\n     3\tcharlie\n     4\tdelta\n"
	if err == nil || err.Error() != want {
		t.Errorf("got %v, want %q", err, want)
	}
	_, err = toolEdit(context.Background(), map[string]any{"path": p, "old": "zzz", "new": "x"})
	want = "old text not found in " + p + ". Read the file again: it may have changed."
	if err == nil || err.Error() != want {
		t.Errorf("no closest: got %v, want %q", err, want)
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

func TestReadDirectory(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "sub"), 0755)
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b"), 0644)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0644)
	got, err := toolRead(context.Background(), map[string]any{"path": dir})
	if err != nil {
		t.Fatal(err)
	}
	if want := "a.txt\nb.txt\nsub/\n"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestReadBinary(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.bin")
	os.WriteFile(p, []byte("abc\x00def"), 0644)
	got, err := toolRead(context.Background(), map[string]any{"path": p})
	if err != nil || got != "binary file, 7 bytes" {
		t.Errorf("got %q %v", got, err)
	}
	// A zero byte after the first 8000 bytes does not make the file binary.
	p = filepath.Join(t.TempDir(), "g.txt")
	os.WriteFile(p, []byte(strings.Repeat("a", 8100)+"\x00"), 0644)
	if got, _ := toolRead(context.Background(), map[string]any{"path": p}); strings.HasPrefix(got, "binary file") {
		t.Errorf("zero byte after 8000 bytes treated as binary: %q", got)
	}
}

func TestReadLongLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.txt")
	long := strings.Repeat("b", 2500)
	os.WriteFile(p, []byte("short\n"+long+"\n"), 0644)
	got, err := toolRead(context.Background(), map[string]any{"path": p})
	if err != nil {
		t.Fatal(err)
	}
	want := "     1\tshort\n     2\t" + strings.Repeat("b", 2000) + "…[line cut]\n"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestReadMissingSimilar(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "report.md"), []byte("r"), 0644)
	os.WriteFile(filepath.Join(dir, "reply.txt"), []byte("r"), 0644)
	os.WriteFile(filepath.Join(dir, "other.go"), []byte("o"), 0644)
	_, err := toolRead(context.Background(), map[string]any{"path": filepath.Join(dir, "report2.md")})
	if err == nil || !strings.Contains(err.Error(), "reply.txt, report.md") || strings.Contains(err.Error(), "other.go") {
		t.Errorf("similar names: %v", err)
	}
	_, err = toolRead(context.Background(), map[string]any{"path": filepath.Join(dir, "zzz.txt")})
	if err == nil || strings.Contains(err.Error(), "similar") {
		t.Errorf("no similar names expected: %v", err)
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
	needsBash(t)
	ctx := context.Background()
	if got, err := toolBash(ctx, map[string]any{"command": "echo hi"}); err != nil || got != "hi\n" {
		t.Errorf("echo: %q %v", got, err)
	}
	got, err := toolBash(ctx, map[string]any{"command": "exit 3"})
	if err != nil || !strings.HasSuffix(got, "\n[exit 3]") {
		t.Errorf("exit 3: %q %v", got, err)
	}
	start := time.Now()
	got, err = toolBash(ctx, map[string]any{"command": "sleep 5", "timeout": float64(1)})
	bound := 3 * time.Second
	if runtime.GOOS == "windows" {
		bound = 4 * time.Second // taskkill is slower than a signal
	}
	if err != nil || time.Since(start) > bound || !strings.HasSuffix(got, "[timed out after 1s]") {
		t.Errorf("timeout: %q %v (%s)", got, err, time.Since(start))
	}
}

func feedBytes(s string) <-chan byte {
	ch := make(chan byte, 4096)
	for i := 0; i < len(s); i++ {
		ch <- s[i]
	}
	return ch
}

func TestLayout(t *testing.T) {
	// plain line, cursor at the end (prompt "› " counts as 2 columns)
	if cr, cc, er, ec := layout([]rune("abc"), 3, 80, edWidth); cr != 0 || cc != 5 || er != 0 || ec != 5 {
		t.Errorf("plain: %d %d %d %d", cr, cc, er, ec)
	}
	// cursor in the middle
	if cr, cc, er, ec := layout([]rune("abcdef"), 3, 80, edWidth); cr != 0 || cc != 5 || er != 0 || ec != 8 {
		t.Errorf("middle: %d %d %d %d", cr, cc, er, ec)
	}
	// exact-width wrap: width 6, cols 2..5 used, the 4th rune wraps
	if cr, cc, er, ec := layout([]rune("abcd"), 4, 6, edWidth); cr != 1 || cc != 0 || er != 1 || ec != 0 {
		t.Errorf("wrap: %d %d %d %d", cr, cc, er, ec)
	}
	// embedded newline
	if cr, cc, er, ec := layout([]rune("ab\ncd"), 4, 80, edWidth); cr != 1 || cc != 1 || er != 1 || ec != 2 {
		t.Errorf("newline: %d %d %d %d", cr, cc, er, ec)
	}
}

func TestReadLine(t *testing.T) {
	var out bytes.Buffer
	type tc struct {
		name, input, hist, want string
		ok                      bool
	}
	for _, c := range []tc{
		{"typing", "hello\r", "", "hello", true},
		{"backspace", "abc\x7f\r", "", "ab", true},
		{"left and insert", "abcd\x1b[D\x1b[DX\r", "", "abXcd", true},
		{"ctrl-W", "hello world\x17\r", "", "hello ", true},
		{"ctrl-U", "abc\x15xy\r", "", "xy", true},
		{"history up", "\x1b[A\r", "prev", "prev", true},
		{"bracketed paste", "\x1b[200~l1\r\nl2\x1b[201~\r", "", "l1\nl2", true},
		{"alt enter", "a\x1b\rb\r", "", "a\nb", true},
		{"alt enter LF", "a\x1b\nb\r", "", "a\nb", true},
		{"ctrl-A", "abc\x01X\r", "", "Xabc", true},
		{"ctrl-E", "abc\x1b[D\x1b[D\x05X\r", "", "abcX", true},
		{"ctrl-D empty", "\x04", "", "", false},
		{"ctrl-C clears then submits", "abc\x03\r", "", "", true},
	} {
		out.Reset()
		var hist []string
		if c.hist != "" {
			hist = []string{c.hist}
		}
		line, ok := readLine(feedBytes(c.input), &out, "› ", "", hist, 80)
		if ok != c.ok || line != c.want {
			t.Errorf("%s: got (%q, %v) want (%q, %v)", c.name, line, ok, c.want, c.ok)
		}
	}
}

func TestReadLineInitial(t *testing.T) {
	var out bytes.Buffer
	// The cursor starts at the end of the initial text: left, left, insert.
	line, ok := readLine(feedBytes("\x1b[D\x1b[DX\r"), &out, "› ", "abcd", nil, 80)
	if !ok || line != "abXcd" {
		t.Errorf("got (%q, %v), want (abXcd, true)", line, ok)
	}
	out.Reset()
	line, ok = readLine(feedBytes("\r"), &out, "› ", "kept", nil, 80)
	if !ok || line != "kept" {
		t.Errorf("submit initial: got (%q, %v)", line, ok)
	}
}

func TestReadLineClosedChannel(t *testing.T) {
	ch := make(chan byte)
	close(ch)
	line, ok := readLine(ch, io.Discard, "› ", "", nil, 80)
	if ok || line != "" {
		t.Errorf("got (%q, %v), want an immediate quit", line, ok)
	}
}

func TestParseStreamReadError(t *testing.T) {
	chunk := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n"
	r := io.MultiReader(strings.NewReader(chunk), iotest.ErrReader(errors.New("boom")))
	if _, _, _, _, _, err := parseStream(r, func(string) {}, func(string) {}); err == nil || err.Error() != "boom" {
		t.Errorf("err = %v, want boom", err)
	}
	// Plain EOF without [DONE] still ends the stream normally.
	if _, _, _, _, _, err := parseStream(strings.NewReader(chunk), func(string) {}, func(string) {}); err != nil {
		t.Errorf("plain EOF: %v", err)
	}
}

func TestReadSettingsAndProviders(t *testing.T) {
	cfgTestSetup(t)
	cfgTestWrite(t, `MINI_PROVIDER=openrouter
MINI_MODEL=file-model

# section comment
[openrouter]
key=stored-or
model=stored-or-model

[clinepass]
url=https://cline.example/v1

[zeta]
url=https://zeta.example/v1
key=z-key
model=z-model

[alpha]
url=https://alpha.example/v1

[bad.name]
url=https://ignored.example/v1
`)
	got := readSettings()
	if len(got) != 2 || got["MINI_PROVIDER"] != "openrouter" || got["MINI_MODEL"] != "file-model" {
		t.Errorf("readSettings = %v", got)
	}
	all := providers()
	if len(all) != len(provBuiltins)+2 {
		t.Fatalf("providers returned %d, want %d", len(all), len(provBuiltins)+2)
	}
	for i, want := range []string{"opencode", "clinepass", "codex", "supergrok", "openrouter"} {
		if all[i].name != want {
			t.Errorf("built-in %d = %s, want %s", i, all[i].name, want)
		}
	}
	if all[len(all)-2].name != "alpha" || all[len(all)-1].name != "zeta" {
		t.Errorf("custom order = %s, %s", all[len(all)-2].name, all[len(all)-1].name)
	}
	p, ok := findProvider("openrouter")
	if !ok || p.key != "stored-or" || p.model != "stored-or-model" || p.url != openrouterURL || p.keyEnv != "OPENROUTER_API_KEY" || !p.needsKey || !p.builtin {
		t.Errorf("openrouter = %+v ok=%v", p, ok)
	}
	p, ok = findProvider("clinepass")
	if !ok || p.url != "https://cline.example/v1" || p.keyEnv != "CLINE_API_KEY" || !p.builtin {
		t.Errorf("clinepass = %+v ok=%v", p, ok)
	}
	p, ok = findProvider("codex")
	if !ok || p.url != codexURL || !p.oauth || p.wire != "responses" || !p.needsKey || !p.builtin {
		t.Errorf("codex = %+v ok=%v", p, ok)
	}
	p, ok = findProvider("supergrok")
	if !ok || p.url != supergrokURL || !p.oauth || !p.needsKey || !p.builtin {
		t.Errorf("supergrok = %+v ok=%v", p, ok)
	}
	p, ok = findProvider("zeta")
	if !ok || p.url != "https://zeta.example/v1" || p.key != "z-key" || p.model != "z-model" || p.keyEnv != "" || p.needsKey || p.builtin {
		t.Errorf("zeta = %+v ok=%v", p, ok)
	}
	if _, ok := findProvider("bad.name"); ok {
		t.Error("invalid section name was listed as a provider")
	}
	if _, ok := findProvider("nope"); ok {
		t.Error("unknown provider found")
	}
}

func TestFlagArgError(t *testing.T) {
	for _, c := range []struct {
		resume bool
		prompt string
		piped  bool
		want   bool
	}{
		{false, "hi", true, false},
		{true, "", false, false},
		{true, "hi", false, true},
		{true, "", true, true},
	} {
		err := flagArgError(c.resume, c.prompt, c.piped)
		if (err != nil) != c.want {
			t.Errorf("flagArgError(%v, %q, %v) = %v, want error %v", c.resume, c.prompt, c.piped, err, c.want)
		}
	}
}
