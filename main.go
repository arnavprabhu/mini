package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type param struct {
	name, typ, desc string // typ is "string", "integer" or "boolean"
	req             bool
}
type tool struct {
	name, desc string
	params     []param // order matters: it is the positional order on the command line
	fn         func(ctx context.Context, a map[string]any) (string, error)
}

func str(a map[string]any, k string) string {
	s, _ := a[k].(string)
	return s
}

func num(a map[string]any, k string, def int) int {
	if f, ok := a[k].(float64); ok {
		return int(f)
	}
	return def
}

func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	half := max / 2
	return s[:half] + fmt.Sprintf("\n…[%d bytes clipped]…\n", len(s)-max) + s[len(s)-half:]
}

// shell runs a bash script in its own process group, killing the whole group on timeout.
func shell(ctx context.Context, script string, seconds int) (string, error) {
	if seconds <= 0 {
		seconds = 120
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	if exe, err := os.Executable(); err == nil {
		cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(exe)+":"+os.Getenv("PATH"))
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return string(out) + fmt.Sprintf("\n[timed out after %ds]", seconds), nil
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out) + fmt.Sprintf("\n[exit %d]", ee.ExitCode()), nil
		}
		return "", err // only a failure to start the process is a Go error
	}
	return string(out), nil
}

func toolBash(ctx context.Context, a map[string]any) (string, error) {
	return shell(ctx, str(a, "cmd"), num(a, "timeout", 120))
}

func toolRead(ctx context.Context, a map[string]any) (string, error) {
	path := str(a, "path")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(data), "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	start, limit := num(a, "offset", 1), num(a, "limit", 2000)
	if start < 1 {
		start = 1
	}
	if limit < 1 {
		limit = 1
	}
	end := start - 1 + limit
	if end > len(lines) {
		end = len(lines)
	}
	var b strings.Builder
	for i := start - 1; i < end; i++ {
		fmt.Fprintf(&b, "%6d\t%s\n", i+1, lines[i])
	}
	if end < len(lines) {
		fmt.Fprintf(&b, "[%d more lines]", len(lines)-end)
	}
	return b.String(), nil
}

func toolWrite(ctx context.Context, a map[string]any) (string, error) {
	path, content := str(a, "path"), str(a, "content")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %d bytes to %s", len(content), path), nil
}

func toolEdit(ctx context.Context, a map[string]any) (string, error) {
	path, old, newS := str(a, "path"), str(a, "old"), str(a, "new")
	all, _ := a["all"].(bool)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := string(data)
	n := strings.Count(s, old)
	if n == 0 {
		return "", fmt.Errorf("old text not found in %s", path)
	}
	if n > 1 && !all {
		return "", fmt.Errorf("old text matches %d times in %s; add more context or set all", n, path)
	}
	if all {
		s = strings.ReplaceAll(s, old, newS)
	} else {
		s = strings.Replace(s, old, newS, 1)
	}
	if err := os.WriteFile(path, []byte(s), 0644); err != nil {
		return "", err
	}
	return fmt.Sprintf("edited %s (%d replacement(s))", path, n), nil
}

var tools = []tool{
	{name: "bash", desc: "Run a bash command and return its output", params: []param{
		{name: "cmd", typ: "string", desc: "bash script to run", req: true},
		{name: "timeout", typ: "integer", desc: "timeout in seconds (default 120)"},
	}, fn: toolBash},
	{name: "read", desc: "Read lines of a file", params: []param{
		{name: "path", typ: "string", desc: "file to read", req: true},
		{name: "offset", typ: "integer", desc: "first line, 1-based (default 1)"},
		{name: "limit", typ: "integer", desc: "max lines (default 2000)"},
	}, fn: toolRead},
	{name: "write", desc: "Write content to a file, creating parents", params: []param{
		{name: "path", typ: "string", desc: "file to write", req: true},
		{name: "content", typ: "string", desc: "file content", req: true},
	}, fn: toolWrite},
	{name: "edit", desc: "Exact string replacement in a file", params: []param{
		{name: "path", typ: "string", desc: "file to edit", req: true},
		{name: "old", typ: "string", desc: "text to find", req: true},
		{name: "new", typ: "string", desc: "replacement text", req: true},
		{name: "all", typ: "boolean", desc: "replace every occurrence"},
	}, fn: toolEdit},
}

func findTool(name string) *tool {
	for i := range tools {
		if tools[i].name == name {
			return &tools[i]
		}
	}
	return nil
}

// runToolCLI maps positional args onto params and runs one tool.
func runToolCLI(ctx context.Context, t tool, args []string) (string, error) {
	a := map[string]any{}
	stdinTTY := false
	if st, err := os.Stdin.Stat(); err == nil {
		stdinTTY = st.Mode()&os.ModeCharDevice != 0
	}
	for i, p := range t.params {
		last := i == len(t.params)-1
		var v string
		switch {
		case i < len(args):
			if last && len(args) > len(t.params) {
				v = strings.Join(args[i:], " ") // extras join the last param
			} else {
				v = args[i]
			}
		case !p.req:
			continue
		case !stdinTTY:
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				return "", err
			}
			v = string(b)
		default:
			return "", fmt.Errorf("usage: mini %s <param> [param]...", t.name)
		}
		switch p.typ {
		case "integer":
			n, err := strconv.Atoi(v)
			if err != nil {
				return "", fmt.Errorf("param %s: not an integer", p.name)
			}
			a[p.name] = float64(n)
		case "boolean":
			b, err := strconv.ParseBool(v)
			if err != nil {
				return "", fmt.Errorf("param %s: not a boolean", p.name)
			}
			a[p.name] = b
		default:
			a[p.name] = v
		}
	}
	return t.fn(ctx, a)
}

func main() {
	if len(os.Args) > 1 {
		if t := findTool(os.Args[1]); t != nil {
			res, err := runToolCLI(context.Background(), *t, os.Args[2:])
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
			fmt.Print(res)
			return
		}
	}
	fmt.Fprintln(os.Stderr, "usage: mini <tool> [args...]")
	os.Exit(2)
}
