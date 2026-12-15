package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// endedNL records whether the last thing printed (stdout or stderr) ended with a newline.
var endedNL = true

// reasoning is true while dim reasoning text is being printed.
var reasoning bool

// showReasoning is on with MINI_THINK=1; otherwise reasoning is hidden.
var showReasoning = setting("MINI_THINK", "") == "1"

// answerSeen and answerNL describe the answer text of the current step: whether any
// arrived, and whether the last chunk ended with a newline.
var answerSeen, answerNL = false, true

// uiMu guards every write made by this file: the status line is drawn from its own goroutine.
var uiMu sync.Mutex

// spinnerFrames are the frames of the status line spinner.
var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// statusLine is the live "spinner label elapsed" line at the bottom of stderr.
type statusLine struct {
	label string
	start time.Time
	frame int
	width int
	stop  chan struct{}
}

var (
	status      *statusLine
	statusDrawn bool
	statusNote  string // text typed for the next prompt, shown at the end of the status line
)

// needNL prints a single newline if the last output did not end with one. Never a blank line.
func needNL() {
	uiMu.Lock()
	defer uiMu.Unlock()
	needNLLocked()
}

// needNLLocked is needNL for callers that already hold uiMu.
func needNLLocked() {
	clearStatusLocked()
	if !endedNL {
		fmt.Fprint(os.Stderr, "\n")
		endedNL = true
	}
}

// uiWait shows that a slow operation started, changes its label, or ends it when label is "".
func uiWait(label string) {
	if !stderrTTY {
		return
	}
	uiMu.Lock()
	defer uiMu.Unlock()
	if label == "" {
		stopStatusLocked()
		return
	}
	if status != nil {
		status.label = label
		status.drawLocked()
		return
	}
	s := &statusLine{label: label, start: time.Now(), width: uiWidth(), stop: make(chan struct{})}
	status = s
	s.drawLocked()
	go s.loop()
}

// uiNote stores the text typed for the next prompt; the status line shows it
// after "next:". It never starts or stops the status line by itself.
func uiNote(text string) {
	uiMu.Lock()
	defer uiMu.Unlock()
	statusNote = text
}

// loop redraws the status line every 100 ms until it is stopped.
func (s *statusLine) loop() {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			uiMu.Lock()
			if status != s {
				uiMu.Unlock()
				return
			}
			s.drawLocked()
			uiMu.Unlock()
		}
	}
}

// drawLocked draws the status line again. uiMu must be held.
func (s *statusLine) drawLocked() {
	if statusDrawn {
		fmt.Fprint(os.Stderr, "\r\x1b[K")
	} else if !endedNL {
		return // never draw over text that did not end with a newline
	}
	line := statusLineText(spinnerFrames[s.frame%len(spinnerFrames)], s.label, time.Since(s.start), statusNote, s.width)
	fmt.Fprintf(os.Stderr, "\x1b[2m%s\x1b[0m", line)
	s.frame++
	statusDrawn = true
}

// statusLineText is one whole status line: spinner frame, label, elapsed time
// and the text typed for the next prompt, cut to width display columns.
func statusLineText(frame, label string, elapsed time.Duration, note string, width int) string {
	s := fmt.Sprintf("%s %s %.1fs", frame, label, elapsed.Seconds())
	if note != "" {
		s += " · next: " + strings.ReplaceAll(note, "\n", "⏎")
	}
	return cutCols(s, width)
}

// cutCols cuts s to at most n display columns, the ellipsis included.
func cutCols(s string, n int) string {
	if n <= 0 {
		return ""
	}
	col := 0
	for _, r := range s {
		col += edWidth(r)
	}
	if col <= n {
		return s
	}
	var b strings.Builder
	col = 0
	for _, r := range s {
		w := edWidth(r)
		if col+w > n-1 {
			break
		}
		b.WriteRune(r)
		col += w
	}
	b.WriteString("…")
	return b.String()
}

// clearStatusLocked erases the status line but keeps it running. uiMu must be held.
func clearStatusLocked() {
	if statusDrawn {
		fmt.Fprint(os.Stderr, "\r\x1b[K")
		statusDrawn = false
	}
}

// stopStatusLocked erases the status line and ends its goroutine. uiMu must be held.
func stopStatusLocked() {
	clearStatusLocked()
	if status != nil {
		close(status.stop)
		status = nil
	}
}

