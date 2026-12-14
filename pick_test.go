package main

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// pickTestItems returns n items with predictable labels and notes.
func pickTestItems(n int) []pickItem {
	items := make([]pickItem, n)
	for i := range items {
		items[i] = pickItem{
			label: fmt.Sprintf("item-%02d", i),
			note:  fmt.Sprintf("note %d", i),
		}
	}
	return items
}

// pickTestCols is the visible column width of one frame line, ignoring SGR
// escape sequences.
func pickTestCols(s string) int {
	col := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			j := i + 1
			if j < len(s) && s[j] == '[' {
				j++
				for j < len(s) && !(s[j] >= 0x40 && s[j] <= 0x7e) {
					j++
				}
				if j < len(s) {
					j++
				}
			}
			i = j
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		col += edWidth(r)
		i += n
	}
	return col
}

func TestPickMatch(t *testing.T) {
	items := []pickItem{
		{"gpt-4o", "OpenAI fast model"},
		{"claude-opus", "Anthropic model"},
		{"gemini-pro", "Google"},
		{"local-llama", "on this machine"},
	}
	for _, c := range []struct {
		name   string
		filter string
		want   []int
	}{
		{"empty", "", []int{0, 1, 2, 3}},
		{"label substring", "gpt", []int{0}},
		{"note substring case-insensitive", "MODEL", []int{0, 1}},
		{"spaces split terms across fields", "gpt openai", []int{0}},
		{"every term must match", "anthropic google", nil},
		{"no match", "zzz", nil},
		{"term in note of several", "model", []int{0, 1}},
	} {
		got := pickMatch(items, c.filter)
		if len(got) == 0 && len(c.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: pickMatch(%q) = %v, want %v", c.name, c.filter, got, c.want)
		}
	}
	pickerItems := []pickItem{
		{"openai/", "switch provider"},
		{"claude-pro", "model"},
		{"ollama/", "switch provider"},
		{"gemini-pro", "model"},
	}
	if got, want := pickMatch(pickerItems, "pro"), []int{1, 3, 0, 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("label matches before note matches: pickMatch(%q) = %v, want %v", "pro", got, want)
	}
}

func TestPickScroll(t *testing.T) {
	for _, c := range []struct {
		top, sel, total, rows, want int
	}{
		{0, 0, 20, 10, 0},
		{0, 9, 20, 10, 0},
		{0, 10, 20, 10, 1},
		{0, 12, 20, 10, 3},
		{3, 2, 20, 10, 2},
		{5, 15, 20, 10, 6},
		{0, 2, 5, 10, 0},
		{4, 1, 5, 10, 0},
		{0, 0, 0, 10, 0},
		{-3, 0, 5, 2, 0},
	} {
		if got := pickScroll(c.top, c.sel, c.total, c.rows); got != c.want {
			t.Errorf("pickScroll(%d, %d, %d, %d) = %d, want %d",
				c.top, c.sel, c.total, c.rows, got, c.want)
		}
	}
}

func TestPickRow(t *testing.T) {
	if got, want := pickRow("model", "pick one", false, 40), "  model "+dim("pick one"); got != want {
		t.Errorf("plain row = %q, want %q", got, want)
	}
	if got, want := pickRow("model", "pick one", true, 40), "› model "+dim("pick one"); got != want {
		t.Errorf("selected row = %q, want %q", got, want)
	}
	if got := pickRow("model", "", true, 40); got != "› model" {
		t.Errorf("no note = %q", got)
	}
	// A wide label that does not fit is cut to the width with an ellipsis.
	got := pickRow("漢字漢字漢字", "note", true, 11)
	if pickTestCols(got) > 11 {
		t.Errorf("wide row is %d columns, want at most 11: %q", pickTestCols(got), got)
	}
	if !strings.Contains(got, "…") {
		t.Errorf("wide row was not cut: %q", got)
	}
	if strings.Contains(got, "note") {
		t.Errorf("note should not remain on a cut label: %q", got)
	}
	// A note is cut to the remaining columns.
	got = pickRow("abc", "a very long note here", false, 12)
	if pickTestCols(got) > 12 {
		t.Errorf("cut note row is %d columns, want at most 12: %q", pickTestCols(got), got)
	}
}

