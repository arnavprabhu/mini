package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"
)

// terminalSetup saves the terminal state, switches to raw-ish input and enables bracketed paste.
func terminalSetup() error {
	if err := sysTerminalSetup(); err != nil {
		return err
	}
	fmt.Print("\x1b[?2004h")
	return nil
}

// restore puts the terminal back the way terminalSetup found it. Call before every exit.
func restore() {
	fmt.Print("\x1b[?2004l")
	sysRestore()
}

// termWidth is the current terminal width in columns, 80 when unknown.
func termWidth() int {
	return sysTermWidth()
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

// slashNames lists every slash command and alias for Tab completion.
var slashNames = cmdAllNames()

// cmdSlashArgs returns the argument completion candidates for a slash command.
func cmdSlashArgs(command string) []string {
	if cmdCfg == nil {
		return nil
	}
	switch command {
	case "/model":
		cfg := *cmdCfg
		var out []string
		for _, id := range modelCachedIDs(cfg) {
			if strings.Contains(id, "/") {
				id = cfg.provider + "/" + id
			}
			out = append(out, id)
		}
		for _, p := range providers() {
			out = append(out, p.name+"/")
		}
		return out
	case "/thinking", "/effort":
		return modelLevels(*cmdCfg)
	case "/reasoning", "/show-thinking":
		return []string{"on", "off"}
	case "/skills":
		cwd, _ := os.Getwd()
		var out []string
		for _, sk := range discoverSkills(cwd, isProjectTrusted(cwd)) {
			out = append(out, sk.name)
		}
		out = append(out, "list", "clear")
		if !isProjectTrusted(cwd) {
			out = append(out, "trust")
		}
		return out
	case "/login":
		out := []string{}
		for _, p := range providers() {
			out = append(out, p.name)
		}
		return out
	case "/logout":
		out := []string{}
		for _, p := range providers() {
			if providerHasSavedAuth(p) {
				out = append(out, p.name)
			}
		}
		return out
	}
	return nil
}

// cmdErr prints an error on stderr in the existing red style.
func cmdErr(err error) {
	fmt.Fprintln(os.Stderr, red("error: "+err.Error()))
}

// cmdWelcome prints the two-line first-run notice when no credentials are set.
func cmdWelcome(cfg config) {
	if p, ok := findProvider(cfg.provider); ok && p.oauth {
		fmt.Fprintf(os.Stderr, "not signed in to %s\n", cfg.provider)
	} else {
		fmt.Fprintf(os.Stderr, "no API key is set for %s\n", cfg.provider)
	}
	fmt.Fprintln(os.Stderr, "pick a provider to log in, or press Esc to continue")
}

// statusText is the /session report: settings, session details, history size and totals.
func statusText(cfg config, history []map[string]any) string {
	code := "off"
	if codeMode {
		code = "on"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "model: %s\n", cfg.model)
	fmt.Fprintf(&b, "provider: %s\n", cfg.provider)
	fmt.Fprintf(&b, "thinking: %s\n", cfg.effort)
	fmt.Fprintf(&b, "codemode: %s\n", code)
	fmt.Fprintf(&b, "messages: %d\n", len(history))
	lim := contextLimit()
	pct := 0
	if lim > 0 && sessionStats.last > 0 {
		pct = (sessionStats.last * 100) / lim
	}
	fmt.Fprintf(&b, "context: %s / %s (%d%%)\n", fmtCount(sessionStats.last), fmtCount(lim), pct)
	fmt.Fprintf(&b, "session: %s in", fmtCount(sessionStats.prompt))
	if sessionStats.cached > 0 {
		fmt.Fprintf(&b, " (%s cached)", fmtCount(sessionStats.cached))
	}
	fmt.Fprintf(&b, " · %s out", fmtCount(sessionStats.completion))
	if sessionStats.cost > 0 {
		fmt.Fprintf(&b, " · $%.4f", sessionStats.cost)
	}
	if sessID() != "" {
		fmt.Fprintf(&b, "\nsession id: %s", sessID())
		fmt.Fprintf(&b, "\nsession name: %s", sessName())
		fmt.Fprintf(&b, "\nsession file: %s", cmdSessionPath())
	} else {
		b.WriteString("\nsession: not saved yet")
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

// compactAndSave compacts the history without instructions and saves the session.
func compactAndSave(ctx context.Context, history *[]map[string]any, cfg config) error {
	return compactAndSaveWith(ctx, history, cfg, "")
}

// compactAndSaveWith compacts the history with instructions and, when that worked, saves the session.
func compactAndSaveWith(ctx context.Context, history *[]map[string]any, cfg config, instructions string) error {
	err := compactWith(ctx, history, cfg, instructions)
	if err == nil {
		saveSession(*history)
	}
	return err
}

// cmdHotkeyLines is the /hotkeys list, matching the editor keys in editor.go and the README.
var cmdHotkeyLines = []string{
	"Enter submit · Alt+Enter newline",
	"Backspace delete char · Ctrl-W delete word · Ctrl-U clear line · Ctrl-K delete to end",
	"Ctrl-A / Ctrl-E start / end of line · Ctrl-L clear screen",
	"Left/Right move · Up/Down move between lines, then recall history",
	"Alt-B/Alt-F or Ctrl-Left/Ctrl-Right move by word · Home/End start or end of line",
	"Tab complete a command, its argument or a file path",
	"Ctrl-C clear the line, quit when empty, interrupt a running turn",
	"Ctrl-D quit on an empty line · Esc close the menu, cancel a picker, interrupt a turn",
	"Bracketed paste keeps its newlines",
}

// cmdHotkeys prints the editor's key bindings.
func cmdHotkeys() {
	for _, line := range cmdHotkeyLines {
		fmt.Fprintln(os.Stderr, line)
	}
}

// interactive is the terminal session loop.
func interactive(cfg config, history []map[string]any, resume bool) {
	keys := make(chan byte, 4096)
	go feedKeys(keys)
	interactiveLoop(&cfg, history, resume, keys)
}

// interactiveLoop runs one interactive session on keys, with cfg and history owned by the caller.
func interactiveLoop(cfg *config, history []map[string]any, resume bool, keys <-chan byte) {
	cmdSync(cfg)
	st := &cmdState{cfg: cfg, history: &history, keys: keys}
	if !cmdCheckTrust(st) {
		return
	}
	if cwd, err := os.Getwd(); err == nil {
		mcpInit(context.Background(), cwd, isProjectTrusted(cwd))
	}
	if cfgKeyError(*cfg) == nil {
		preload := *cfg
		go func() { _, _ = listModels(context.Background(), preload) }()
	}
	if !resume && len(history) > 0 {
		fmt.Fprintf(os.Stderr, "resumed %d messages\n", len(history))
	}
	if cfgKeyError(*cfg) != nil {
		cmdWelcome(*cfg)
		cmdExec(st, "/login")
	}
	if resume {
		sessNew()
		history = nil
		cmdExec(st, "/resume")
	}
	initial := st.initial
	st.initial = ""
	if note := updateNotice(version); note != "" {
		fmt.Fprintln(os.Stderr, green(note))
	}
	fmt.Fprintln(os.Stderr, dim(fmt.Sprintf("%s/%s · thinking %s · / for commands", cfg.provider, cfg.model, cfg.effort)))
	input := histLoad()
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
			out := cmdExec(st, line)
			initial = out.initial
			if out.quit {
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
		if err := cfgKeyError(*cfg); err != nil {
			fmt.Fprintln(os.Stderr, red("error: "+err.Error()))
			initial = line
			continue
		}
		if sessionStats.last > contextLimit() {
			var cerr error
			cancelled, typed := underKeys(keys, func(ctx context.Context) {
				cerr = compactAndSaveWith(ctx, &history, *cfg, "")
			})
			if cancelled {
				initial = line + typed // the user decides what to do with the message
				fmt.Fprintln(os.Stderr, "interrupted")
				continue
			}
			if cerr != nil {
				fmt.Fprintln(os.Stderr, red(fmt.Sprintf("compaction failed: %v", cerr)))
			}
		}
		msg, attached := buildUserMessage(line)
		if len(attached) > 0 {
			fmt.Fprintln(os.Stderr, dim("attached: "+strings.Join(attached, ", ")))
		}
		history = append(history, msg)
		var err error
		undoBeginTurn()
		cancelled, typed := underKeys(keys, func(ctx context.Context) {
			err = run(ctx, &history, *cfg)
		})
		undoCommitTurn()
		initial = typed // text typed during the run starts the next prompt
		needNL()
		if cancelled {
			fmt.Fprintln(os.Stderr, "interrupted")
		} else if err != nil {
			fmt.Fprintln(os.Stderr, red(fmt.Sprintf("error: %v", err)))
		}
		saveSession(history) // the history is kept as it is, even after an error
	}
}