// uiText prints a chunk of answer text on stdout.
func uiText(s string) {
	uiMu.Lock()
	defer uiMu.Unlock()
	stopStatusLocked() // the first answer text ends the status line
	if reasoning {
		if stderrTTY {
			if out := mdReason.flush(); out != "" {
				fmt.Fprint(os.Stderr, out)
			}
		} else {
			fmt.Fprint(os.Stderr, "\x1b[0m")
		}
		reasoning = false
		endedNL = false
		needNLLocked()
	}
	out := s
	if stdoutTTY {
		if md.width == 0 {
			md.width = uiWidth() // set once, when the answer starts
		}
		out = md.feed(s)
	}
	if s != "" {
		answerSeen = true
	}
	if out != "" {
		fmt.Print(out)
		endedNL = strings.HasSuffix(out, "\n")
		answerNL = endedNL
	}
}

// uiReason prints a chunk of reasoning, dim, on stderr, unless reasoning is hidden.
func uiReason(s string) {
	if !showReasoning {
		return
	}
	uiMu.Lock()
	defer uiMu.Unlock()
	clearStatusLocked() // reasoning does not end the status line
	if !reasoning {
		needNLLocked()
		if stderrTTY {
			mdReason = mdRender{width: uiWidth(), base: "\x1b[2m"}
		} else {
			fmt.Fprint(os.Stderr, "\x1b[2m")
		}
		reasoning = true
	}
	out := s
	if stderrTTY {
		out = mdReason.feed(s)
	}
	if out != "" {
		fmt.Fprint(os.Stderr, out)
		endedNL = strings.HasSuffix(out, "\n")
	}
}

// uiStepEnd ends one streamed model response; final means it had no tool calls.
func uiStepEnd(final bool) {
	uiMu.Lock()
	defer uiMu.Unlock()
	stopStatusLocked()
	if reasoning {
		if stderrTTY {
			if out := mdReason.flush(); out != "" {
				fmt.Fprint(os.Stderr, out)
			}
		} else {
			fmt.Fprint(os.Stderr, "\x1b[0m")
		}
		reasoning = false
		endedNL = false
	}
	if stdoutTTY {
		if out := md.flush(); out != "" {
			fmt.Print(out)
			endedNL = strings.HasSuffix(out, "\n")
			answerSeen = true
			answerNL = endedNL
		}
	}
	if final && answerSeen && !answerNL {
		fmt.Print("\n")
		endedNL = true
	}
	answerSeen, answerNL = false, true
}

// uiCall prints the header line of a tool call.
func uiCall(c call) {
	uiMu.Lock()
	defer uiMu.Unlock()
	stopStatusLocked()
	needNLLocked()
	fmt.Fprintln(os.Stderr, callHeader(c, uiWidth()))
	endedNL = true
}

// uiResult prints a preview of a tool result.
func uiResult(c call, res string) {
	uiMu.Lock()
	defer uiMu.Unlock()
	stopStatusLocked()
	s := resultPreview(c, res, uiWidth())
	if s == "" {
		return
	}
	needNLLocked()
	fmt.Fprintln(os.Stderr, s)
	endedNL = true
}

// uiOut prints text the user asked to see, such as the output of a ! command.
func uiOut(s string) {
	uiMu.Lock()
	defer uiMu.Unlock()
	stopStatusLocked()
	if s == "" {
		return
	}
	needNLLocked()
	fmt.Print(s)
	if !strings.HasSuffix(s, "\n") {
		fmt.Print("\n")
	}
	endedNL = true
}

// uiUsage prints the footer line of a run.
func uiUsage(tot usage, steps int, d time.Duration) {
	uiMu.Lock()
	defer uiMu.Unlock()
	stopStatusLocked()
	needNLLocked()
	fmt.Fprintln(os.Stderr, footerLine(tot, steps, d, uiWidth()))
	endedNL = true
}