func TestPickFrame(t *testing.T) {
	items := []pickItem{
		{"alpha", "first"},
		{"beta", "second"},
		{"gamma", "third"},
	}
	st := pickState{
		filter:  "a",
		matches: []int{0, 1, 2},
		sel:     1,
		top:     0,
	}
	lines := pickFrame("Pick one", items, st, 80)
	if len(lines) != 6 {
		t.Fatalf("frame has %d lines, want 6: %q", len(lines), lines)
	}
	if lines[0] != dim("Pick one") {
		t.Errorf("title = %q, want dim title", lines[0])
	}
	if lines[1] != "› a" {
		t.Errorf("prompt line = %q, want %q", lines[1], "› a")
	}
	if lines[2] != "  alpha "+dim("first") {
		t.Errorf("first row = %q", lines[2])
	}
	if lines[3] != "› beta "+dim("second") {
		t.Errorf("selected row = %q", lines[3])
	}
	if lines[4] != "  gamma "+dim("third") {
		t.Errorf("third row = %q", lines[4])
	}
	if !strings.Contains(lines[5], "2/3") || !strings.Contains(lines[5], "↑↓ move") {
		t.Errorf("footer = %q", lines[5])
	}

	// No matches: title, prompt and a 0/0 footer only.
	empty := pickFrame("Pick one", items, pickState{filter: "zzz"}, 80)
	if len(empty) != 3 {
		t.Fatalf("empty frame has %d lines, want 3: %q", len(empty), empty)
	}
	if !strings.Contains(empty[2], "0/0") {
		t.Errorf("empty footer = %q, want 0/0", empty[2])
	}

	// A window of ten rows shows the top rows and reports the full count.
	long := pickTestItems(15)
	matches := pickMatch(long, "")
	lines = pickFrame("Long", long, pickState{matches: matches, sel: 12, top: 3}, 80)
	if len(lines) != 2+10+1 {
		t.Fatalf("window frame has %d lines, want 13", len(lines))
	}
	if !strings.Contains(lines[2], "item-03") || !strings.Contains(lines[11], "item-12") {
		t.Errorf("window rows = %q .. %q, want item-03 .. item-12", lines[2], lines[11])
	}
	if strings.Contains(strings.Join(lines, "\n"), "item-02") ||
		strings.Contains(strings.Join(lines, "\n"), "item-13") {
		t.Errorf("window shows rows outside 3..12: %q", lines)
	}
	if !strings.Contains(lines[12], "13/15") {
		t.Errorf("window footer = %q, want 13/15", lines[12])
	}

	// Bounded rows: every line of a narrow frame with wide labels fits the width.
	wide := []pickItem{
		{"漢字漢字漢字", "a wide note"},
		{"ab漢字漢字", "another note"},
	}
	for _, width := range []int{6, 9, 12, 20} {
		st := pickState{filter: "漢", matches: []int{0, 1}, sel: 0}
		for i, line := range pickFrame("漢字題名", wide, st, width) {
			if cols := pickTestCols(line); cols > width {
				t.Errorf("width %d: line %d is %d columns: %q", width, i, cols, line)
			}
		}
	}
}

