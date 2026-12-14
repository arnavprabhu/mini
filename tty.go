package main

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"strconv"
	"strings"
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

// watchCancel drops keys while a run is in flight; Ctrl-C or a lone Esc cancels it.
func watchCancel(keys <-chan byte, cancel context.CancelFunc, done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		case b, ok := <-keys:
			if !ok {
				cancel() // stdin closed
				return
			}
			if b == 0x03 {
				cancel()
				return
			}
			if b != 0x1b {
				continue // drop
			}
			b2, ok := nextByte(keys)
			if !ok {
				cancel() // lone Esc
				return
			}
			if b2 == '[' {
				for {
					c, ok := nextByte(keys)
					if !ok || (c >= 0x40 && c <= 0x7e) {
						break
					}
				}
			}
		}
	}
}

// slashNames lists the slash commands.
var slashNames = []string{"/exit", "/quit", "/clear", "/compact", "/code", "/model", "/help"}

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
	case "/compact":
		if err := compact(context.Background(), history, *cfg); err != nil {
			fmt.Fprintf(os.Stderr, "\x1b[31merror: %v\x1b[0m\n", err)
		}
	case "/code":
		codeMode = !codeMode
		resetSystemPrompt()
		state := "off"
		if codeMode {
			state = "on"
		}
		fmt.Fprintf(os.Stderr, "codemode %s\n", state)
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
	var input []string
	for {
		line, ok := readLine(keys, os.Stdout, "› ", "", input, termWidth())
		endedNL = true
		if !ok {
			return
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		input = append(input, line)
		if strings.HasPrefix(line, "/") {
			if !slashCommand(line, &cfg, &history) {
				return
			}
			continue
		}
		if sessionStats.last > contextLimit() {
			if err := compact(context.Background(), &history, cfg); err != nil {
				fmt.Fprintf(os.Stderr, "\x1b[31mcompaction failed: %v\x1b[0m\n", err)
			}
		}
		history = append(history, map[string]any{"role": "user", "content": line})
		xctx, cancel := context.WithCancel(context.Background())
		cdone := make(chan struct{})
		go watchCancel(keys, cancel, cdone)
		err := run(xctx, &history, cfg)
		close(cdone)
		cancelled := xctx.Err() != nil
		cancel()
		needNL()
		if cancelled {
			fmt.Fprintln(os.Stderr, "interrupted")
		} else if err != nil {
			fmt.Fprintf(os.Stderr, "\x1b[31merror: %v\x1b[0m\n", err)
		}
		saveSession(history) // the history is kept as it is, even after an error
	}
}
