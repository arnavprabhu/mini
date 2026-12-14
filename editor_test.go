package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestEdWidth(t *testing.T) {
	for _, c := range []struct {
		r    rune
		want int
	}{
		{'a', 1},
		{' ', 1},
		{'☀', 1}, // U+2600 is not wide
		{'漢', 2},
		{'あ', 2},
		{'カ', 2},
		{'한', 2},
		{'Ａ', 2}, // fullwidth form
		{'￥', 2}, // fullwidth yen
		{'😀', 2},
		{'\u0301', 0}, // combining acute
		{'\u200d', 0}, // zero-width joiner
		{'\ufe0f', 0}, // variation selector
	} {
		if got := edWidth(c.r); got != c.want {
			t.Errorf("edWidth(%q) = %d, want %d", c.r, got, c.want)
		}
	}
}

func TestLayoutWide(t *testing.T) {
	// Two wide runes after the 2-column prompt fill width 6 exactly and wrap.
	if cr, cc, er, ec := layout([]rune("漢漢"), 2, 6, edWidth); cr != 1 || cc != 0 || er != 1 || ec != 0 {
		t.Errorf("exact wide wrap: %d %d %d %d", cr, cc, er, ec)
	}
	// Width 5: prompt + "ab" is 4 columns, so 漢 does not fit and wraps whole.
	if cr, cc, er, ec := layout([]rune("ab漢"), 2, 5, edWidth); cr != 0 || cc != 4 || er != 1 || ec != 2 {
		t.Errorf("wide wrap whole: %d %d %d %d", cr, cc, er, ec)
	}
	// A combining mark adds no column.
	if cr, cc, er, ec := layout([]rune("a\u0301"), 2, 80, edWidth); cr != 0 || cc != 3 || er != 0 || ec != 3 {
		t.Errorf("combining: %d %d %d %d", cr, cc, er, ec)
	}
	// The width rule is a parameter: with everything 2 columns wide, "aa"
	// after the prompt fills width 6 and wraps.
	two := func(rune) int { return 2 }
	if cr, cc, er, ec := layout([]rune("aa"), 1, 6, two); cr != 0 || cc != 4 || er != 1 || ec != 0 {
		t.Errorf("custom rule: %d %d %d %d", cr, cc, er, ec)
	}
}

func TestEdPrevNext(t *testing.T) {
	buf := []rune("e\u0301x") // e, combining acute, x
	if got := edPrev(buf, 3); got != 2 {
		t.Errorf("edPrev(3) = %d, want 2", got)
	}
	if got := edPrev(buf, 2); got != 0 {
		t.Errorf("edPrev(2) = %d, want 0 (the accent goes with its base)", got)
	}
	if got := edPrev(buf, 0); got != 0 {
		t.Errorf("edPrev(0) = %d, want 0", got)
	}
	if got := edNext(buf, 0); got != 2 {
		t.Errorf("edNext(0) = %d, want 2 (one rune and its accent)", got)
	}
	if got := edNext(buf, 2); got != 3 {
		t.Errorf("edNext(2) = %d, want 3", got)
	}
	if got := edNext(buf, 3); got != 3 {
		t.Errorf("edNext(3) = %d, want 3", got)
	}
	// A zero-width rune at the very start is a rune of its own.
	lead := []rune("\u0301a")
	if got := edNext(lead, 0); got != 1 {
		t.Errorf("leading mark: edNext(0) = %d, want 1", got)
	}
	if got := edPrev(lead, 1); got != 0 {
		t.Errorf("leading mark: edPrev(1) = %d, want 0", got)
	}
	// A chain of zero-width runes moves in one step.
	chain := []rune("a\u0301\u0302b")
	if got := edNext(chain, 0); got != 3 {
		t.Errorf("chain: edNext(0) = %d, want 3", got)
	}
	if got := edPrev(chain, 3); got != 0 {
		t.Errorf("chain: edPrev(3) = %d, want 0", got)
	}
}

