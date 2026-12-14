package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFmtCount(t *testing.T) {
	for _, c := range []struct {
		n    int
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1.0k"},
		{12345, "12.3k"},
		{999999, "1000.0k"},
		{1000000, "1.0M"},
		{1234567, "1.2M"},
	} {
		if got := fmtCount(c.n); got != c.want {
			t.Errorf("fmtCount(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

func TestCutWidth(t *testing.T) {
	for _, c := range []struct {
		s    string
		n    int
		want string
	}{
		{"abc", 5, "abc"},
		{"abcdef", 4, "abc…"},
		{"abcdef", 1, "…"},
		{"abcdef", 0, ""},
		{"日本語テスト", 3, "日本…"},
	} {
		if got := cutWidth(c.s, c.n); got != c.want {
			t.Errorf("cutWidth(%q, %d) = %q, want %q", c.s, c.n, got, c.want)
		}
	}
}

func TestSplitLines(t *testing.T) {
	for _, c := range []struct {
		s    string
		want []string
	}{
		{"", nil},
		{"a", []string{"a"}},
		{"a\n", []string{"a"}},
		{"a\nb", []string{"a", "b"}},
		{"a\n\nb\n", []string{"a", "", "b"}},
	} {
		got := textLines(c.s)
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("textLines(%q) = %q, want %q", c.s, got, c.want)
		}
	}
}

func TestOneLine(t *testing.T) {
	if got := oneLine("a\nb\n\nc\n"); got != "a b  c" {
		t.Errorf("oneLine = %q", got)
	}
}

func TestCallHeader(t *testing.T) {
	for _, c := range []struct {
		name, args, want string
	}{
		{"bash", `{"command":"echo hi"}`, "\x1b[36m● bash\x1b[0m echo hi"},
		{"bash", `{"command":"echo hi\nls\ndate"}`, "\x1b[36m● bash\x1b[0m echo hi\x1b[2m (+2 lines)\x1b[0m"},
		{"bash", `{"cmd":"echo hi"}`, "\x1b[36m● bash\x1b[0m echo hi"},
		{"code", `{"script":"ls\ncat go.mod"}`, "\x1b[36m● code\x1b[0m ls\x1b[2m (+1 lines)\x1b[0m"},
		{"read", `{"path":"a.go"}`, "\x1b[36m● read\x1b[0m a.go"},
		{"read", `{"path":"a.go","offset":2}`, "\x1b[36m● read\x1b[0m a.go:2"},
		{"write", `{"path":"x","content":"a\nb\n"}`, "\x1b[36m● write\x1b[0m x\x1b[2m (2 lines)\x1b[0m"},
		{"write", `{"path":"x","content":"a\n"}`, "\x1b[36m● write\x1b[0m x\x1b[2m (1 line)\x1b[0m"},
		{"edit", `{"path":"x","old":"a","new":"b"}`, "\x1b[36m● edit\x1b[0m x"},
		{"search", `{"query":"go fmt"}`, "\x1b[36m● search\x1b[0m go fmt"},
		{"fetch", `{"url":"https://example.com"}`, "\x1b[36m● fetch\x1b[0m https://example.com"},
		{"weird", `{"a":1}`, "\x1b[36m● weird\x1b[0m {\"a\":1}"},
		{"bash", "not json\nmore", "\x1b[36m● bash\x1b[0m not json more"},
	} {
		got := callHeader(call{name: c.name, arguments: c.args}, 100)
		if got != c.want {
			t.Errorf("callHeader(%s, %q):\n got %q\nwant %q", c.name, c.args, got, c.want)
		}
	}
	got := callHeader(call{name: "bash", arguments: `{"command":"abcdefghij"}`}, 14)
	if want := "\x1b[36m● bash\x1b[0m abcdef…"; got != want {
		t.Errorf("narrow header: got %q, want %q", got, want)
	}
}

func TestShortPath(t *testing.T) {
	base := t.TempDir()
	cwd, home := filepath.Join(base, "work", "mini"), filepath.Join(base, "home")
	outside := filepath.Join(base, "etc", "hosts")
	for _, c := range []struct{ path, want string }{
		{filepath.Join(cwd, "lib", "tags.py"), filepath.Join("lib", "tags.py")},
		{cwd, "."},
		{cwd + string(filepath.Separator), "."},
		{filepath.Join(home, "notes.txt"), filepath.Join("~", "notes.txt")},
		{home, "~"},
		{filepath.Join(home, "other", "a.go"), filepath.Join("~", "other", "a.go")},
		{outside, outside},
		{filepath.Join("lib", "tags.py"), filepath.Join("lib", "tags.py")},
		{"", ""},
	} {
		if got := shortPath(c.path, cwd, home); got != c.want {
			t.Errorf("shortPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
	// A shared prefix string does not make a path inside the directory.
	shared := filepath.Join(base, "a", "bc", "file")
	if got := shortPath(shared, filepath.Join(base, "a", "b"), home); got != shared {
		t.Errorf("shortPath(%q) = %q, want it unchanged", shared, got)
	}
	// A working directory under home is still shown relative to itself.
	wd := filepath.Join(home, "work", "mini")
	if got := shortPath(filepath.Join(wd, "a.go"), wd, home); got != "a.go" {
		t.Errorf("shortPath under home = %q, want %q", got, "a.go")
	}
}

func TestCallHeaderShowsDisplayPath(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(cwd, "lib", "x.go")
	args, _ := json.Marshal(map[string]any{"path": p})
	got := callHeader(call{name: "read", arguments: string(args)}, 100)
	if want := "\x1b[36m● read\x1b[0m " + filepath.Join("lib", "x.go"); got != want {
		t.Errorf("read header = %q, want %q", got, want)
	}
	args, _ = json.Marshal(map[string]any{"command": "cd " + cwd + " && ls"})
	got = callHeader(call{name: "bash", arguments: string(args)}, 100)
	if want := "\x1b[36m● bash\x1b[0m ls"; got != want {
		t.Errorf("bash header = %q, want %q", got, want)
	}
}

func TestStripCD(t *testing.T) {
	for _, c := range []struct{ script, cwd, want string }{
		{"cd /work && ls", "/work", "ls"},
		{"cd /work && echo hi\nls", "/work", "echo hi\nls"},
		{"cd /work; ls", "/work", "cd /work; ls"},
		{"cd /other && ls", "/work", "cd /other && ls"},
		{"ls", "/work", "ls"},
		{"cd /work && ls", "", "cd /work && ls"},
	} {
		if got := stripCD(c.script, c.cwd); got != c.want {
			t.Errorf("stripCD(%q, %q) = %q, want %q", c.script, c.cwd, got, c.want)
		}
	}
}

func TestResultPreview(t *testing.T) {
	for _, c := range []struct {
		tool, args, res, want string
	}{
		{
			tool: "bash", res: "error: boom\nsecond\nthird\nfourth",
			want: "\x1b[31merror: boom\x1b[0m\n\x1b[31msecond\x1b[0m\n\x1b[31mthird\x1b[0m",
		},
		{
			tool: "edit", args: `{"path":"f","old":"one\ntwo\nthree","new":"one\n2\nthree"}`,
			res:  "edited f: line 2",
			want: "\x1b[2m  one\x1b[0m\n\x1b[31m- two\x1b[0m\n\x1b[32m+ 2\x1b[0m\n\x1b[2m  three\x1b[0m",
		},
		{
			tool: "edit", args: `{"path":"f","old":"a\nb","new":"a\nb\nc"}`,
			res:  "edited f: lines 3-3",
			want: "\x1b[2m  b\x1b[0m\n\x1b[32m+ c\x1b[0m",
		},
		{
			tool: "write", res: "wrote 5 bytes to x",
			want: "\x1b[2mwrote 5 bytes to x\x1b[0m",
		},
		{
			tool: "read", res: "     1\ta\n     2\tb\n",
			want: "\x1b[2m2 lines\x1b[0m",
		},
		{
			tool: "bash", res: "l1\nl2\nl3\nl4\nl5\nl6\nl7\n",
			want: "\x1b[2m… 2 lines above\x1b[0m\n" +
				"\x1b[2ml3\x1b[0m\n\x1b[2ml4\x1b[0m\n\x1b[2ml5\x1b[0m\n\x1b[2ml6\x1b[0m\n\x1b[2ml7\x1b[0m",
		},
		{
			tool: "bash", res: "hi\n",
			want: "\x1b[2mhi\x1b[0m",
		},
		{
			tool: "bash", res: "",
			want: "",
		},
		{
			tool: "search", res: "1. First\n   https://a\n   snippet\n2. Second\n   https://b\n   snippet\n3. Third\n4. Fourth",
			want: "\x1b[2m1. First\x1b[0m\n\x1b[2m2. Second\x1b[0m\n\x1b[2m3. Third\x1b[0m",
		},
		{
			tool: "fetch", res: "\nexample text\nmore",
			want: "\x1b[2mexample text (18 chars)\x1b[0m",
		},
	} {
		got := resultPreview(call{name: c.tool, arguments: c.args}, c.res, 100)
		if got != c.want {
			t.Errorf("%s %q:\n got %q\nwant %q", c.tool, c.res, got, c.want)
		}
	}
}

func TestLineDiff(t *testing.T) {
	for _, c := range []struct {
		name, old, new string
		want           []string
	}{
		{
			name: "change in the middle",
			old:  "a\nb\nc\nd\ne",
			new:  "a\nb\nX\nd\ne",
			want: []string{" b", "-c", "+X", " d"},
		},
		{
			name: "change followed by unchanged lines",
			old:  "a\nb\nc\nd",
			new:  "a\nX\nc\nd",
			want: []string{" a", "-b", "+X", " c"},
		},
		{
			name: "two changes far apart",
			old:  "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10",
			new:  "l1\nx2\nl3\nl4\nl5\nl6\nl7\nl8\nx9\nl10",
			want: []string{" l1", "-l2", "+x2", " l3", "…", " l8", "-l9", "+x9", " l10"},
		},
		{
			name: "insertion",
			old:  "a\nb",
			new:  "a\nx\nb",
			want: []string{" a", "+x", " b"},
		},
		{
			name: "deletion",
			old:  "a\nx\nb",
			new:  "a\nb",
			want: []string{" a", "-x", " b"},
		},
		{
			name: "identical",
			old:  "same\ntext",
			new:  "same\ntext",
			want: nil,
		},
	} {
		var got []string
		for _, l := range lineDiff(c.old, c.new) {
			if l.kind == "…" {
				got = append(got, "…")
			} else {
				got = append(got, l.kind+l.text)
			}
		}
		if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestLineDiffFallback(t *testing.T) {
	var old, new strings.Builder
	for i := 1; i <= diffMaxLines+1; i++ {
		fmt.Fprintf(&old, "line %d\n", i)
		if i == 200 {
			new.WriteString("changed\n")
		} else {
			fmt.Fprintf(&new, "line %d\n", i)
		}
	}
	got := lineDiff(old.String(), new.String())
	want := []diffLine{{"-", "line 200"}, {"+", "changed"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("fallback diff = %q, want %q", got, want)
	}
}

func TestDiffPreviewLimit(t *testing.T) {
	old := strings.Repeat("a\n", 20)
	new := strings.Repeat("b\n", 20)
	out := diffPreview(old, new, 100)
	if len(out) != 17 {
		t.Fatalf("got %d lines, want 16 plus the marker", len(out))
	}
	if out[16] != "\x1b[2m… 24 more lines\x1b[0m" {
		t.Errorf("marker = %q", out[16])
	}
}

func TestFooterLine(t *testing.T) {
	for _, c := range []struct {
		name  string
		tot   usage
		steps int
		d     time.Duration
		want  string
	}{
		{
			name:  "full",
			tot:   usage{prompt: 12345, completion: 450, cached: 9100, cost: 0.0012},
			steps: 3,
			d:     8200 * time.Millisecond,
			want:  "\x1b[2m[3 steps · 12.3k in (9.1k cached) · 450 out · $0.0012 · 8.2s]\x1b[0m",
		},
		{
			name:  "no cached, no cost, one step",
			tot:   usage{prompt: 999, completion: 5},
			steps: 1,
			d:     time.Second,
			want:  "\x1b[2m[1 step · 999 in · 5 out · 1.0s]\x1b[0m",
		},
		{
			name:  "big context",
			tot:   usage{prompt: 1234567, completion: 1000, cached: 1000000},
			steps: 12,
			d:     61 * time.Second,
			want:  "\x1b[2m[12 steps · 1.2M in (1.0M cached) · 1.0k out · 61.0s]\x1b[0m",
		},
	} {
		if got := footerLine(c.tot, c.steps, c.d, 100); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if got := footerLine(usage{prompt: 12345, completion: 450}, 3, time.Second, 20); got != "\x1b[2m[3 steps · 12.3k in…\x1b[0m" {
		t.Errorf("narrow footer = %q", got)
	}
}

func TestTailPreviewCount(t *testing.T) {
	lines := []string{"", "a", "", "b", "", "c", "", "d"}
	got := tailPreview(lines, 2, 100)
	want := []string{dim("… 2 lines above"), dim("c"), dim("d")}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %q, want %q", got, want)
	}
	got = tailPreview([]string{"a", "b"}, 1, 100)
	want = []string{dim("… 1 line above"), dim("b")}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("single line: got %q, want %q", got, want)
	}
}

func TestStatusLineLifecycle(t *testing.T) {
	old := stderrTTY
	stderrTTY = true
	defer func() { stderrTTY = old }()
	uiWait("one")
	if status == nil || status.label != "one" {
		t.Fatal("status line did not start")
	}
	uiWait("two")
	if status == nil || status.label != "two" {
		t.Fatal("status label did not change")
	}
	uiWait("")
	if status != nil {
		t.Fatal("status line did not stop")
	}
}

func TestStatusLineText(t *testing.T) {
	for _, c := range []struct {
		name  string
		frame string
		label string
		d     time.Duration
		note  string
		width int
		want  string
	}{
		{
			name: "no note", frame: "⠋", label: "thinking", d: 3200 * time.Millisecond, width: 100,
			want: "⠋ thinking 3.2s",
		},
		{
			name: "short note", frame: "⠋", label: "thinking", d: 3200 * time.Millisecond,
			note: "fix the tests", width: 100,
			want: "⠋ thinking 3.2s · next: fix the tests",
		},
		{
			name: "note with a newline", frame: "⠙", label: "bash", d: 1200 * time.Millisecond,
			note: "one\ntwo", width: 100,
			want: "⠙ bash 1.2s · next: one⏎two",
		},
		{
			name: "note cut", frame: "⠋", label: "thinking", d: 3200 * time.Millisecond,
			note: "fix the tests", width: 30,
			want: "⠋ thinking 3.2s · next: fix t…",
		},
		{
			name: "wide characters at the cut", frame: "⠋", label: "thinking", d: 3200 * time.Millisecond,
			note: "日本語テスト", width: 30,
			want: "⠋ thinking 3.2s · next: 日本…",
		},
	} {
		got := statusLineText(c.frame, c.label, c.d, c.note, c.width)
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		cols := 0
		for _, r := range got {
			cols += edWidth(r)
		}
		if cols > c.width {
			t.Errorf("%s: %q is %d columns wide, over %d", c.name, got, cols, c.width)
		}
	}
}

func TestUINote(t *testing.T) {
	old := statusNote
	defer func() { statusNote = old }()
	uiNote("fix the tests")
	if statusNote != "fix the tests" {
		t.Errorf("note = %q", statusNote)
	}
	uiNote("")
	if statusNote != "" {
		t.Errorf("note not cleared: %q", statusNote)
	}
}
