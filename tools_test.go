package main

import (
	"strings"
	"testing"
)

func TestCheckArgs(t *testing.T) {
	bash := *findTool("bash")
	cases := []struct {
		name string
		tool tool
		args map[string]any
		want string
	}{
		{"ok", bash, map[string]any{"command": "ls"}, ""},
		{"ok with timeout", bash, map[string]any{"command": "ls", "timeout": float64(3)}, ""},
		{"timeout as digits", bash, map[string]any{"command": "ls", "timeout": "3"}, ""},
		{"unknown", bash, map[string]any{"command": "ls", "cmd": "x"},
			`unknown parameter "cmd" for bash; parameters are: command, [timeout]`},
		{"missing", bash, map[string]any{},
			`missing required parameter "command" for bash; parameters are: command, [timeout]`},
		{"empty", bash, map[string]any{"command": ""},
			`missing required parameter "command" for bash; parameters are: command, [timeout]`},
		{"wrong string type", bash, map[string]any{"command": float64(1)},
			`parameter "command" of bash must be a string`},
		{"wrong integer type", bash, map[string]any{"command": "ls", "timeout": "x"},
			`parameter "timeout" of bash must be an integer`},
		{"fractional integer", bash, map[string]any{"command": "ls", "timeout": 1.5},
			`parameter "timeout" of bash must be an integer`},
		{"wrong boolean type", *findTool("edit"), map[string]any{"path": "p", "old": "o", "new": "n", "all": "yes"},
			`parameter "all" of edit must be a boolean`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := checkArgs(c.tool, c.args); got != c.want {
				t.Errorf("got %q want %q", got, c.want)
			}
		})
	}
	if got := checkArgs(*findTool("write"), map[string]any{"path": "p", "content": ""}); got != "" {
		t.Errorf("empty write content must be accepted: %q", got)
	}
	if got := checkArgs(*findTool("write"), map[string]any{"path": "p"}); !strings.Contains(got, `missing required parameter "content"`) {
		t.Errorf("missing write content: %q", got)
	}
	if got := checkArgs(*findTool("edit"), map[string]any{"path": "p", "old": "o", "new": ""}); got != "" {
		t.Errorf("empty edit new text must be accepted: %q", got)
	}
	if got := checkArgs(*findTool("edit"), map[string]any{"path": "p", "old": "o"}); !strings.Contains(got, `missing required parameter "new"`) {
		t.Errorf("missing edit new text: %q", got)
	}
}
