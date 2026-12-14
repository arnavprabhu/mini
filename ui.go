package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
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

// needNL prints a single newline if the last output did not end with one. Never a blank line.
func needNL() {
	if !endedNL {
		fmt.Fprint(os.Stderr, "\n")
		endedNL = true
	}
}

// uiWait shows that a slow operation started, or that it ended when label is "".
// The stage 0 version prints nothing.
func uiWait(label string) {}

// uiText prints a chunk of answer text on stdout.
func uiText(s string) {
	if reasoning {
		fmt.Fprint(os.Stderr, "\x1b[0m")
		reasoning = false
		endedNL = false
		needNL()
	}
	fmt.Print(s)
	endedNL = strings.HasSuffix(s, "\n")
	answerSeen, answerNL = true, endedNL
}

// uiReason prints a chunk of reasoning, dim, on stderr, unless reasoning is hidden.
func uiReason(s string) {
	if !showReasoning {
		return
	}
	if !reasoning {
		needNL()
		fmt.Fprint(os.Stderr, "\x1b[2m")
		reasoning = true
	}
	fmt.Fprint(os.Stderr, s)
	endedNL = strings.HasSuffix(s, "\n")
}

// uiStepEnd ends one streamed model response; final means it had no tool calls.
func uiStepEnd(final bool) {
	if reasoning {
		fmt.Fprint(os.Stderr, "\x1b[0m")
		reasoning = false
		endedNL = false
	}
	if final && answerSeen && !answerNL {
		fmt.Print("\n")
		endedNL = true
	}
	answerSeen, answerNL = false, true
}

// uiCall prints the header line of a tool call.
func uiCall(c call) {
	needNL()
	fmt.Fprintln(os.Stderr, callHeader(c, uiWidth()))
	endedNL = true
}

// uiResult prints a preview of a tool result.
func uiResult(c call, res string) {
	s := resultPreview(c, res, uiWidth())
	if s == "" {
		return
	}
	needNL()
	fmt.Fprintln(os.Stderr, s)
	endedNL = true
}

// uiUsage prints the footer line of a run.
func uiUsage(tot usage, steps int, d time.Duration) {
	needNL()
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

// stderrTTY decides whether display lines can use the terminal width.
var stderrTTY = isTerminal(os.Stderr)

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
