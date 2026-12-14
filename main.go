package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

type config struct {
	baseURL, model, key, session string
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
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
			os.Exit(2)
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
		baseURL: envOr("MINI_BASE_URL", "https://openrouter.ai/api/v1"),
		model:   envOr("MINI_MODEL", "deepseek/deepseek-v4.1-flash-1017"),
		session: fmt.Sprintf("%016x", rand.Int63()),
	}
	if cfg.key = os.Getenv("MINI_API_KEY"); cfg.key == "" {
		k, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".config", "mini", "key"))
		if err != nil {
			return cfg, err
		}
		cfg.key = strings.TrimSpace(string(k))
	}
	return cfg, nil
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
	prompt := flag.String("p", "", "one-shot prompt")
	model := flag.String("m", "", "model id")
	code := flag.Bool("code", false, "codemode on")
	cont := flag.Bool("c", false, "continue the last session of this directory")
	flag.Parse()
	codeMode = *code || os.Getenv("MINI_CODE") == "1"
	var history []map[string]any
	if *cont {
		history = loadSession()
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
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
			os.Exit(1)
		}
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
		go func() {
			<-sigs
			restore()
			os.Exit(1)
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
		os.Exit(1)
	}
	saveSession(history)
}
