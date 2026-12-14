package main

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"unicode/utf8"
)

// savedStty holds the terminal state printed by "stty -g", for restore().
var savedStty string

// sttyOut runs stty with the arguments, attached to the real stdin.
func sttyOut(args ...string) (string, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// terminalSetup saves the terminal state, switches to raw-ish input and enables bracketed paste.
func terminalSetup() error {
	saved, err := sttyOut("-g")
	if err != nil {
		return err
	}
	savedStty = saved
	if _, err := sttyOut("-icanon", "-echo", "-isig", "-icrnl"); err != nil {
		return err
	}
	fmt.Print("\x1b[?2004h")
	return nil
}

// restore puts the terminal back the way terminalSetup found it. Call before every exit.
func restore() {
	fmt.Print("\x1b[?2004l")
	if savedStty != "" {
		cmd := exec.Command("stty", savedStty)
		cmd.Stdin = os.Stdin
		cmd.Run()
	}
}

// termWidth is the current terminal width in columns, 80 when unknown.
func termWidth() int {
	out, err := sttyOut("size")
	if err != nil {
		return 80
	}
	if f := strings.Fields(out); len(f) == 2 {
		if w, err := strconv.Atoi(f[1]); err == nil && w > 4 {
			return w
		}
	}
	return 80
}

// feedKeys sends every stdin byte to keys, and closes keys when stdin fails or ends.
func feedKeys(keys chan byte) {
	b := make([]byte, 1)
	for {
		n, err := os.Stdin.Read(b)
		if n > 0 {
			keys <- b[0]
		}
		if err != nil {
			close(keys)
			return
		}
	}
}

// keyText turns the raw key bytes typed during a run into the initial text of
// the next prompt. Escape sequences, control bytes and Enter are dropped; a
// bracketed paste keeps its text and newlines. cancelled reports Ctrl-C or a
// lone Esc, which still interrupt the run.
func keyText(raw []byte) (text string, cancelled bool) {
	var b []byte
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == 0x03:
			return string(b), true
		case c == 0x1b:
			if i+1 == len(raw) {
				return string(b), true // lone Esc
			}
			i++
			if raw[i] != '[' {
				continue // Alt+key: dropped
			}
			j := i + 1
			for j < len(raw) && !(raw[j] >= 0x40 && raw[j] <= 0x7e) {
				j++
			}
			if j == len(raw) {
				return string(b), false // incomplete escape sequence: dropped
			}
			if raw[j] == '~' && string(raw[i+1:j]) == "200" {
				rest := raw[j+1:]
				end := bytes.Index(rest, []byte("\x1b[201~"))
				if end < 0 {
					b = append(b, pasteText(rest)...)
					return string(b), false
				}
				b = append(b, pasteText(rest[:end])...)
				i = j + 1 + end + len("\x1b[201~") - 1
			} else {
				i = j
			}
		case c == '\r' || c == '\n':
			// Enter is dropped
		case c == 0x7f || c == 0x08:
			// Backspace removes the last character, a whole UTF-8 rune.
			if len(b) > 0 {
				_, n := utf8.DecodeLastRune(b)
				b = b[:len(b)-n]
			}
		case c < 0x20:
			// other control bytes are dropped
		default:
			b = append(b, c)
		}
	}
	return string(b), false
}

