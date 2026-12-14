package main

import (
	"encoding/json"
	"fmt"
	"os"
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
	label   string
	start   time.Time
	frame   int
	stop    chan struct{}
	stopped bool
}

var (
	status      *statusLine
	statusDrawn bool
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
	s := &statusLine{label: label, start: time.Now(), stop: make(chan struct{})}
	status = s
	s.drawLocked()
	go s.loop()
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
			if s.stopped {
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
	fmt.Fprintf(os.Stderr, "\x1b[2m%s %s %.1fs\x1b[0m",
		spinnerFrames[s.frame%len(spinnerFrames)], s.label, time.Since(s.start).Seconds())
	s.frame++
	statusDrawn = true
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
		status.stopped = true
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
		fmt.Fprint(os.Stderr, "\x1b[0m")
		reasoning = false
		endedNL = false
		needNLLocked()
	}
	out := s
	if stdoutTTY {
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
		fmt.Fprint(os.Stderr, "\x1b[2m")
		reasoning = true
	}
	fmt.Fprint(os.Stderr, s)
	endedNL = strings.HasSuffix(s, "\n")
}

// uiStepEnd ends one streamed model response; final means it had no tool calls.
func uiStepEnd(final bool) {
	uiMu.Lock()
	defer uiMu.Unlock()
	stopStatusLocked()
	if reasoning {
		fmt.Fprint(os.Stderr, "\x1b[0m")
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

// uiUsage prints the footer line of a run.
func uiUsage(tot usage, steps int, d time.Duration) {
	uiMu.Lock()
	defer uiMu.Unlock()
	stopStatusLocked()
	needNLLocked()
	fmt.Fprintln(os.Stderr, footerLine(tot, steps, d))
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

// footerLine is the dim summary printed after a run.
func footerLine(tot usage, steps int, d time.Duration) string {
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
	fmt.Fprintf(&b, " · %.1fs]", d.Seconds())
	return "\x1b[2m" + b.String() + "\x1b[0m"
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

// lineCount counts the lines of s, not counting a final newline.
func lineCount(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n") + 1
	if strings.HasSuffix(s, "\n") {
		n--
	}
	return n
}

// splitLines splits s into lines, ignoring a final newline; empty text has no lines.
func splitLines(s string) []string {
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

// callHeader is the header of a tool call: a cyan dot and the name, then a summary.
func callHeader(c call, width int) string {
	args, ok := argMap(c)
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
		lines := strings.Split(script, "\n")
		summary = lines[0]
		if n := len(lines) - 1; n > 0 {
			extra = fmt.Sprintf(" (+%d lines)", n)
		}
	case c.name == "read":
		summary = str(args, "path")
		if v, found := args["offset"]; found {
			summary += ":" + numberText(v)
		}
	case c.name == "write":
		summary = str(args, "path")
		extra = fmt.Sprintf(" (%d lines)", lineCount(str(args, "content")))
	case c.name == "edit":
		summary = str(args, "path")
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
	if first := idx[from]; first > 0 {
		out = append(out, dim(fmt.Sprintf("… %d lines above", first)))
	}
	for _, i := range idx[from:] {
		out = append(out, dim(cutWidth(lines[i], width)))
	}
	return out
}

// diffPreview shows an edit as red "-" lines of old and green "+" lines of new,
// leaving out the lines that are equal at the start and at the end of both.
func diffPreview(old, new string, width int) []string {
	ol, nl := splitLines(old), splitLines(new)
	p := 0
	for p < len(ol) && p < len(nl) && ol[p] == nl[p] {
		p++
	}
	s := 0
	for s < len(ol)-p && s < len(nl)-p && ol[len(ol)-1-s] == nl[len(nl)-1-s] {
		s++
	}
	var out []string
	for _, l := range ol[p : len(ol)-s] {
		out = append(out, red("- "+cutWidth(l, width-2)))
	}
	for _, l := range nl[p : len(nl)-s] {
		out = append(out, green("+ "+cutWidth(l, width-2)))
	}
	if len(out) > 16 {
		n := len(out) - 16
		out = append(out[:16], dim(fmt.Sprintf("… %d more lines", n)))
	}
	return out
}

// resultPreview is the preview of a tool result below its header; "" means nothing to show.
func resultPreview(c call, res string, width int) string {
	lines := splitLines(res)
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
		out = []string{dim(fmt.Sprintf("%d lines", lineCount(res)))}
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

// Markdown states of mdRender.
const (
	mdStart      = iota // outside a fence, at the start of a line
	mdLine              // outside a fence, in a line
	mdHeading           // in a heading line
	mdFenceOpen         // a fence line, printed dim
	mdFenceStart        // inside a fence, at the start of a line
	mdFenceBody         // inside a fence, in a content line
	mdFenceClose        // the closing fence line
)

// mdRender is a streaming Markdown renderer for answer text on a terminal.
type mdRender struct {
	buf       string
	state     int
	indented  bool // the current line started with indentation
	bold      bool
	code      bool
	fenceCyan bool // the cyan style of fence content is open
}

// md renders the answer text while it streams, when stdout is a terminal.
var md mdRender

// feed adds a chunk and returns the text that can be printed now.
func (m *mdRender) feed(chunk string) string {
	m.buf += chunk
	return m.run(false)
}

// flush ends the answer: it returns what is still held back and resets all styles.
func (m *mdRender) flush() string {
	out := m.run(true)
	if m.bold || m.code || m.fenceCyan {
		out += "\x1b[0m"
	}
	*m = mdRender{}
	return out
}

// run renders as much of the buffer as is unambiguous; eof means the input ends.
func (m *mdRender) run(eof bool) string {
	var b strings.Builder
	for {
		switch m.state {
		case mdStart:
			for len(m.buf) > 0 && (m.buf[0] == ' ' || m.buf[0] == '\t') {
				b.WriteByte(m.buf[0])
				m.buf = m.buf[1:]
				m.indented = true
			}
			if m.buf == "" {
				return b.String()
			}
			c := m.buf[0]
			switch {
			case c == '#' && !m.indented:
				n := 0
				for n < len(m.buf) && m.buf[n] == '#' {
					n++
				}
				if n > 6 {
					m.state = mdLine
					continue
				}
				if n == len(m.buf) {
					if !eof {
						return b.String() // could still become a heading
					}
					m.state = mdLine
					continue
				}
				if m.buf[n] != ' ' {
					m.state = mdLine
					continue
				}
				m.bold = true
				b.WriteString("\x1b[1m")
				m.buf = m.buf[n+1:]
				m.state = mdHeading
			case c == '-' || c == '*':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				if len(m.buf) >= 2 && m.buf[1] == ' ' {
					b.WriteString("• ")
					m.buf = m.buf[2:]
				}
				m.state = mdLine
			case c == '`' && !m.indented:
				n := 0
				for n < len(m.buf) && m.buf[n] == '`' {
					n++
				}
				switch {
				case n >= 3:
					m.state = mdFenceOpen
				case n == len(m.buf) && !eof:
					return b.String()
				default:
					m.state = mdLine
				}
			default:
				m.state = mdLine
			}
		case mdLine:
			if m.buf == "" {
				return b.String()
			}
			switch m.buf[0] {
			case '\n':
				if m.bold || m.code {
					b.WriteString("\x1b[0m")
					m.bold, m.code = false, false
				}
				b.WriteByte('\n')
				m.buf = m.buf[1:]
				m.state = mdStart
				m.indented = false
			case '*':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				if len(m.buf) >= 2 && m.buf[1] == '*' {
					m.buf = m.buf[2:]
					m.toggleBold(&b)
				} else {
					b.WriteByte('*')
					m.buf = m.buf[1:]
				}
			case '`':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				m.buf = m.buf[1:]
				m.toggleCode(&b)
			default:
				b.WriteByte(m.buf[0])
				m.buf = m.buf[1:]
			}
		case mdHeading:
			i := strings.IndexByte(m.buf, '\n')
			if i < 0 {
				b.WriteString(m.buf)
				m.buf = ""
				return b.String()
			}
			b.WriteString(m.buf[:i])
			b.WriteString("\x1b[0m\n")
			m.bold = false
			m.buf = m.buf[i+1:]
			m.state = mdStart
			m.indented = false
		case mdFenceOpen, mdFenceClose:
			i := strings.IndexByte(m.buf, '\n')
			if i < 0 && !eof {
				return b.String()
			}
			line := m.buf
			if i >= 0 {
				line = m.buf[:i]
				m.buf = m.buf[i+1:]
			} else {
				m.buf = ""
			}
			b.WriteString("\x1b[2m" + line + "\x1b[0m")
			if i >= 0 {
				b.WriteByte('\n')
			}
			if m.state == mdFenceOpen {
				m.state = mdFenceStart
			} else {
				m.state = mdStart
				m.indented = false
			}
		case mdFenceStart:
			if m.buf == "" {
				return b.String()
			}
			if len(m.buf) < 3 && strings.HasPrefix("```", m.buf) && !eof {
				return b.String()
			}
			if strings.HasPrefix(m.buf, "```") {
				m.state = mdFenceClose
			} else {
				m.state = mdFenceBody
			}
		case mdFenceBody:
			if !m.fenceCyan {
				b.WriteString("\x1b[36m")
				m.fenceCyan = true
			}
			i := strings.IndexByte(m.buf, '\n')
			if i < 0 {
				b.WriteString(m.buf)
				m.buf = ""
				return b.String()
			}
			b.WriteString(m.buf[:i])
			b.WriteString("\x1b[0m\n")
			m.fenceCyan = false
			m.buf = m.buf[i+1:]
			m.state = mdFenceStart
		}
	}
}

// toggleBold flips bold and writes the escape sequence it needs.
func (m *mdRender) toggleBold(b *strings.Builder) {
	m.bold = !m.bold
	if m.bold {
		b.WriteString("\x1b[1m")
	} else {
		m.restyle(b)
	}
}

// toggleCode flips the cyan code style and writes the escape sequence it needs.
func (m *mdRender) toggleCode(b *strings.Builder) {
	m.code = !m.code
	if m.code {
		b.WriteString("\x1b[36m")
	} else {
		m.restyle(b)
	}
}

// restyle clears all styles and turns the ones that are still active back on.
func (m *mdRender) restyle(b *strings.Builder) {
	b.WriteString("\x1b[0m")
	if m.bold {
		b.WriteString("\x1b[1m")
	}
	if m.code {
		b.WriteString("\x1b[36m")
	}
}
