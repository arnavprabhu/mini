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

// systemPromptCache keeps the prompt after its first build; "" means it is rebuilt.
var systemPromptCache string

// resetSystemPrompt makes the next request rebuild the system prompt.
func resetSystemPrompt() {
	systemPromptCache = ""
}

// systemPrompt returns the system prompt, built on first use and kept afterwards so
// the start of every request stays byte-identical for the provider's cache.
func systemPrompt() string {
	if systemPromptCache == "" {
		systemPromptCache = buildSystemPrompt()
	}
	return systemPromptCache
}

// buildSystemPrompt builds the system prompt from the current state.
func buildSystemPrompt() string {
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

// assistantMessage builds the history message of one model response. The reasoning
// is kept under the field name it arrived in, so it is sent back in later requests.
func assistantMessage(text, reason, reasonField string, calls []call) map[string]any {
	msg := map[string]any{"role": "assistant", "content": text}
	if reason != "" {
		msg[reasonField] = reason
	}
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
	return msg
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
	steps := 0
	start := time.Now()
	defer func() {
		uiUsage(tot, steps, time.Since(start))
	}()
	for step := 0; step < 50; step++ {
		uiWait("thinking")
		text, reason, reasonField, calls, u, err := streamChat(ctx, cfg, *history, uiText, uiReason)
		uiStepEnd(len(calls) == 0)
		steps++
		tot.prompt += u.prompt
		tot.completion += u.completion
		tot.cached += u.cached
		tot.cost += u.cost
		if u.last > 0 {
			tot.last = u.last
		}
		if err != nil {
			return err // nothing appended for a failed or cancelled stream
		}
		*history = append(*history, assistantMessage(text, reason, reasonField, calls))
		if len(calls) == 0 {
			return nil
		}
		results := make([]string, len(calls))
		if readOnlyBatch(calls) {
			uiWait("tools")
			var wg sync.WaitGroup
			for i := range calls {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					results[i] = runCall(ctx, calls[i])
				}(i)
			}
			wg.Wait()
			uiWait("")
			for i := range calls {
				uiCall(calls[i])
				uiResult(calls[i], results[i])
			}
		} else {
			for i, c := range calls {
				uiCall(c)
				uiWait(c.name)
				results[i] = runCall(ctx, c)
				uiWait("")
				uiResult(c, results[i])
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
