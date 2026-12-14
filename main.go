package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

type config struct {
	baseURL, model, effort, key, session string
}

// version is the release tag, set by the linker; "dev" for a local build.
var version = "dev"

// versionLine is the one line printed by -version.
func versionLine(v string) string {
	return fmt.Sprintf("mini %s %s/%s", v, runtime.GOOS, runtime.GOARCH)
}

// homeDir is $HOME when set, else os.UserHomeDir, else ".".
func homeDir() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	return "."
}

// settings is the parsed ~/.config/mini/config; nil until the file was read.
var settings map[string]string

// readSettings parses the NAME=value lines of ~/.config/mini/config.
func readSettings() map[string]string {
	m := map[string]string{}
	data, err := os.ReadFile(filepath.Join(homeDir(), ".config", "mini", "config"))
	if err != nil {
		return m
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			m[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return m
}

// setting looks a setting up in the environment, then the config file, then def.
func setting(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	if settings == nil {
		settings = readSettings()
	}
	if v := settings[name]; v != "" {
		return v
	}
	return def
}

// stdinNotTerminal reports whether os.Stdin.Stat() succeeded and stdin is a pipe or a file.
func stdinNotTerminal() bool {
	st, err := os.Stdin.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice == 0
}

// runToolCLI maps positional args onto params and runs one tool.
func runToolCLI(ctx context.Context, t tool, args []string) (string, error) {
	a := map[string]any{}
	stdinUsed := false
	for i, p := range t.params {
		var v string
		switch {
		case i < len(args) && i == len(t.params)-1 && len(args) > len(t.params):
			v = strings.Join(args[i:], " ") // extras join the last param
		case i < len(args):
			v = args[i]
		case !p.req:
			continue
		case !stdinUsed && stdinNotTerminal():
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				return "", err
			}
			v = string(b)
			stdinUsed = true
		default:
			fmt.Fprintf(os.Stderr, "usage: mini %s <param> [param]...\n", t.name)
			exitNow(2)
		}
		switch p.typ {
		case "integer":
			n, err := strconv.Atoi(v)
			if err != nil {
				return "", fmt.Errorf("param %s: not an integer", p.name)
			}
			a[p.name] = float64(n)
		case "boolean":
			n, err := strconv.ParseBool(v)
			if err != nil {
				return "", fmt.Errorf("param %s: not a boolean", p.name)
			}
			a[p.name] = n
		default:
			a[p.name] = v
		}
	}
	return t.fn(ctx, a)
}

func loadConfig() (config, error) {
	cfg := config{
		baseURL: setting("MINI_BASE_URL", "https://opencode.ai/inference/go/openai/v1"),
		model:   setting("MINI_MODEL", "deepseek-v4.1-flash"),
		effort:  setting("MINI_EFFORT", "high"),
		key:     setting("MINI_API_KEY", ""),
		session: fmt.Sprintf("%016x", rand.Int63()),
	}
	if cfg.key == "" {
		if k, err := os.ReadFile(filepath.Join(homeDir(), ".config", "mini", "key")); err == nil {
			cfg.key = strings.TrimSpace(string(k))
		}
	}
	if cfg.key == "" {
		return cfg, errors.New("no API key: set MINI_API_KEY or put the key in ~/.config/mini/key")
	}
	return cfg, nil
}

// exitNow restores the console before exiting: os.Exit skips deferred calls.
func exitNow(code int) {
	sysOutputRestore()
	os.Exit(code)
}

func main() {
	sysOutputSetup()
	defer sysOutputRestore()
	if len(os.Args) > 1 {
		if t := findTool(os.Args[1]); t != nil {
			res, err := runToolCLI(context.Background(), *t, os.Args[2:])
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				exitNow(1)
			}
			if res != "" && !strings.HasSuffix(res, "\n") {
				res += "\n"
			}
			fmt.Print(res)
			return
		}
	}
	flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	prompt := flag.String("p", "", "one-shot prompt")
	model := flag.String("m", "", "model id")
	code := flag.Bool("code", false, "codemode on")
	cont := flag.Bool("c", false, "continue the last session of this directory")
	verbose := flag.Bool("v", false, "show the model's reasoning")
	showVersion := flag.Bool("version", false, "print the version and exit")
	if err := flag.CommandLine.Parse(os.Args[1:]); err != nil {
		if err == flag.ErrHelp {
			return
		}
		exitNow(2)
	}
	if *showVersion {
		fmt.Println(versionLine(version))
		return
	}
	codeMode = *code || setting("MINI_CODE", "") == "1"
	if *verbose {
		showReasoning = true
	}
	var history []map[string]any
	if *cont {
		history = loadSession()
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		exitNow(1)
	}
	if *model != "" {
		cfg.model = *model
	}
	if *prompt == "" && stdinNotTerminal() {
		b, _ := io.ReadAll(os.Stdin)
		*prompt = string(b)
	}
	if *prompt == "" {
		if err := terminalSetup(); err != nil {
			fmt.Fprintln(os.Stderr, "error: stdin is not a terminal")
			exitNow(1)
		}
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
		go func() {
			<-sigs
			restore()
			exitNow(1)
		}()
		interactive(cfg, history)
		restore()
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	history = append(history, map[string]any{"role": "user", "content": *prompt})
	if err := run(ctx, &history, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		exitNow(1)
	}
	saveSession(history)
}
