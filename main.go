package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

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

// flagArgError rejects -r combined with a prompt or piped input.
func flagArgError(resume bool, prompt string, piped bool) error {
	if !resume {
		return nil
	}
	if prompt != "" {
		return errors.New("-r cannot be combined with -p")
	}
	if piped {
		return errors.New("-r cannot be combined with piped input")
	}
	return nil
}

// exitNow restores the console before exiting: os.Exit skips deferred calls.
func exitNow(code int) {
	mcpCloseAll()
	sysOutputRestore()
	os.Exit(code)
}

// modelLine formats one model list entry for -list-models.
func modelLine(m modelInfo) string {
	parts := []string{m.id}
	if m.name != "" {
		parts = append(parts, m.name)
	}
	if len(m.levels) > 0 {
		parts = append(parts, "["+strings.Join(m.levels, " ")+"]")
	}
	return strings.Join(parts, "  ")
}

// resolveProviderModelRef applies -provider to -m/-model without double-prefixing.
func resolveProviderModelRef(provName, modelRef string) string {
	if modelRef == "" {
		return provName + "/"
	}
	if strings.HasPrefix(modelRef, provName+"/") {
		return modelRef
	}
	return provName + "/" + modelRef
}

func main() {
	sysOutputSetup()
	defer sysOutputRestore()
	defer mcpCloseAll()
	if len(os.Args) > 1 {
		if os.Args[1] == "update" {
			target := ""
			if len(os.Args) > 2 {
				if os.Args[2] == "-h" || os.Args[2] == "--help" {
					fmt.Fprintln(os.Stderr, "usage: mini update [version]")
					return
				}
				target = os.Args[2]
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			if err := runUpdate(ctx, target, "", os.Stdout); err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				exitNow(1)
			}
			return
		}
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
	var modelRef string
	flag.StringVar(&modelRef, "m", "", "model, provider/model or provider/model:level")
	flag.StringVar(&modelRef, "model", "", "same as -m")
	providerFlag := flag.String("provider", "", "provider name")
	thinking := flag.String("thinking", "", "thinking level")
	list := flag.Bool("list-models", false, "list the provider's models and exit")
	code := flag.Bool("code", false, "codemode on")
	cont := flag.Bool("c", false, "continue the last session of this directory")
	resume := flag.Bool("r", false, "start with the session picker")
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
	if err := flagArgError(*resume, *prompt, stdinNotTerminal()); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		exitNow(2)
	}
	codeMode = *code || setting("MINI_CODE", "") == "1"
	if *verbose {
		showReasoning = true
	}
	var history []map[string]any
	if *cont && !*resume {
		history = loadSession()
	}
	cfg, err := loadConfig()
	if err != nil && !errors.Is(err, errNoKey) {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		exitNow(1)
	}
	if *providerFlag != "" {
		p, ok := findProvider(*providerFlag)
		if !ok {
			fmt.Fprintf(os.Stderr, "error: unknown provider %s\n", *providerFlag)
			exitNow(1)
		}
		if *list && modelRef == "" {
			cfg.provider, cfg.baseURL, cfg.key = p.name, p.url, providerKey(p)
		} else {
			modelRef = resolveProviderModelRef(p.name, modelRef)
		}
	}
	if modelRef != "" {
		if err := selectModel(&cfg, modelRef, false); err != nil && !errors.Is(err, errNoKey) {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			exitNow(1)
		}
	}
	if *thinking != "" {
		if err := setThinking(&cfg, *thinking, false); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			exitNow(1)
		}
	}
	if *list {
		if cfg.provider != "openrouter" && cfg.provider != "clinepass" {
			if err := cfgKeyError(cfg); err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				exitNow(1)
			}
		}
		models, err := listModels(context.Background(), cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			exitNow(1)
		}
		filter := ""
		if flag.NArg() > 0 {
			filter = strings.ToLower(flag.Arg(0))
		}
		for _, m := range models {
			if filter != "" &&
				!strings.Contains(strings.ToLower(m.id), filter) &&
				!strings.Contains(strings.ToLower(m.name), filter) {
				continue
			}
			fmt.Println(modelLine(m))
		}
		return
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
		interactive(cfg, history, *resume)
		restore()
		return
	}
	if err := cfgKeyError(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		exitNow(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if cwd, err := os.Getwd(); err == nil {
		mcpInit(ctx, cwd, isProjectTrusted(cwd))
	}
	msg, _ := buildUserMessage(*prompt)
	history = append(history, msg)
	if err := run(ctx, &history, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		exitNow(1)
	}
	saveSession(history)
}
