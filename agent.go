package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// codemodeSection lists the tools available inside code scripts, generated from the tool table.
func codemodeSection() string {
	var b strings.Builder
	b.WriteString("Codemode: you have one tool, `code`, which runs a bash script. Do as much as possible per script:\n" +
		"chain steps, loop, filter output, and print only what you need. These commands are available inside scripts:\n")
	for _, t := range tools {
		if t.name == "bash" || t.name == "code" {
			continue
		}
		var parts []string
		for _, p := range t.params {
			if p.req {
				parts = append(parts, "<"+p.name+">")
			} else {
				parts = append(parts, "["+p.name+"]")
			}
		}
		note := ""
		if t.name == "write" {
			note = "   (content can come from stdin: cat <<'EOF' | mini write <path>)"
		}
		fmt.Fprintf(&b, "  mini %s %s — %s%s\n", t.name, strings.Join(parts, " "), t.desc, note)
	}
	b.WriteString("plus every normal Unix command.\n")
	return b.String()
}

func systemPrompt() string {
	cwd, _ := os.Getwd()
	var b strings.Builder
	b.WriteString("You are mini, a coding agent working in the user's terminal. Be concise. " +
		"Use the tools to inspect and change files rather than guessing; prefer edit over rewriting whole files; " +
		"verify your work by running it.\n")
	fmt.Fprintf(&b, "Working directory: %s\nOS: %s\nDate: %s\n", cwd, runtime.GOOS, time.Now().Format("2006-01-02"))
	if data, err := os.ReadFile("AGENTS.md"); err == nil {
		fmt.Fprintf(&b, "Project instructions (AGENTS.md):\n%s\n", clip(string(data), 20000))
	}
	if codeMode {
		b.WriteString(codemodeSection())
	}
	return b.String()
}

// runCall runs one tool call and returns its clipped result.
func runCall(ctx context.Context, c call) string {
	t := findTool(c.name)
	args := map[string]any{}
	var aerr error
	if t != nil {
		aerr = json.Unmarshal([]byte(c.arguments), &args)
	}
	switch {
	case t == nil:
		return "error: unknown tool " + c.name
	case aerr != nil:
		return "error: invalid arguments: " + aerr.Error()
	case ctx.Err() != nil:
		return "interrupted"
	default:
		res, err := t.fn(ctx, args)
		if err != nil {
			return "error: " + err.Error()
		}
		return clip(res, 30000)
	}
}

// readOnlyBatch reports whether every call is a read-only tool, safe to run concurrently.
func readOnlyBatch(calls []call) bool {
	if len(calls) == 0 {
		return false
	}
	for _, c := range calls {
		if c.name != "read" && c.name != "search" && c.name != "fetch" {
			return false
		}
	}
	return true
}
func run(ctx context.Context, history *[]map[string]any, cfg config) error {
	var tot usage
	start := time.Now()
	defer func() {
		needNL()
		fmt.Fprintf(os.Stderr, "\x1b[2m[%d in · %d out · $%.4f · %.1fs]\x1b[0m\n",
			tot.prompt, tot.completion, tot.cost, time.Since(start).Seconds())
		endedNL = true
	}()
	reasoning := false
	for step := 0; step < 50; step++ {
		text, calls, u, err := streamChat(ctx, cfg, *history,
			func(s string) {
				if reasoning {
					fmt.Fprint(os.Stderr, "\x1b[0m")
					reasoning = false
					endedNL = false
					needNL()
				}
				fmt.Print(s)
				endedNL = strings.HasSuffix(s, "\n")
			},
			func(s string) {
				if !reasoning {
					needNL()
					fmt.Fprint(os.Stderr, "\x1b[2m")
					reasoning = true
				}
				fmt.Fprint(os.Stderr, s)
				endedNL = strings.HasSuffix(s, "\n")
			})
		if reasoning {
			fmt.Fprint(os.Stderr, "\x1b[0m")
			reasoning = false
			endedNL = false
		}
		tot.prompt += u.prompt
		tot.completion += u.completion
		tot.cost += u.cost
		if err != nil {
			return err // nothing appended for a failed or cancelled stream
		}
		msg := map[string]any{"role": "assistant", "content": text}
		if len(calls) > 0 {
			var tcs []map[string]any
			for _, c := range calls {
				tcs = append(tcs, map[string]any{
					"id":   c.id,
					"type": "function",
					"function": map[string]any{
						"name":      c.name,
						"arguments": c.arguments,
					},
				})
			}
			msg["tool_calls"] = tcs
		}
		*history = append(*history, msg)
		if len(calls) == 0 {
			if text != "" && !strings.HasSuffix(text, "\n") {
				fmt.Print("\n")
				endedNL = true
			}
			return nil
		}
		results := make([]string, len(calls))
		if readOnlyBatch(calls) {
			var wg sync.WaitGroup
			for i := range calls {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					results[i] = runCall(ctx, calls[i])
				}(i)
			}
			wg.Wait()
			for i := range calls {
				showCallLine(calls[i])
				showCallResult(results[i])
			}
		} else {
			for i, c := range calls {
				showCallLine(c)
				results[i] = runCall(ctx, c)
				showCallResult(results[i])
			}
		}
		for i, c := range calls {
			*history = append(*history, map[string]any{
				"role":         "tool",
				"tool_call_id": c.id,
				"content":      results[i],
			})
		}
	}
	return errors.New("step limit (50) reached")
}

// sessionPath is the history file for this directory: ~/.local/share/mini/<hash>.json.
func sessionPath() string {
	cwd, _ := os.Getwd()
	sum := sha256.Sum256([]byte(cwd))
	return filepath.Join(os.Getenv("HOME"), ".local", "share", "mini", fmt.Sprintf("%x", sum)[:12]+".json")
}

// saveSession writes the history as JSON for "-c" to load later.
func saveSession(history []map[string]any) {
	b, err := json.Marshal(history)
	if err != nil {
		return
	}
	p := sessionPath()
	os.MkdirAll(filepath.Dir(p), 0755)
	os.WriteFile(p, b, 0644)
}

// loadSession reads the saved history of this directory; empty when there is none.
func loadSession() []map[string]any {
	var history []map[string]any
	b, err := os.ReadFile(sessionPath())
	if err != nil {
		return nil
	}
	json.Unmarshal(b, &history)
	return history
}
