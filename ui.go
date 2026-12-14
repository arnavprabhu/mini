package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// endedNL records whether the last thing printed (stdout or stderr) ended with a newline.
var endedNL = true

// needNL prints a single newline if the last output did not end with one. Never a blank line.
func needNL() {
	if !endedNL {
		fmt.Fprint(os.Stderr, "\n")
		endedNL = true
	}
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