func TestPickOneSelectAndFilter(t *testing.T) {
	items := []pickItem{
		{"alpha", "first"},
		{"beta", "second"},
		{"gamma", "third"},
	}
	type tc struct {
		name  string
		input string
		index int
		ok    bool
	}
	for _, c := range []tc{
		{"two downs then enter", "\x1b[B\x1b[B\r", 2, true},
		{"filter to one item then enter", "gam\r", 2, true},
		{"filter with spaces matches terms", "am th\r", 2, true},
		{"backspace removes a filter rune", "gammx\x7f\r", 2, true},
		{"ctrl-u clears the filter", "zzz\x15\r", 0, true},
		{"enter with no matches does nothing", "zzz\r\x7f\x7f\x7f\r", 0, true},
		{"paste adds to the filter", "\x1b[200~gam\x1b[201~\r", 2, true},
		{"down stops at the end", "\x1b[B\x1b[B\x1b[B\x1b[B\r", 2, true},
		{"up stops at the start", "\x1b[A\r", 0, true},
		{"ctrl-n moves down", "\x0e\x0e\r", 2, true},
		{"ctrl-p moves up", "\x0e\x0e\x10\r", 1, true},
		{"page down moves by ten", "\x1b[6~\r", 2, true},
		{"esc cancels", "\x1b", 0, false},
		{"ctrl-c cancels", "\x03", 0, false},
		{"ctrl-d cancels", "\x04", 0, false},
		{"enter with no matches then esc cancels", "zzz\r\x1b", 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			idx, ok := pickOne(feedBytes(c.input), &out, "Pick one", items, 0, 80)
			if ok != c.ok || (ok && idx != c.index) {
				t.Errorf("got (%d, %v), want (%d, %v)", idx, ok, c.index, c.ok)
			}
			s := out.String()
			if !strings.Contains(s, "Pick one") || !strings.Contains(s, "↑↓ move") {
				t.Errorf("output missing the frame: %q", s)
			}
			if !strings.HasSuffix(s, "\x1b[1A\r") {
				t.Errorf("output did not erase the frame and return the cursor: %q", s)
			}
		})
	}
}

func TestPickOneArrowIsNotEsc(t *testing.T) {
	var out bytes.Buffer
	idx, ok := pickOne(feedBytes("\x1b[B\r"), &out, "Title", pickTestItems(3), 0, 80)
	if !ok || idx != 1 {
		t.Fatalf("down arrow: got (%d, %v), want (1, true)", idx, ok)
	}
	if !strings.Contains(out.String(), "2/3") {
		t.Errorf("down arrow was not seen as moving the selection: %q", out.String())
	}
	// Up arrow from a current item in the middle moves up one.
	out.Reset()
	idx, ok = pickOne(feedBytes("\x1b[A\r"), &out, "Title", pickTestItems(3), 2, 80)
	if !ok || idx != 1 {
		t.Errorf("up arrow: got (%d, %v), want (1, true)", idx, ok)
	}
}

func TestPickOneSelectionResetOnFilter(t *testing.T) {
	items := []pickItem{{"cat", ""}, {"bat", ""}, {"rat", ""}}
	var out bytes.Buffer
	idx, ok := pickOne(feedBytes("a\r"), &out, "Title", items, 2, 80)
	if !ok || idx != 0 {
		t.Errorf("filter change should select the first match: got (%d, %v), want (0, true)", idx, ok)
	}
}

func TestPickOneLongList(t *testing.T) {
	// Starting in the middle shows that item and scrolled window.
	var out bytes.Buffer
	idx, ok := pickOne(feedBytes("\r"), &out, "Title", pickTestItems(20), 12, 80)
	if !ok || idx != 12 {
		t.Fatalf("start at current: got (%d, %v), want (12, true)", idx, ok)
	}
	s := out.String()
	if !strings.Contains(s, "› item-12") {
		t.Errorf("selected current item not shown: %q", s)
	}
	if !strings.Contains(s, "13/20") {
		t.Errorf("footer missing 13/20: %q", s)
	}
	if strings.Contains(s, "item-02") {
		t.Errorf("window should start at item-03: %q", s)
	}

	// Moving down past the window scrolls it.
	out.Reset()
	idx, ok = pickOne(feedBytes(strings.Repeat("\x1b[B", 12)+"\r"), &out, "Title", pickTestItems(15), 0, 80)
	if !ok || idx != 12 {
		t.Fatalf("scroll down: got (%d, %v), want (12, true)", idx, ok)
	}
	s = out.String()
	if !strings.Contains(s, "item-12") || !strings.Contains(s, "13/15") {
		t.Errorf("scrolled frame missing item-12 or 13/15: %q", s)
	}

	// PageUp and PageDown move by ten and clamp.
	for _, c := range []struct {
		input string
		cur   int
		want  int
	}{
		{"\x1b[5~", 14, 4},
		{"\x1b[6~", 0, 10},
		{"\x1b[6~\x1b[6~", 0, 14},
	} {
		out.Reset()
		idx, ok := pickOne(feedBytes(c.input+"\r"), &out, "Title", pickTestItems(15), c.cur, 80)
		if !ok || idx != c.want {
			t.Errorf("paging %q from %d: got (%d, %v), want (%d, true)",
				c.input, c.cur, idx, ok, c.want)
		}
	}
}