func TestEdSnap(t *testing.T) {
	buf := []rune("e\u0301x")
	if got := edSnap(buf, 1); got != 2 {
		t.Errorf("edSnap(1) = %d, want 2", got)
	}
	if got := edSnap(buf, 2); got != 2 {
		t.Errorf("edSnap(2) = %d, want 2", got)
	}
	lead := []rune("\u0301a")
	if got := edSnap(lead, 0); got != 0 {
		t.Errorf("edSnap(0) at a leading mark = %d, want 0", got)
	}
}

func TestEdWordSnap(t *testing.T) {
	buf := []rune("e\u0301!")
	if got := edWordRight(buf, 0); got != 2 {
		t.Errorf("edWordRight(0) = %d, want 2 (after the accent)", got)
	}
}

func TestEdMoveUpDown(t *testing.T) {
	buf := []rune("ab\ncd")
	if p, ok := edMoveUp(buf, 5); !ok || p != 2 {
		t.Errorf("up from the end: (%d, %v), want (2, true)", p, ok)
	}
	if p, ok := edMoveDown(buf, 2); !ok || p != 5 {
		t.Errorf("down from line 1 end: (%d, %v), want (5, true)", p, ok)
	}
	if _, ok := edMoveUp(buf, 0); ok {
		t.Errorf("up on the first line moved")
	}
	if _, ok := edMoveDown(buf, 5); ok {
		t.Errorf("down on the last line moved")
	}
	// The column is kept, and clamped to the shorter line.
	long := []rune("ab\ncde")
	if p, ok := edMoveUp(long, 6); !ok || p != 2 {
		t.Errorf("clamped up: (%d, %v), want (2, true)", p, ok)
	}
	if p, ok := edMoveDown(long, 2); !ok || p != 5 {
		t.Errorf("down to a longer line: (%d, %v), want (6, true)", p, ok)
	}
	// A wide rune is never split: column 1 on the line "漢x" lands before 漢,
	// column 2 lands after it.
	wide := []rune("ab\n漢x")
	if p, _ := edMoveDown(wide, 1); p != 3 {
		t.Errorf("wide column 1: got %d, want 3 (before 漢)", p)
	}
	if p, _ := edMoveDown(wide, 2); p != 4 {
		t.Errorf("wide column 2: got %d, want 4 (after 漢)", p)
	}
}

func TestEdWord(t *testing.T) {
	buf := []rune("hello world")
	if p := edWordLeft(buf, 11); p != 6 {
		t.Errorf("word left: %d, want 6", p)
	}
	if p := edWordRight(buf, 0); p != 5 {
		t.Errorf("word right: %d, want 5", p)
	}
	path := []rune("foo/bar")
	if p := edWordLeft(path, 7); p != 4 {
		t.Errorf("word left over punctuation: %d, want 4", p)
	}
	if p := edWordRight(path, 0); p != 3 {
		t.Errorf("word right over punctuation: %d, want 3", p)
	}
}

func TestEdKillLine(t *testing.T) {
	buf := []rune("ab\ncd")
	if got := string(edKillLine(buf, 1)); got != "a\ncd" {
		t.Errorf("mid-line: %q, want %q", got, "a\ncd")
	}
	if got := string(edKillLine(buf, 2)); got != "abcd" {
		t.Errorf("at the end of a line: %q, want %q", got, "abcd")
	}
	if got := string(edKillLine(buf, 3)); got != "ab\n" {
		t.Errorf("last line: %q, want %q", got, "ab\n")
	}
}

func TestReadLineMultiline(t *testing.T) {
	var out bytes.Buffer
	type tc struct {
		name, input string
		hist        []string
		want        string
	}
	for _, c := range []tc{
		{"up keeps the column", "ab\x1b\rcd\x1b[AX\r", nil, "abX\ncd"},
		{"down keeps the column", "ab\x1b\rcd\x1b[D\x1b[D\x1b[A\x1b[BX\r", nil, "ab\nXcd"},
		{"up twice reaches the history", "ab\x1b\rcd\x1b[A\x1b[A\r", []string{"prev"}, "prev"},
		{"alt-B", "hello world\x1bbX\r", nil, "hello Xworld"},
		{"alt-F", "hello world\x01\x1bfX\r", nil, "helloX world"},
		{"ctrl-left", "hello world\x1b[1;5DX\r", nil, "hello Xworld"},
		{"option-left", "hello world\x1b[1;3DX\r", nil, "hello Xworld"},
		{"option-right", "hello world\x1b[H\x1b[1;3CX\r", nil, "helloX world"},
		{"ctrl-K mid-line", "ab\x1b\rcd\x1b[D\x1b[D\x0bX\r", nil, "ab\nX"},
	} {
		out.Reset()
		line, ok := readLine(feedBytes(c.input), &out, "› ", "", c.hist, 80)
		if !ok || line != c.want {
			t.Errorf("%s: got (%q, %v), want (%q, true)", c.name, line, ok, c.want)
		}
	}
}

