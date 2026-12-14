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

// uiReason prints a chunk of reasoning, dim, on stderr.
func uiReason(s string) {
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
	showCallLine(c)
}

// uiResult prints a preview of a tool result.
func uiResult(c call, res string) {
	showCallResult(res)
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