func TestPickOneWideLabel(t *testing.T) {
	items := []pickItem{{"漢字漢字漢字", "wide note"}, {"plain", "note"}}
	var out bytes.Buffer
	idx, ok := pickOne(feedBytes("\r"), &out, "Pick", items, 0, 12)
	if !ok || idx != 0 {
		t.Fatalf("got (%d, %v), want (0, true)", idx, ok)
	}
	if !strings.Contains(out.String(), "…") {
		t.Errorf("wide label was not cut with an ellipsis: %q", out.String())
	}
}

func TestReadSecret(t *testing.T) {
	type tc struct {
		name   string
		input  string
		secret string
		want   string
		ok     bool
	}
	for _, c := range []tc{
		{"typed text", "abc\r", "abc", "abc", true},
		{"paste with trailing newline", "\x1b[200~sk-123\r\n\x1b[201~", "sk-123", "sk-123", true},
		{"paste without newline then enter", "\x1b[200~tok\x1b[201~\r", "tok", "tok", true},
		{"newline inside paste ends input", "\x1b[200~first\nsecond\x1b[201~", "first", "first", true},
		{"backspace removes one", "ab\x7fc\r", "ac", "ac", true},
		{"backspace whole rune", "é\x7f\r", "é", "", true},
		{"ctrl-u clears", "old\x15new\r", "new", "new", true},
		{"esc cancels", "abc\x1b", "abc", "", false},
		{"ctrl-c cancels", "abc\x03", "abc", "", false},
		{"ctrl-d cancels", "abc\x04", "abc", "", false},
		{"arrow is not esc", "\x1b[Da\r", "a", "a", true},
		{"result is trimmed", "  hi  \r", "hi", "hi", true},
		{"empty input", "\r", "", "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			got, ok := readSecret(feedBytes(c.input), &out, "API key: ")
			if got != c.want || ok != c.ok {
				t.Errorf("got (%q, %v), want (%q, %v)", got, ok, c.want, c.ok)
			}
			s := out.String()
			if !strings.HasPrefix(s, "API key: ") {
				t.Errorf("prompt not printed first: %q", s)
			}
			if !strings.HasSuffix(s, "\n") {
				t.Errorf("no newline after finishing: %q", s)
			}
			if c.secret != "" && strings.Contains(s, c.secret) {
				t.Errorf("output contains the secret %q: %q", c.secret, s)
			}
		})
	}
}

func TestReadSecretShowsBullets(t *testing.T) {
	var out bytes.Buffer
	got, ok := readSecret(feedBytes("abc\r"), &out, "Key: ")
	if !ok || got != "abc" {
		t.Fatalf("got (%q, %v), want (abc, true)", got, ok)
	}
	if !strings.Contains(out.String(), "•••") {
		t.Errorf("typed characters not shown as bullets: %q", out.String())
	}
	out.Reset()
	got, ok = readSecret(feedBytes("ab\x7fc\r"), &out, "Key: ")
	if !ok || got != "ac" {
		t.Errorf("got (%q, %v), want (ac, true)", got, ok)
	}
	if !strings.Contains(out.String(), "\b \b") {
		t.Errorf("backspace did not erase a bullet: %q", out.String())
	}
	// A cancelled input still writes a newline.
	out.Reset()
	if got, ok := readSecret(feedBytes("abc\x03"), &out, "Key: "); ok || got != "" {
		t.Errorf("cancel got (%q, %v)", got, ok)
	}
	if !strings.HasSuffix(out.String(), "\n") {
		t.Errorf("cancel did not write a newline: %q", out.String())
	}
}