func TestReadLineCombining(t *testing.T) {
	var out bytes.Buffer
	type tc struct {
		name, input, want string
	}
	for _, c := range []tc{
		// The reproduction: after e + U+0301 + x, one Left is before x, so
		// the underscore goes after the accent.
		{"one left", "e\u0301x\x1b[D_\r", "e\u0301_x"},
		// Two Lefts: the accent and its base are one step, so the cursor
		// reaches the start of the buffer.
		{"two lefts", "e\u0301x\x1b[D\x1b[D_\r", "_e\u0301x"},
		// Right from the start moves over the accent with the e.
		{"right", "e\u0301x\x1b[H\x1b[C_\r", "e\u0301_x"},
		// Backspace removes the accent together with its base.
		{"backspace", "e\u0301\x7f\r", ""},
		// An emoji with a variation selector goes in one Backspace.
		{"variation selector", "\u2764\ufe0f\x7f\r", ""},
		// Delete removes the base and the accents after it.
		{"delete", "e\u0301x\x1b[H\x1b[3~\r", "x"},
		// Word right does not stop between a base and its accent.
		{"word right", "e\u0301!\x01\x1bfX\r", "e\u0301X!"},
	} {
		out.Reset()
		line, ok := readLine(feedBytes(c.input), &out, "› ", "", nil, 80)
		if !ok || line != c.want {
			t.Errorf("%s: got (%q, %v), want (%q, true)", c.name, line, ok, c.want)
		}
	}
}

func TestReadLineCtrlL(t *testing.T) {
	var out bytes.Buffer
	line, ok := readLine(feedBytes("abc\x0c\r"), &out, "› ", "", nil, 80)
	if !ok || line != "abc" {
		t.Fatalf("got (%q, %v), want (abc, true)", line, ok)
	}
	if !strings.Contains(out.String(), "\x1b[2J") {
		t.Errorf("Ctrl-L did not clear the screen: %q", out.String())
	}
}

func TestEdLCP(t *testing.T) {
	if got := edLCP(nil); got != "" {
		t.Errorf("empty: %q", got)
	}
	if got := edLCP([]string{"main.go", "main_test.go"}); got != "main" {
		t.Errorf("got %q, want main", got)
	}
	if got := edLCP([]string{"éa", "èb"}); got != "" {
		t.Errorf("different non-ASCII runes: %q, want empty", got)
	}
	if got := edLCP([]string{"héllo", "hélio"}); got != "hél" {
		t.Errorf("got %q, want hél", got)
	}
}

func TestEdCompleteCommands(t *testing.T) {
	buf := []rune("/he")
	nb, pos, cands := edComplete(buf, len(buf), nil)
	if string(nb) != "/help" || pos != len(nb) || cands != nil {
		t.Errorf("/he: got (%q, %d, %q), want (/help, 5, none)", nb, pos, cands)
	}
	// Ambiguous: nothing can be added, the candidates are listed.
	nb, pos, cands = edComplete([]rune("/c"), 2, nil)
	if string(nb) != "/c" || pos != 2 || len(cands) < 2 {
		t.Errorf("/c: got (%q, %d, %q), want an unchanged buffer and candidates", nb, pos, cands)
	}
	// Not at the start of the line: a file name, not a command.
	nb, _, _ = edComplete([]rune("x /he"), 5, func(string) []string { return nil })
	if string(nb) != "x /he" {
		t.Errorf("after a space: %q, want unchanged", nb)
	}
}

func TestEdCompleteFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"main.go", "main_test.go"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "thing.go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	list := func(d string) []string { return edListDir(filepath.Join(dir, d)) }

	// The longest common prefix is added.
	buf := []rune("read ma")
	if nb, _, cands := edComplete(buf, len(buf), list); string(nb) != "read main" || cands != nil {
		t.Errorf("read ma: got (%q, %q), want (read main, none)", nb, cands)
	}
	// Several candidates and nothing more to add: they are listed.
	buf = []rune("read main")
	nb, _, cands := edComplete(buf, len(buf), list)
	if string(nb) != "read main" || len(cands) != 2 {
		t.Errorf("read main: got (%q, %q), want an unchanged buffer and 2 candidates", nb, cands)
	}
	// A unique directory gets a trailing slash.
	buf = []rune("read su")
	if nb, _, _ := edComplete(buf, len(buf), list); string(nb) != "read sub/" {
		t.Errorf("read su: got %q, want read sub/", nb)
	}
	// Completion inside a directory keeps its part.
	buf = []rune("read sub/th")
	if nb, _, _ := edComplete(buf, len(buf), list); string(nb) != "read sub/thing.go" {
		t.Errorf("read sub/th: got %q", nb)
	}
	// No candidate: unchanged.
	buf = []rune("read zz")
	if nb, pos, cands := edComplete(buf, len(buf), list); string(nb) != "read zz" || pos != 7 || cands != nil {
		t.Errorf("read zz: got (%q, %d, %q)", nb, pos, cands)
	}
}