// fmtCount formats a count for the footer: 999, 12.3k, 1.2M.
func fmtCount(n int) string {
	switch {
	case n >= 1000000:
		return fmt.Sprintf("%.1fM", float64(n)/1000000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return strconv.Itoa(n)
}

// footerLine is the dim summary printed after a run, cut to the width.
func footerLine(tot usage, steps int, d time.Duration, width int) string {
	word := "steps"
	if steps == 1 {
		word = "step"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[%d %s · %s in", steps, word, fmtCount(tot.prompt))
	if tot.cached > 0 {
		fmt.Fprintf(&b, " (%s cached)", fmtCount(tot.cached))
	}
	fmt.Fprintf(&b, " · %s out", fmtCount(tot.completion))
	if tot.cost > 0 {
		fmt.Fprintf(&b, " · $%.4f", tot.cost)
	}
	if tot.last > 0 {
		lim := contextLimit()
		pct := (tot.last * 100) / lim
		if pct >= 80 {
			fmt.Fprintf(&b, " · ctx %d%% (near compact)", pct)
		} else {
			fmt.Fprintf(&b, " · ctx %d%%", pct)
		}
	}
	fmt.Fprintf(&b, " · %.1fs]", d.Seconds())
	return dim(cutWidth(b.String(), width))
}

// isTerminal reports whether f is a terminal (a character device).
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// stdoutTTY and stderrTTY decide the display mode once at startup: answer text is
// rendered only on a terminal, and the status line needs one on stderr.
var (
	stdoutTTY = isTerminal(os.Stdout)
	stderrTTY = isTerminal(os.Stderr)
)

// uiWidth is the width for display lines: the terminal only when stderr is one, else 100.
func uiWidth() int {
	if stderrTTY {
		return termWidth()
	}
	return 100
}

// dim, red and green wrap one piece of text in a style.
func dim(s string) string   { return "\x1b[2m" + s + "\x1b[0m" }
func red(s string) string   { return "\x1b[31m" + s + "\x1b[0m" }
func green(s string) string { return "\x1b[32m" + s + "\x1b[0m" }

// cutWidth returns s cut to at most n runes, the ellipsis included.
func cutWidth(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// oneLine joins the lines of s into one line with spaces.
func oneLine(s string) string {
	return strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", " ")
}

// textLines splits s into lines, ignoring a final newline; empty text has no lines.
func textLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimRight(s, "\n"), "\n")
}

// argMap parses the JSON arguments of a call; ok is false when they are not valid JSON.
func argMap(c call) (map[string]any, bool) {
	var a map[string]any
	if json.Unmarshal([]byte(c.arguments), &a) != nil {
		return nil, false
	}
	return a, true
}

// numberText formats a JSON number argument.
func numberText(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.Itoa(int(f))
	}
	return fmt.Sprint(v)
}

// shortPath shows an absolute path relative to the working directory, or from
// the home directory; any other path, and a relative one, is unchanged.
func shortPath(path, cwd, home string) string {
	if path == "" || !filepath.IsAbs(path) {
		return path
	}
	path = filepath.Clean(path)
	parent := ".." + string(filepath.Separator)
	if cwd != "" {
		if rel, err := filepath.Rel(filepath.Clean(cwd), path); err == nil && rel != ".." && !strings.HasPrefix(rel, parent) {
			return rel
		}
	}
	if home != "" {
		if rel, err := filepath.Rel(filepath.Clean(home), path); err == nil && rel != ".." && !strings.HasPrefix(rel, parent) {
			return filepath.Join("~", rel)
		}
	}
	return path
}

// stripCD hides a leading "cd <working directory> && " from a script.
func stripCD(script, cwd string) string {
	if cwd == "" {
		return script
	}
	prefix := "cd " + cwd + " && "
	if strings.HasPrefix(script, prefix) {
		return script[len(prefix):]
	}
	return script
}

// callHeader is the header of a tool call: a cyan dot and the name, then a summary.
func callHeader(c call, width int) string {
	args, ok := argMap(c)
	cwd, _ := os.Getwd()
	home := homeDir()
	summary, extra := "", ""
	switch {
	case !ok:
		summary = oneLine(c.arguments)
	case c.name == "bash" || c.name == "code":
		script := str(args, "script")
		if c.name == "bash" {
			if v, found := args["command"]; found {
				script = fmt.Sprint(v)
			} else {
				script = str(args, "cmd") // older name of the parameter
			}
		}
		script = stripCD(script, cwd)
		lines := strings.Split(script, "\n")
		summary = lines[0]
		if n := len(lines) - 1; n > 0 {
			extra = fmt.Sprintf(" (+%d lines)", n)
		}
	case c.name == "read":
		summary = shortPath(str(args, "path"), cwd, home)
		if v, found := args["offset"]; found {
			summary += ":" + numberText(v)
		}
	case c.name == "write":
		summary = shortPath(str(args, "path"), cwd, home)
		n := len(textLines(str(args, "content")))
		word := "lines"
		if n == 1 {
			word = "line"
		}
		extra = fmt.Sprintf(" (%d %s)", n, word)
	case c.name == "edit":
		summary = shortPath(str(args, "path"), cwd, home)
	case c.name == "grep":
		summary = str(args, "pattern")
		if p := str(args, "path"); p != "" {
			extra = " (" + shortPath(p, cwd, home) + ")"
		}
	case c.name == "glob":
		summary = str(args, "pattern")
		if p := str(args, "path"); p != "" {
			extra = " (" + shortPath(p, cwd, home) + ")"
		}
	case c.name == "agent":
		summary = oneLine(str(args, "prompt"))
		if ro, _ := args["read_only"].(bool); ro {
			extra = " (read-only)"
		}
	case c.name == "search":
		summary = str(args, "query")
	case c.name == "fetch":
		summary = str(args, "url")
	default:
		summary = oneLine(c.arguments)
	}
	room := width - len([]rune("● "+c.name+" ")) - len([]rune(extra))
	line := "\x1b[36m● " + c.name + "\x1b[0m " + cutWidth(summary, room)
	if extra != "" {
		line += dim(extra)
	}
	return line
}

// tailPreview shows the last n non-empty lines, dim, preceded by the count above them.
func tailPreview(lines []string, n, width int) []string {
	var idx []int
	for i, l := range lines {
		if strings.TrimSpace(l) != "" {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return nil
	}
	from := 0
	if len(idx) > n {
		from = len(idx) - n
	}
	var out []string
	if from > 0 {
		word := "lines"
		if from == 1 {
			word = "line"
		}
		out = append(out, dim(fmt.Sprintf("… %d %s above", from, word)))
	}
	for _, i := range idx[from:] {
		out = append(out, dim(cutWidth(lines[i], width)))
	}
	return out
}

// diffLine is one display line of an edit diff: kind is " " (unchanged),
// "-" (removed), "+" (added) or "…" (a run of unchanged lines left out).
type diffLine struct {
	kind string
	text string
}

// diffMaxLines caps each side of a diff; above it the simple method is used.
const diffMaxLines = 400

// lcsTable is the longest common subsequence lengths of the line slices a and b.
func lcsTable(a, b []string) [][]int {
	dp := make([][]int, len(a)+1)
	for i := range dp {
		dp[i] = make([]int, len(b)+1)
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			switch {
			case a[i-1] == b[j-1]:
				dp[i][j] = dp[i-1][j-1] + 1
			case dp[i-1][j] >= dp[i][j-1]:
				dp[i][j] = dp[i-1][j]
			default:
				dp[i][j] = dp[i][j-1]
			}
		}
	}
	return dp
}

// simpleDiff is the old method: the equal lines at the start and at the end
// are left out and everything between them is removed and added.
func simpleDiff(a, b []string) []diffLine {
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	s := 0
	for s < len(a)-p && s < len(b)-p && a[len(a)-1-s] == b[len(b)-1-s] {
		s++
	}
	var out []diffLine
	for _, l := range a[p : len(a)-s] {
		out = append(out, diffLine{"-", l})
	}
	for _, l := range b[p : len(b)-s] {
		out = append(out, diffLine{"+", l})
	}
	return out
}

// contextDiff keeps at most one unchanged line on each side of a change and
// turns a longer unchanged run into one '…' line.
func contextDiff(ops []diffLine) []diffLine {
	var out []diffLine
	for i := 0; i < len(ops); {
		if ops[i].kind != " " {
			out = append(out, ops[i])
			i++
			continue
		}
		j := i
		for j < len(ops) && ops[j].kind == " " {
			j++
		}
		n := j - i
		before, after := i > 0, j < len(ops)
		switch {
		case !before && !after: // nothing but unchanged lines
		case before && after:
			if n <= 2 {
				out = append(out, ops[i:j]...)
			} else {
				out = append(out, ops[i], diffLine{"…", ""}, ops[j-1])
			}
		case after: // the start of the text
			if n > 1 {
				out = append(out, diffLine{"…", ""})
			}
			out = append(out, ops[j-1])
		case before: // the end of the text
			out = append(out, ops[i])
			if n > 1 {
				out = append(out, diffLine{"…", ""})
			}
		}
		i = j
	}
	return out
}

// trimContext drops a leading or trailing '…' line: at the very start or end
// of a diff it only says that unchanged text continues, which is already clear.
func trimContext(ops []diffLine) []diffLine {
	if len(ops) > 0 && ops[0].kind == "…" {
		ops = ops[1:]
	}
	if len(ops) > 0 && ops[len(ops)-1].kind == "…" {
		ops = ops[:len(ops)-1]
	}
	return ops
}

// lineDiff is the diff between two texts as display lines, before colouring:
// a line diff by longest common subsequence, with one unchanged line kept on
// each side of a change. Above diffMaxLines lines per side it falls back to the
// simple method.
func lineDiff(old, new string) []diffLine {
	a, b := textLines(old), textLines(new)
	if len(a) > diffMaxLines || len(b) > diffMaxLines {
		return simpleDiff(a, b)
	}
	dp := lcsTable(a, b)
	var ops []diffLine
	for i, j := len(a), len(b); i > 0 || j > 0; {
		switch {
		case i > 0 && j > 0 && a[i-1] == b[j-1]:
			ops = append(ops, diffLine{" ", a[i-1]})
			i--
			j--
		case j > 0 && (i == 0 || dp[i][j-1] >= dp[i-1][j]):
			ops = append(ops, diffLine{"+", b[j-1]})
			j--
		default:
			ops = append(ops, diffLine{"-", a[i-1]})
			i--
		}
	}
	for l, r := 0, len(ops)-1; l < r; l, r = l+1, r-1 {
		ops[l], ops[r] = ops[r], ops[l]
	}
	return trimContext(contextDiff(ops))
}

// diffPreview shows an edit as coloured display lines, cut to the width:
// removed lines red, added lines green, unchanged lines dim.
func diffPreview(old, new string, width int) []string {
	var out []string
	for _, l := range lineDiff(old, new) {
		switch l.kind {
		case "-":
			out = append(out, red("- "+cutWidth(l.text, width-2)))
		case "+":
			out = append(out, green("+ "+cutWidth(l.text, width-2)))
		case "…":
			out = append(out, dim("…"))
		default:
			out = append(out, dim("  "+cutWidth(l.text, width-2)))
		}
	}
	if len(out) > 16 {
		n := len(out) - 16
		out = append(out[:16], dim(fmt.Sprintf("… %d more lines", n)))
	}
	return out
}

// resultPreview is the preview of a tool result below its header; "" means nothing to show.
func resultPreview(c call, res string, width int) string {
	lines := textLines(res)
	var out []string
	switch {
	case strings.HasPrefix(res, "error:"):
		for i, l := range lines {
			if i == 3 {
				break
			}
			out = append(out, red(cutWidth(l, width)))
		}
	case c.name == "edit":
		args, _ := argMap(c)
		out = diffPreview(str(args, "old"), str(args, "new"), width)
	case c.name == "write":
		if len(lines) > 0 {
			out = []string{dim(cutWidth(lines[0], width))}
		}
	case c.name == "read":
		out = []string{dim(fmt.Sprintf("%d lines", len(textLines(res))))}
	case c.name == "grep", c.name == "glob":
		out = tailPreview(lines, 5, width)
	case c.name == "agent":
		out = tailPreview(lines, 3, width)
	case c.name == "bash" || c.name == "code":
		out = tailPreview(lines, 5, width)
	case c.name == "search":
		for _, l := range lines {
			if len(out) == 3 {
				break
			}
			if len(l) > 0 && l[0] >= '0' && l[0] <= '9' && strings.Contains(l, ". ") {
				out = append(out, dim(cutWidth(l, width)))
			}
		}
	case c.name == "fetch":
		for _, l := range lines {
			if strings.TrimSpace(l) != "" {
				out = append(out, dim(cutWidth(fmt.Sprintf("%s (%d chars)", l, len([]rune(res))), width)))
				break
			}
		}
	}
	return strings.Join(out, "\n")
}