func TestReadSecretLongKeys(t *testing.T) {
	secret := strings.Repeat("k", 200)
	var out bytes.Buffer
	got, ok := readSecret(feedBytes("\x1b[200~"+secret+"\r\n\x1b[201~"), &out, "Key: ")
	if !ok || got != secret {
		t.Fatalf("long paste: got len %d ok %v, want 200 true", len(got), ok)
	}
	s := out.String()
	if n := strings.Count(s, "•"); n != 16 {
		t.Errorf("long paste printed %d bullets, want 16", n)
	}
	if strings.Contains(s, secret) {
		t.Error("output contains the secret")
	}

	// Typing past sixteen characters keeps storing without printing more.
	long := strings.Repeat("abcdefghij", 2)
	out.Reset()
	got, ok = readSecret(feedBytes(long+"\r"), &out, "Key: ")
	if !ok || got != long {
		t.Fatalf("20 characters: got (%q, %v), want (20 chars, true)", got, ok)
	}
	if n := strings.Count(out.String(), "•"); n != 16 {
		t.Errorf("20 characters printed %d bullets, want 16", n)
	}
	if strings.Contains(out.String(), long) {
		t.Error("output contains the secret")
	}

	// Backspacing from twenty down to ten leaves ten visible bullets.
	out.Reset()
	got, ok = readSecret(feedBytes(long+strings.Repeat("\x7f", 10)+"\r"), &out, "Key: ")
	if !ok || got != long[:10] {
		t.Fatalf("backspace: got (%q, %v), want (%q, true)", got, ok, long[:10])
	}
	s = out.String()
	if visible := strings.Count(s, "•") - strings.Count(s, "\b \b"); visible != 10 {
		t.Errorf("visible bullets = %d, want 10: %q", visible, s)
	}
	if !strings.Contains(s, "\b \b") {
		t.Error("backspace did not erase a bullet")
	}
	if strings.Contains(s, long) || strings.Contains(s, long[:10]) {
		t.Error("output contains the secret")
	}

	// Ctrl-U after a long key clears the single bullet row.
	out.Reset()
	got, ok = readSecret(feedBytes(secret+"\x15ok\r"), &out, "Key: ")
	if !ok || got != "ok" {
		t.Errorf("ctrl-u after long key: got (%q, %v), want (ok, true)", got, ok)
	}
	if strings.Contains(out.String(), secret) {
		t.Error("output contains the secret")
	}
}

func TestReadSecretClosedInput(t *testing.T) {
	keys := make(chan byte)
	close(keys)
	var out bytes.Buffer
	if got, ok := readSecret(keys, &out, "Key: "); ok || got != "" {
		t.Errorf("closed input got (%q, %v), want cancel", got, ok)
	}
	if !strings.HasSuffix(out.String(), "\n") {
		t.Errorf("closed input did not write a newline: %q", out.String())
	}
}

func TestPickOneClosedInput(t *testing.T) {
	keys := make(chan byte)
	close(keys)
	var out bytes.Buffer
	if idx, ok := pickOne(keys, &out, "Title", pickTestItems(3), 0, 80); ok || idx != 0 {
		t.Errorf("closed input got (%d, %v), want cancel", idx, ok)
	}
	if !strings.HasSuffix(out.String(), "\x1b[1A\r") {
		t.Errorf("closed input did not erase the frame: %q", out.String())
	}
}
