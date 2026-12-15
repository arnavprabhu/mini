package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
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
		if t.name == "bash" || t.name == "code" || t.name == "agent" {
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

// promptIntro is the fixed part of the system prompt.
const promptIntro = `You are mini, a coding agent running in the user's terminal. You work in the user's real project with real tools; every change takes effect immediately.

How to work:
- Look before you act. Read the relevant files and search the code before changing anything. Never guess at file contents, APIs or command output.
- Make the smallest change that fully does what was asked, in the style of the surrounding code. Do not refactor, rename, reformat, or add features, comments or files that were not asked for.
- Prefer edit over rewriting a whole file, and read a file before you edit it.
- Commands and relative paths start in the working directory. Do not cd into it, and use relative paths for files inside it.
- Verify. After changing code, run the build, the tests or the program and read the output. If it fails, fix it and run it again. Never say something works unless you ran it.
- When several lookups are independent, request them in the same step: read, search and fetch calls run in parallel.
- Use search and fetch for anything that may have changed since your training data or that you are unsure of, such as library versions and API details.
- If the request is ambiguous in a way that changes what you would build, ask one short question. Otherwise proceed without asking.
- Never run destructive commands (deleting files you did not create, git reset --hard, git push --force, dropping data) unless the user asked for exactly that. Do not commit or push unless asked.
- Instruction files (shown below, when there are any) are rules of this project. Follow every rule in them on every change, including rules about files to update alongside your change.
- Long command output is cut in the middle; the full text is saved to the file named in the cut marker, which you can read in parts.

How to answer:
- Be brief. Lead with the result: what you changed or found, and how you verified it. No preamble, no recap of the request, no closing offers.
- Refer to code as path:line. Use short Markdown, with commands and code in fenced blocks.
- If you could not finish or could not verify something, say so plainly.
`

// isFile reports whether p exists and is a regular file.
func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// gitRoot returns the closest directory at or above dir that has a .git entry, or "".
func gitRoot(dir string) string {
	dir = filepath.Clean(dir)
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// instructionFile returns dir's AGENTS.md, or its CLAUDE.md when AGENTS.md is absent.
func instructionFile(dir string) string {
	p := filepath.Join(dir, "AGENTS.md")
	if isFile(p) {
		return p
	}
	p = filepath.Join(dir, "CLAUDE.md")
	if isFile(p) {
		return p
	}
	return ""
}

// instructionPaths lists the instruction files that apply in cwd, in order: the
// user's own AGENTS.md, then one per directory from the git root down to cwd.
func instructionPaths(cwd string) []string {
	var paths []string
	if p := filepath.Join(homeDir(), ".config", "mini", "AGENTS.md"); isFile(p) {
		paths = append(paths, p)
	}
	root := gitRoot(cwd)
	if root == "" {
		root = cwd
	}
	var dirs []string
	for d := cwd; ; d = filepath.Dir(d) {
		dirs = append(dirs, d)
		if d == root || d == filepath.Dir(d) {
			break
		}
	}
	for i, j := 0, len(dirs)-1; i < j; i, j = i+1, j-1 {
		dirs[i], dirs[j] = dirs[j], dirs[i]
	}
	for _, d := range dirs {
		if p := instructionFile(d); p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

// gitBranch returns the branch of dir's repository, or "" when it has none.
func gitBranch(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// buildSystemPrompt builds the system prompt from the current state.
func buildSystemPrompt() string {
	cwd, _ := os.Getwd()
	var b strings.Builder
	b.WriteString(promptIntro)
	fmt.Fprintf(&b, "Working directory: %s\nOS: %s/%s\n", cwd, runtime.GOOS, runtime.GOARCH)
	if sysShellKind() == "bash" {
		b.WriteString("Shell: bash\n")
	} else {
		b.WriteString("Shell: PowerShell. There is no bash on this machine: write PowerShell in the bash tool, and use ; instead of && to chain commands.\n")
	}
	fmt.Fprintf(&b, "Date: %s\n", time.Now().Format("2006-01-02"))
	if br := gitBranch(cwd); br != "" {
		fmt.Fprintf(&b, "Git branch: %s\n", br)
	}
	var instPaths []string
	if sessionTrustChecked && !sessionTrusted {
		if p := filepath.Join(homeDir(), ".config", "mini", "AGENTS.md"); isFile(p) {
			instPaths = append(instPaths, p)
		}
	} else {
		instPaths = instructionPaths(cwd)
	}
	for _, p := range instPaths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "Instructions from %s:\n%s\n", p, clip(string(data), 20000))
	}
	if sec := skillsPromptSection(cwd); sec != "" {
		b.WriteString(sec)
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

// saveCut clips s to max bytes. When it is too long, the full text is first saved
// to a new file in the temp directory and the cut marker names that file.
func saveCut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	f, err := os.CreateTemp(os.TempDir(), "mini-*.txt")
	if err != nil {
		return clip(s, max)
	}
	path := f.Name()
	_, werr := f.WriteString(s)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		return clip(s, max)
	}
	half := max / 2
	return s[:half] + fmt.Sprintf("\n…[%d bytes cut; full output in %s]…\n", len(s)-max, path) + s[len(s)-half:]
}

// interrupted closes text cut short by the user with the marker on its own line.
func interrupted(text string) string {
	if text == "" {
		return "[interrupted by the user]"
	}
	return strings.TrimRight(text, "\n") + "\n[interrupted by the user]"
}

// runCall runs one tool call and returns its clipped result.
func runCall(ctx context.Context, c call) string {
	t := findTool(c.name)
	if t == nil {
		return "error: unknown tool " + c.name
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(c.arguments), &args); err != nil {
		return "error: arguments are not valid JSON: " + err.Error()
	}
	if mcpToolSchema(t.name) == nil {
		if msg := checkArgs(*t, args); msg != "" {
			return "error: " + msg
		}
	}
	if ctx.Err() != nil {
		return "[interrupted by the user]"
	}
	res, err := t.fn(ctx, args)
	if ctx.Err() != nil {
		if strings.HasSuffix(strings.TrimRight(res, "\n"), "[interrupted by the user]") {
			return saveCut(res, 30000)
		}
		return saveCut(interrupted(res), 30000)
	}
	if err != nil {
		return "error: " + err.Error()
	}
	if res == "" {
		return "(no output)"
	}
	return saveCut(res, 30000)
}

// toolMessages pairs every call with exactly one result message, in order.
func toolMessages(calls []call, results []string) []map[string]any {
	msgs := make([]map[string]any, len(calls))
	for i, c := range calls {
		res := ""
		if i < len(results) {
			res = results[i]
		}
		if res == "" {
			res = "[interrupted by the user]"
		}
		msgs[i] = map[string]any{"role": "tool", "tool_call_id": c.id, "content": res}
	}
	return msgs
}

// readOnlyBatch reports whether every call is a read-only tool, safe to run concurrently.
func readOnlyBatch(calls []call) bool {
	if len(calls) == 0 {
		return false
	}
	for _, c := range calls {
		switch c.name {
		case "read", "grep", "glob", "search", "fetch":
		default:
			return false
		}
	}
	return true
}

// stepLimit is the maximum number of model responses in one run (MINI_STEPS).
func stepLimit() int {
	n, err := strconv.Atoi(setting("MINI_STEPS", "200"))
	if err != nil || n < 1 {
		return 200
	}
	return n
}

// contextLimit is the context size above which the history is compacted (MINI_CONTEXT).
func contextLimit() int {
	n, err := strconv.Atoi(setting("MINI_CONTEXT", "200000"))
	if err != nil || n < 1 {
		return 200000
	}
	return n
}

// sessionStats accumulates the usage of every run in one interactive session;
// its last field is the newest context size.
var sessionStats usage

// add accumulates one usage; last is the newest context size, not a sum.
func (u *usage) add(v usage) {
	u.prompt += v.prompt
	u.completion += v.completion
	u.cached += v.cached
	u.cost += v.cost
	if v.last > 0 {
		u.last = v.last
	}
}

// summaryPrompt asks the model for a summary the work can continue from.
const summaryPrompt = `Summarize this conversation so that the work can continue from the summary alone. Include: what the user asked for and decided; what was done (files changed, commands run and their results); what is still to do; and the facts needed to continue (paths, names, errors, open questions). Be complete and compact.`

// compactWith replaces the history with a summary of it, with extra instructions
// from the user about what to keep; on failure it is unchanged.
func compactWith(ctx context.Context, history *[]map[string]any, cfg config, instructions string) error {
	if len(*history) == 0 {
		return nil
	}
	request := summaryPrompt
	if instructions != "" {
		request += "\n\nAdditional instructions from the user about what to keep:\n" + instructions
	}
	msgs := append(messagesFor(*history), map[string]any{"role": "user", "content": request})
	uiWait("compacting")
	text, u, err := complete(ctx, cfg, msgs)
	uiWait("")
	if err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("the model returned an empty summary")
	}
	sessionStats.add(u)
	sessionStats.last = 0 // the next request measures the new context
	n := len(*history)
	*history = []map[string]any{{"role": "user", "content": sessSummaryPrefix + "\n" + text}}
	fmt.Fprintln(os.Stderr, dim(compactedLine(n)))
	return nil
}

// compact replaces the history with a summary of it; on failure it is unchanged.
func compact(ctx context.Context, history *[]map[string]any, cfg config) error {
	return compactWith(ctx, history, cfg, "")
}

// compactedLine is the note printed after a successful compaction.
func compactedLine(n int) string {
	word := "messages"
	if n == 1 {
		word = "message"
	}
	return fmt.Sprintf("compacted %d %s", n, word)
}

type ctxKey int

const (
	ctxKeyConfig ctxKey = iota + 1
	ctxKeySubagent
)

// subagentTools returns the tool list available to a single-turn subagent.
// Nested agent calls are always excluded.
func subagentTools(readOnly bool) []tool {
	if readOnly {
		var out []tool
		for _, t := range tools {
			switch t.name {
			case "read", "grep", "glob", "search", "fetch":
				out = append(out, t)
			}
		}
		return out
	}
	var out []tool
	for _, t := range offered() {
		if t.name == "agent" {
			continue
		}
		out = append(out, t)
	}
	return out
}

var subagentRunner func(context.Context, config, string, bool) (string, error)

func init() {
	subagentRunner = runSubagent
}

// toolAgent runs an isolated single-turn subagent with fresh history and returns its final answer.
func toolAgent(ctx context.Context, a map[string]any) (string, error) {
	if sub, _ := ctx.Value(ctxKeySubagent).(bool); sub {
		return "", errors.New("nested subagents are not allowed")
	}
	cfg, ok := ctx.Value(ctxKeyConfig).(config)
	if !ok {
		return "", errors.New("subagent requires an active model configuration")
	}
	prompt := strings.TrimSpace(str(a, "prompt"))
	if prompt == "" {
		return "", errors.New("prompt is required")
	}
	readOnly, _ := a["read_only"].(bool)
	return subagentRunner(ctx, cfg, prompt, readOnly)
}

// runSubagent executes a scoped, silent child loop with isolated history and returns its final text.
func runSubagent(ctx context.Context, cfg config, prompt string, readOnly bool) (string, error) {
	subTools := subagentTools(readOnly)
	allowed := map[string]bool{}
	for _, t := range subTools {
		allowed[t.name] = true
	}
	subCtx := context.WithValue(ctx, ctxKeySubagent, true)
	subCtx = context.WithValue(subCtx, ctxKeyConfig, cfg)
	history := []map[string]any{{"role": "user", "content": prompt}}
	limit := stepLimit()
	if limit > 30 {
		limit = 30
	}
	var tot usage
	defer func() {
		// Accumulate token/cost usage without overwriting the parent's context size.
		sessionStats.prompt += tot.prompt
		sessionStats.completion += tot.completion
		sessionStats.cached += tot.cached
		sessionStats.cost += tot.cost
	}()
	noop := func(string) {}
	for step := 0; step < limit; step++ {
		if subCtx.Err() != nil {
			return "", subCtx.Err()
		}
		text, reason, reasonField, calls, u, err := streamChatWithTools(subCtx, cfg, history, subTools, noop, noop)
		tot.add(u)
		if err != nil {
			return "", err
		}
		history = append(history, assistantMessage(text, reason, reasonField, calls))
		if len(calls) == 0 {
			if strings.TrimSpace(text) == "" {
				return "(no answer)", nil
			}
			return text, nil
		}
		results := make([]string, len(calls))
		execOne := func(c call) string {
			if !allowed[c.name] {
				return "error: tool " + c.name + " is not available in this subagent"
			}
			return runCall(subCtx, c)
		}
		if readOnlyBatch(calls) {
			var wg sync.WaitGroup
			for i := range calls {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					results[i] = execOne(calls[i])
				}(i)
			}
			wg.Wait()
		} else {
			for i, c := range calls {
				results[i] = execOne(c)
			}
		}
		for _, m := range toolMessages(calls, results) {
			history = append(history, m)
		}
	}
	return "", fmt.Errorf("subagent step limit (%d) reached", limit)
}

func run(ctx context.Context, history *[]map[string]any, cfg config) error {
	ctx = context.WithValue(ctx, ctxKeyConfig, cfg)
	var tot usage
	steps := 0
	start := time.Now()
	defer func() {
		uiUsage(tot, steps, time.Since(start))
		sessionStats.add(tot)
	}()
	limit := stepLimit()
	for step := 0; step < limit; step++ {
		if ctx.Err() != nil {
			return ctx.Err() // an interrupt already ended this run
		}
		uiWait("thinking")
		text, reason, reasonField, calls, u, err := streamChat(ctx, cfg, *history, uiText, uiReason)
		uiStepEnd(len(calls) == 0)
		steps++
		tot.add(u)
		if err != nil {
			if ctx.Err() != nil {
				// keep the partial answer, so the next request has no two user messages in a row
				*history = append(*history, assistantMessage(interrupted(text), reason, reasonField, nil))
			}
			return err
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
		for _, m := range toolMessages(calls, results) {
			*history = append(*history, m)
		}
	}
	return fmt.Errorf("step limit (%d) reached", limit)
}