func TestReadLineTab(t *testing.T) {
	var out bytes.Buffer
	// A unique command is completed before Enter.
	line, ok := readLine(feedBytes("/he\t\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/help" {
		t.Fatalf("unique: got (%q, %v), want (/help, true)", line, ok)
	}
	// Several candidates: the line is unchanged and they are listed dim.
	out.Reset()
	line, ok = readLine(feedBytes("/c\t\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/c" {
		t.Fatalf("ambiguous: got (%q, %v), want (/c, true)", line, ok)
	}
	for _, want := range []string{"/clear", "/code"} {
		if !strings.Contains(out.String(), "\x1b[2m"+want+"\x1b[0m") {
			t.Errorf("candidate %s not listed dim in %q", want, out.String())
		}
	}
}

// edTestSetMenu replaces the slash command menu for one test.
func edTestSetMenu(t *testing.T, menu []pickItem) {
	t.Helper()
	old := slashMenu
	slashMenu = menu
	t.Cleanup(func() { slashMenu = old })
}

// edTestDelayed feeds each part after a pause, so a lone Esc byte times out
// before the next key arrives.
func edTestDelayed(parts ...string) <-chan byte {
	ch := make(chan byte, 4096)
	go func() {
		defer close(ch)
		for _, p := range parts {
			for i := 0; i < len(p); i++ {
				ch <- p[i]
			}
			time.Sleep(80 * time.Millisecond)
		}
	}()
	return ch
}

// edTestSetArgs replaces the slash argument completer for one test.
func edTestSetArgs(t *testing.T, f func(string) []string) {
	t.Helper()
	old := slashArgs
	slashArgs = f
	t.Cleanup(func() { slashArgs = old })
}

// edTestLastFrame returns the text written by the last redraw.
func edTestLastFrame(s string) string {
	if i := strings.LastIndex(s, "\x1b[J"); i >= 0 {
		return s[i+len("\x1b[J"):]
	}
	return s
}

func TestReadLineSlashMenu(t *testing.T) {
	edTestSetMenu(t, []pickItem{
		{"/model", "Select a model"},
		{"/models", "List models"},
		{"/effort", "Set reasoning effort"},
	})
	var out bytes.Buffer
	line, ok := readLine(feedBytes("/mo\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/model" {
		t.Fatalf("incomplete command: got (%q, %v), want (/model, true)", line, ok)
	}
	s := out.String()
	if !strings.Contains(s, "/model") || !strings.Contains(s, dim("Select a model")) {
		t.Errorf("menu did not show /model with its dim note: %q", s)
	}
	if !strings.Contains(s, "› /model") {
		t.Errorf("selected menu row not marked: %q", s)
	}
	if tail := s[strings.LastIndex(s, "Select a model"):]; strings.Contains(tail, "Set reasoning effort") {
		t.Errorf("menu showed a non-matching command: %q", tail)
	}

	// A typed full command name runs as it is, even when another command
	// sorts first in the filtered menu.
	edTestSetMenu(t, []pickItem{
		{"/models", "List models"},
		{"/model", "Select a model"},
	})
	out.Reset()
	line, ok = readLine(feedBytes("/model\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/model" {
		t.Errorf("full command: got (%q, %v), want (/model, true)", line, ok)
	}
	out.Reset()
	line, ok = readLine(feedBytes("/mod\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/models" {
		t.Errorf("prefix runs selected command: got (%q, %v), want (/models, true)", line, ok)
	}
}

func TestReadLineSlashMenuNavigation(t *testing.T) {
	edTestSetMenu(t, []pickItem{
		{"/model", "Select a model"},
		{"/models", "List models"},
		{"/effort", "Set reasoning effort"},
	})
	for _, c := range []struct {
		name, input, want string
		hist              []string
	}{
		{"down selects second then tab fills", "/m\x1b[B\t\r", "/models ", []string{"/effort"}},
		{"up stops at top and beats history", "/\x1b[A\t\r", "/model ", []string{"/effort"}},
		{"down then up back to first", "/m\x1b[B\x1b[A\t\r", "/model ", nil},
		{"tab replaces buffer with command and space", "/ef\t\r", "/effort ", nil},
	} {
		var out bytes.Buffer
		line, ok := readLine(feedBytes(c.input), &out, "› ", "", c.hist, 80)
		if !ok || line != c.want {
			t.Errorf("%s: got (%q, %v), want (%q, true)", c.name, line, ok, c.want)
		}
	}
}

func TestReadLineSlashMenuEsc(t *testing.T) {
	edTestSetMenu(t, []pickItem{
		{"/model", "Select a model"},
		{"/models", "List models"},
	})
	var out bytes.Buffer
	line, ok := readLine(edTestDelayed("/mo", "\x1b", "\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/mo" {
		t.Fatalf("esc then enter: got (%q, %v), want (/mo, true)", line, ok)
	}
	s := out.String()
	if i := strings.LastIndex(s, "Select a model"); i < 0 || !strings.Contains(s[i:], "\x1b[J") {
		t.Errorf("menu was not cleared after esc: %q", s)
	}
	// The menu stays closed for the rest of the line.
	out.Reset()
	line, ok = readLine(edTestDelayed("/mo", "\x1b", "d\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/mod" {
		t.Errorf("menu reopened after esc: got (%q, %v), want (/mod, true)", line, ok)
	}
}

func TestReadLineSlashMenuLeavesWord(t *testing.T) {
	edTestSetMenu(t, []pickItem{{"/model", "Select a model"}})
	var out bytes.Buffer
	line, ok := readLine(feedBytes("/mo x\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/mo x" {
		t.Fatalf("got (%q, %v), want (/mo x, true)", line, ok)
	}
	if f := edTestLastFrame(out.String()); strings.Contains(f, "Select a model") {
		t.Errorf("menu still shown after a space: %q", f)
	}
	// With a space in the buffer, Up browses history as before.
	out.Reset()
	line, ok = readLine(feedBytes("/mo \x1b[A\r"), &out, "› ", "", []string{"prev"}, 80)
	if !ok || line != "prev" {
		t.Errorf("up after space: got (%q, %v), want (prev, true)", line, ok)
	}
}

func TestReadLineSlashMenuErasedOnReturn(t *testing.T) {
	edTestSetMenu(t, []pickItem{{"/model", "Select a model"}})
	var out bytes.Buffer
	line, ok := readLine(feedBytes("/mo\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/model" {
		t.Fatalf("got (%q, %v), want (/model, true)", line, ok)
	}
	s := out.String()
	note := strings.LastIndex(s, "Select a model")
	erase := strings.LastIndex(s, "\x1b[1B\r\x1b[J")
	if note < 0 || erase < note {
		t.Errorf("menu was not erased before return (note %d, erase %d): %q", note, erase, s)
	}
	// A channel that closes while the menu is up also erases it.
	out.Reset()
	ch := make(chan byte, 8)
	for _, b := range []byte("/mo") {
		ch <- b
	}
	close(ch)
	line, ok = readLine(ch, &out, "› ", "", nil, 80)
	if ok || line != "" {
		t.Fatalf("closed input: got (%q, %v), want cancel", line, ok)
	}
	s = out.String()
	note = strings.LastIndex(s, "Select a model")
	erase = strings.LastIndex(s, "\x1b[1B\r\x1b[J")
	if note < 0 || erase < note {
		t.Errorf("menu left on screen after channel closed (note %d, erase %d): %q", note, erase, s)
	}
}

func TestReadLineSlashMenuRows(t *testing.T) {
	menu := make([]pickItem, 12)
	for i := range menu {
		menu[i] = pickItem{
			label: fmt.Sprintf("/cmd%02d", i),
			note:  fmt.Sprintf("note %d", i),
		}
	}
	edTestSetMenu(t, menu)
	var out bytes.Buffer
	line, ok := readLine(feedBytes("/\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/cmd00" {
		t.Fatalf("got (%q, %v), want (/cmd00, true)", line, ok)
	}
	s := out.String()
	if !strings.Contains(s, "/cmd00") || !strings.Contains(s, "/cmd07") {
		t.Errorf("first eight rows missing: %q", s)
	}
	if strings.Contains(s, "/cmd08") {
		t.Errorf("menu showed more than eight rows: %q", s)
	}
	// Moving past the visible rows scrolls the menu.
	out.Reset()
	line, ok = readLine(feedBytes("/"+strings.Repeat("\x1b[B", 9)+"\t\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/cmd09 " {
		t.Errorf("scrolled menu: got (%q, %v), want (/cmd09 , true)", line, ok)
	}
	if !strings.Contains(out.String(), "› /cmd09") {
		t.Errorf("scrolled selected row not marked: %q", out.String())
	}
}

func TestReadLineSlashMenuNil(t *testing.T) {
	edTestSetMenu(t, nil)
	var out bytes.Buffer
	line, ok := readLine(feedBytes("/mo\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/mo" {
		t.Fatalf("got (%q, %v), want (/mo, true)", line, ok)
	}
	out.Reset()
	line, ok = readLine(feedBytes("/mo\x1b[A\r"), &out, "› ", "", []string{"/prev"}, 80)
	if !ok || line != "/prev" {
		t.Errorf("history with nil menu: got (%q, %v), want (/prev, true)", line, ok)
	}
}

func TestReadLineHistoryWithSlashMenu(t *testing.T) {
	edTestSetMenu(t, []pickItem{
		{"/model", "Select a model"},
		{"/models", "List models"},
		{"/thinking", "Set thinking level"},
	})
	hist := []string{"hello", "/model", "/thinking high", "world"}
	up := "\x1b[A"

	// Walking up through the history must not stop on a recalled command.
	var out bytes.Buffer
	line, ok := readLine(feedBytes(strings.Repeat(up, 4)+"\r"), &out, "› ", "", hist, 80)
	if !ok || line != "hello" {
		t.Fatalf("four ups: got (%q, %v), want (hello, true)", line, ok)
	}

	// Up twice and down twice returns to the empty line.
	out.Reset()
	line, ok = readLine(feedBytes(up+up+"\x1b[B\x1b[B\r"), &out, "› ", "", hist, 80)
	if !ok || line != "" {
		t.Errorf("up twice, down twice: got (%q, %v), want (empty, true)", line, ok)
	}

	// Down also keeps walking the history out of a recalled command.
	out.Reset()
	line, ok = readLine(feedBytes(strings.Repeat(up, 3)+"\x1b[B\r"), &out, "› ", "", hist, 80)
	if !ok || line != "/thinking high" {
		t.Errorf("down from recalled /model: got (%q, %v), want (/thinking high, true)", line, ok)
	}

	// Enter on a recalled command returns exactly the recalled text, with no menu.
	out.Reset()
	line, ok = readLine(feedBytes(strings.Repeat(up, 3)+"\r"), &out, "› ", "", hist, 80)
	if !ok || line != "/model" {
		t.Errorf("enter on recalled /model: got (%q, %v), want (/model, true)", line, ok)
	}
	if strings.Contains(out.String(), "Select a model") || strings.Contains(out.String(), "List models") {
		t.Errorf("menu opened for a recalled command: %q", out.String())
	}

	// Typing one character after a recall clears the history mark and opens the menu.
	out.Reset()
	line, ok = readLine(feedBytes(strings.Repeat(up, 3)+"s\r"), &out, "› ", "", hist, 80)
	if !ok || line != "/models" {
		t.Errorf("edit recalled /model: got (%q, %v), want (/models, true)", line, ok)
	}
	if !strings.Contains(out.String(), dim("List models")) {
		t.Errorf("menu did not open after editing a recalled command: %q", out.String())
	}

	// Backspace on a recalled command clears the mark too.
	out.Reset()
	line, ok = readLine(feedBytes(up+"\x7f\r"), &out, "› ", "", []string{"/modelsx"}, 80)
	if !ok || line != "/models" {
		t.Errorf("backspace after recall: got (%q, %v), want (/models, true)", line, ok)
	}
	if !strings.Contains(out.String(), dim("List models")) {
		t.Errorf("menu did not open after Backspace on a recalled command: %q", out.String())
	}

	// Tab completion also clears the history mark.
	out.Reset()
	line, ok = readLine(feedBytes(up+"\t\r"), &out, "› ", "", []string{"/mod"}, 80)
	if !ok || line != "/model" {
		t.Errorf("tab after recall: got (%q, %v), want (/model, true)", line, ok)
	}
	if !strings.Contains(out.String(), dim("Select a model")) {
		t.Errorf("menu did not open after Tab completion: %q", out.String())
	}

	// Esc closes the menu; clearing to an empty line lets a fresh / open it again.
	edTestSetMenu(t, []pickItem{
		{"/model", "Select a model"},
		{"/models", "List models"},
	})
	out.Reset()
	line, ok = readLine(edTestDelayed("/", "\x1b", "\x15/", "\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/model" {
		t.Fatalf("esc then new slash: got (%q, %v), want (/model, true)", line, ok)
	}
	if n := strings.Count(out.String(), "Select a model"); n != 2 {
		t.Errorf("menu opened %d times, want 2 (before Esc and after Ctrl-U /): %q", n, out.String())
	}
}

func TestReadLineSlashPasteAndUnknown(t *testing.T) {
	edTestSetMenu(t, []pickItem{
		{"/model", "Select a model"},
		{"/thinking", "Set thinking level"},
	})
	var out bytes.Buffer
	line, ok := readLine(feedBytes("\x1b[200~/usr/local/bin\x1b[201~\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/usr/local/bin" {
		t.Errorf("pasted path: got (%q, %v), want (/usr/local/bin, true)", line, ok)
	}
	out.Reset()
	line, ok = readLine(feedBytes("/zzz\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/zzz" {
		t.Errorf("unknown command: got (%q, %v), want (/zzz, true)", line, ok)
	}
}

func TestEdCompleteArgs(t *testing.T) {
	edTestSetArgs(t, func(cmd string) []string {
		switch cmd {
		case "/model":
			return []string{"GPT-4o", "gpt-4-turbo", "claude-opus", "llama-4o"}
		case "/effort":
			return []string{"low", "medium", "high"}
		}
		return nil
	})
	for _, c := range []struct {
		name, in, want string
		cands          int
	}{
		{"single candidate filled", "/effort m", "/effort medium", 0},
		{"case-insensitive single", "/model CLAUDE", "/model claude-opus", 0},
		{"contains fallback single", "/model turbo", "/model gpt-4-turbo", 0},
		{"contains fallback case-insensitive", "/model OPUS", "/model claude-opus", 0},
		{"several fill common prefix and list", "/model gpt", "/model GPT-4", 2},
		{"empty prefix lists all", "/effort ", "/effort ", 3},
		{"no match keeps buffer", "/effort z", "/effort z", 0},
	} {
		buf := []rune(c.in)
		nb, pos, cands := edComplete(buf, len(buf), nil)
		if string(nb) != c.want || len(cands) != c.cands {
			t.Errorf("%s: got (%q, %d cands), want (%q, %d cands)",
				c.name, nb, len(cands), c.want, c.cands)
		}
		if pos != len(nb) && c.cands == 0 {
			t.Errorf("%s: cursor %d, want %d", c.name, pos, len(nb))
		}
	}
	buf := []rune("/model gpt")
	_, _, cands := edComplete(buf, len(buf), nil)
	if !reflect.DeepEqual(cands, []string{"GPT-4o", "gpt-4-turbo"}) {
		t.Errorf("candidates = %q", cands)
	}
	// nil args for a command leaves the normal completion in place.
	buf = []rune("/other foo")
	nb, _, _ := edComplete(buf, len(buf), func(string) []string { return []string{"foo.go"} })
	if string(nb) != "/other foo.go" {
		t.Errorf("nil args fallback: got %q, want /other foo.go", nb)
	}
	// Empty non-nil args: no completion.
	edTestSetArgs(t, func(string) []string { return []string{} })
	buf = []rune("/model x")
	nb, _, cands = edComplete(buf, len(buf), nil)
	if string(nb) != "/model x" || cands != nil {
		t.Errorf("empty args: got (%q, %q)", nb, cands)
	}
}

func TestReadLineArgComplete(t *testing.T) {
	edTestSetArgs(t, func(cmd string) []string {
		switch cmd {
		case "/model":
			return []string{"GPT-4o", "gpt-4-turbo", "claude-opus"}
		case "/effort":
			return []string{"low", "medium", "high"}
		}
		return nil
	})
	edTestSetMenu(t, nil)
	var out bytes.Buffer
	line, ok := readLine(feedBytes("/effort l\t\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/effort low" {
		t.Fatalf("single arg: got (%q, %v), want (/effort low, true)", line, ok)
	}
	out.Reset()
	line, ok = readLine(feedBytes("/model gpt\t\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/model GPT-4" {
		t.Fatalf("common arg prefix: got (%q, %v), want (/model GPT-4, true)", line, ok)
	}
	for _, want := range []string{"GPT-4o", "gpt-4-turbo"} {
		if !strings.Contains(out.String(), "\x1b[2m"+want+"\x1b[0m") {
			t.Errorf("candidate %s not listed dim in %q", want, out.String())
		}
	}
	out.Reset()
	line, ok = readLine(feedBytes("/effort \t\r"), &out, "› ", "", nil, 80)
	if !ok || line != "/effort " {
		t.Fatalf("list all args: got (%q, %v), want (/effort , true)", line, ok)
	}
	for _, want := range []string{"low", "medium", "high"} {
		if !strings.Contains(out.String(), "\x1b[2m"+want+"\x1b[0m") {
			t.Errorf("candidate %s not listed dim in %q", want, out.String())
		}
	}
}

func TestHistAppendLoad(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if got := histLoad(); got != nil {
		t.Fatalf("empty history: got %q, want nil", got)
	}
	histAppend("one")
	histAppend("two\nlines\\here")
	histAppend("two\nlines\\here") // consecutive duplicate: stored once
	histAppend("three")
	want := []string{"one", "two\nlines\\here", "three"}
	if got := histLoad(); !reflect.DeepEqual(got, want) {
		t.Fatalf("histLoad() = %q, want %q", got, want)
	}
	data, err := os.ReadFile(histPath())
	if err != nil {
		t.Fatal(err)
	}
	// Every entry is one line, with newline and backslash escaped.
	if got := strings.Count(string(data), "\n"); got != 3 {
		t.Errorf("history file has %d lines, want 3: %q", got, data)
	}
	if !strings.Contains(string(data), `two\nlines\\here`) {
		t.Errorf("escaped entry missing from %q", data)
	}
}

func TestHistAppendKeepsLast(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := histPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 0; i < histMax; i++ {
		b.WriteString("entry")
		b.WriteString(string(rune('0' + i%10)))
		b.WriteString("\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	histAppend("newest")
	got := histLoad()
	if len(got) != histMax {
		t.Fatalf("kept %d entries, want %d", len(got), histMax)
	}
	if got[len(got)-1] != "newest" {
		t.Errorf("last entry = %q, want newest", got[len(got)-1])
	}
	if got[0] != "entry1" {
		t.Errorf("first entry = %q, want entry1 (the oldest dropped)", got[0])
	}
}