// pasteText normalizes the line ends of pasted text.
func pasteText(p []byte) string {
	s := strings.ReplaceAll(string(p), "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// watchCancel collects the keys typed while a run is in flight; Ctrl-C or a
// lone Esc cancels it. The collected text is sent on typed when it ends.
func watchCancel(keys <-chan byte, cancel context.CancelFunc, done <-chan struct{}, typed chan<- string) {
	var raw []byte
	note := ""
	showTyped := func() { // update the status line when the typed text changed
		text, _ := keyText(raw)
		if text != note {
			note = text
			uiNote(text)
		}
	}
	finish := func() {
		text, _ := keyText(raw)
		uiNote("") // nothing is left over for the next run
		typed <- text
	}
	for {
		select {
		case <-done:
			finish()
			return
		case b, ok := <-keys:
			if !ok {
				cancel() // stdin closed
				finish()
				return
			}
			raw = append(raw, b)
			if b == 0x03 {
				cancel()
				finish()
				return
			}
			if b != 0x1b {
				showTyped()
				continue
			}
			b2, ok := nextByte(keys)
			if !ok {
				cancel() // lone Esc
				finish()
				return
			}
			raw = append(raw, b2)
			if b2 == '[' {
				for {
					c, ok := nextByte(keys)
					if !ok {
						break
					}
					raw = append(raw, c)
					if c >= 0x40 && c <= 0x7e {
						break
					}
				}
			}
			showTyped()
		}
	}
}

// underKeys runs f while the key watcher is active: Ctrl-C or a lone Esc
// cancels its context. It returns whether f was cancelled and the text typed
// meanwhile, which becomes the initial text of the next prompt.
func underKeys(keys <-chan byte, f func(ctx context.Context)) (cancelled bool, typed string) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	typedCh := make(chan string, 1)
	go watchCancel(keys, cancel, done, typedCh)
	f(ctx)
	cancelled = ctx.Err() != nil
	close(done)
	cancel()
	return cancelled, <-typedCh
}

// slashNames lists the slash commands.
var slashNames = []string{"/exit", "/quit", "/clear", "/compact", "/code", "/effort", "/model", "/status", "/think", "/help"}

// statusText is the /status report: settings, history size and session totals.
func statusText(cfg config, history []map[string]any) string {
	code := "off"
	if codeMode {
		code = "on"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "model: %s\n", cfg.model)
	fmt.Fprintf(&b, "effort: %s\n", cfg.effort)
	fmt.Fprintf(&b, "codemode: %s\n", code)
	fmt.Fprintf(&b, "messages: %d\n", len(history))
	fmt.Fprintf(&b, "context: %s\n", fmtCount(sessionStats.last))
	fmt.Fprintf(&b, "session: %s in", fmtCount(sessionStats.prompt))
	if sessionStats.cached > 0 {
		fmt.Fprintf(&b, " (%s cached)", fmtCount(sessionStats.cached))
	}
	fmt.Fprintf(&b, " · %s out", fmtCount(sessionStats.completion))
	if sessionStats.cost > 0 {
		fmt.Fprintf(&b, " · $%.4f", sessionStats.cost)
	}
	return b.String()
}

// bangCommand runs a ! line as a shell command, shows its output and records
// it in the history as a user message. The model is not called.
func bangCommand(ctx context.Context, line string, history *[]map[string]any) {
	cmd := strings.TrimSpace(line[1:])
	if cmd == "" {
		return
	}
	uiWait("!")
	out, err := shell(ctx, cmd, 120)
	uiWait("")
	if err != nil {
		out = "error: " + err.Error()
	}
	uiOut(out)
	*history = append(*history, map[string]any{
		"role":    "user",
		"content": "I ran `" + cmd + "`:\n" + clip(out, 30000),
	})
	saveSession(*history)
}

// compactAndSave compacts the history and, when that worked, saves the session.
func compactAndSave(ctx context.Context, history *[]map[string]any, cfg config) error {
	err := compact(ctx, history, cfg)
	if err == nil {
		saveSession(*history)
	}
	return err
}

// slashCommand runs one /command; it returns false when the session should quit.
func slashCommand(line string, cfg *config, history *[]map[string]any) bool {
	f := strings.Fields(line)
	switch f[0] {
	case "/exit", "/quit":
		return false
	case "/clear":
		*history = nil
		sessionStats = usage{}
		cfg.session = fmt.Sprintf("%016x", rand.Int63())
		resetSystemPrompt()
		saveSession(*history)
	case "/code":
		codeMode = !codeMode
		resetSystemPrompt()
		state := "off"
		if codeMode {
			state = "on"
		}
		fmt.Fprintf(os.Stderr, "codemode %s\n", state)
	case "/effort":
		if len(f) > 1 {
			cfg.effort = f[1]
		}
		fmt.Fprintf(os.Stderr, "effort: %s\n", cfg.effort)
	case "/think":
		showReasoning = !showReasoning
		state := "off"
		if showReasoning {
			state = "on"
		}
		fmt.Fprintf(os.Stderr, "thinking %s\n", state)
	case "/status":
		fmt.Fprintln(os.Stderr, statusText(*cfg, *history))
	case "/model":
		if len(f) > 1 {
			cfg.model = f[1]
		}
		fmt.Fprintf(os.Stderr, "model: %s\n", cfg.model)
	case "/help":
		fmt.Fprintf(os.Stderr, "commands: %s\n", strings.Join(slashNames, " "))
	default:
		fmt.Fprintf(os.Stderr, "unknown command %s (try /help)\n", f[0])
	}
	return true
}

// interactive is the terminal session loop.
func interactive(cfg config, history []map[string]any) {
	if n := len(history); n > 0 {
		fmt.Fprintf(os.Stderr, "resumed %d messages\n", n)
	}
	keys := make(chan byte, 4096)
	go feedKeys(keys)
	input := histLoad()
	initial := ""
	for {
		line, ok := readLine(keys, os.Stdout, "› ", initial, input, termWidth())
		initial = ""
		endedNL = true
		if !ok {
			return
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		input = append(input, line)
		histAppend(line)
		if strings.HasPrefix(line, "/") {
			if strings.Fields(line)[0] == "/compact" {
				var cerr error
				cancelled, typed := underKeys(keys, func(ctx context.Context) {
					cerr = compactAndSave(ctx, &history, cfg)
				})
				initial = typed
				if cancelled {
					fmt.Fprintln(os.Stderr, "interrupted")
				} else if cerr != nil {
					fmt.Fprintf(os.Stderr, "\x1b[31merror: %v\x1b[0m\n", cerr)
				}
				continue
			}
			if !slashCommand(line, &cfg, &history) {
				return
			}
			continue
		}
		if strings.HasPrefix(line, "!") {
			cancelled, typed := underKeys(keys, func(ctx context.Context) {
				bangCommand(ctx, line, &history)
			})
			initial = typed
			if cancelled {
				fmt.Fprintln(os.Stderr, "interrupted")
			}
			continue
		}
		if sessionStats.last > contextLimit() {
			var cerr error
			cancelled, typed := underKeys(keys, func(ctx context.Context) {
				cerr = compactAndSave(ctx, &history, cfg)
			})
			if cancelled {
				initial = line + typed // the user decides what to do with the message
				fmt.Fprintln(os.Stderr, "interrupted")
				continue
			}
			if cerr != nil {
				fmt.Fprintf(os.Stderr, "\x1b[31mcompaction failed: %v\x1b[0m\n", cerr)
			}
		}
		history = append(history, map[string]any{"role": "user", "content": line})
		var err error
		cancelled, typed := underKeys(keys, func(ctx context.Context) {
			err = run(ctx, &history, cfg)
		})
		initial = typed // text typed during the run starts the next prompt
		needNL()
		if cancelled {
			fmt.Fprintln(os.Stderr, "interrupted")
		} else if err != nil {
			fmt.Fprintf(os.Stderr, "\x1b[31merror: %v\x1b[0m\n", err)
		}
		saveSession(history) // the history is kept as it is, even after an error
	}
}
