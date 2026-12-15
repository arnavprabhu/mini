package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// cmdSpec describes one slash command: its label, menu note and aliases.
type cmdSpec struct {
	name    string
	note    string
	aliases []string
}

// cmdSpecs is the slash command table, in menu order.
var cmdSpecs = []cmdSpec{
	{"/model", "select a model", nil},
	{"/thinking", "set the thinking level", []string{"/effort"}},
	{"/login", "sign in to a provider or add a custom one", nil},
	{"/logout", "remove saved provider credentials", nil},
	{"/settings", "change settings", nil},
	{"/skills", "load or manage skills (.mini / .agents)", nil},
	{"/new", "start a new session", []string{"/clear"}},
	{"/resume", "resume a saved session", nil},
	{"/name", "name the current session", nil},
	{"/session", "show session and usage info", []string{"/status"}},
	{"/fork", "fork from an earlier message", nil},
	{"/clone", "copy the current session", nil},
	{"/compact", "summarize the history now", nil},
	{"/undo", "undo file edits from the last turn", nil},
	{"/copy", "copy the last answer", nil},
	{"/export", "export the session", nil},
	{"/reload", "reload the config file", nil},
	{"/hotkeys", "show the editor keys", nil},
	{"/code", "toggle codemode", nil},
	{"/reasoning", "show or hide model thinking", []string{"/show-thinking"}},
	{"/help", "list commands and notes", nil},
	{"/quit", "quit mini", []string{"/exit"}},
}

// cmdState is the session state shared by the slash commands.
type cmdState struct {
	cfg     *config
	history *[]map[string]any
	keys    <-chan byte
	initial string
	quit    bool
}

// cmdOutcome is what one slash command reports back to the interactive loop.
type cmdOutcome struct {
	quit    bool
	initial string
}

// cmdCfg is the current interactive config, used by slash argument completion.
var cmdCfg *config

// cmdSync points slash completion at cfg and installs the menu and argument completer.
func cmdSync(cfg *config) {
	cmdCfg = cfg
	slashMenu = make([]pickItem, 0, len(cmdSpecs))
	for _, s := range cmdSpecs {
		slashMenu = append(slashMenu, pickItem{s.name, s.note})
	}
	slashArgs = cmdSlashArgs
}

// cmdAllNames returns every menu label and alias, for slashNames and Tab completion.
func cmdAllNames() []string {
	var out []string
	for _, s := range cmdSpecs {
		out = append(out, s.name)
		out = append(out, s.aliases...)
	}
	return out
}

// cmdCanonical maps a command or alias to its canonical command, "" when unknown.
func cmdCanonical(word string) string {
	for _, s := range cmdSpecs {
		if s.name == word {
			return s.name
		}
		for _, a := range s.aliases {
			if a == word {
				return s.name
			}
		}
	}
	return ""
}

// cmdParseLine splits a slash line into its command word and trimmed argument text.
func cmdParseLine(line string) (string, string) {
	t := strings.TrimSpace(line)
	if i := strings.IndexAny(t, " \t\n"); i >= 0 {
		return t[:i], strings.TrimSpace(t[i:])
	}
	return t, ""
}

// cmdExec runs one slash command and returns whether to quit and the next prompt's initial text.
func cmdExec(st *cmdState, line string) cmdOutcome {
	st.initial, st.quit = "", false
	word, rest := cmdParseLine(line)
	switch cmdCanonical(word) {
	case "/quit":
		st.quit = true
	case "/help":
		cmdHelp()
	case "/code":
		cmdCode()
	case "/reasoning":
		cmdReasoning(rest)
	case "/thinking":
		cmdThinking(st, rest)
	case "/model":
		cmdModel(st, rest)
	case "/login":
		cmdLogin(st, rest)
	case "/logout":
		cmdLogout(st, rest)
	case "/settings":
		cmdSettings(st)
	case "/skills":
		cmdSkills(st, rest)
	case "/new":
		cmdNew(st)
	case "/resume":
		cmdResume(st)
	case "/name":
		cmdName(st, rest)
	case "/session":
		fmt.Fprintln(os.Stderr, statusText(*st.cfg, *st.history))
	case "/fork":
		cmdFork(st)
	case "/clone":
		cmdClone(st)
	case "/compact":
		cmdCompact(st, rest)
	case "/undo":
		cmdUndo()
	case "/copy":
		cmdCopy(st)
	case "/export":
		cmdExport(st, rest)
	case "/reload":
		cmdReload(st)
	case "/hotkeys":
		cmdHotkeys()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %s (try /help)\n", word)
	}
	return cmdOutcome{st.quit, st.initial}
}

// cmdHelp prints one line per command with its note.
func cmdHelp() {
	for _, s := range cmdSpecs {
		fmt.Fprintf(os.Stderr, "%s\t%s\n", s.name, s.note)
	}
}

// cmdCode toggles codemode and rebuilds the system prompt.
func cmdCode() {
	codeMode = !codeMode
	resetSystemPrompt()
	state := "off"
	if codeMode {
		state = "on"
	}
	fmt.Fprintf(os.Stderr, "codemode %s\n", state)
}

// cmdReasoning enables, disables, or toggles showing the model's thinking, and saves MINI_THINK.
func cmdReasoning(arg string) {
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "":
		showReasoning = !showReasoning
	case "on", "1", "true", "enable":
		showReasoning = true
	case "off", "0", "false", "disable":
		showReasoning = false
	default:
		cmdErr(errors.New("use /reasoning [on|off]"))
		return
	}
	val, state := "0", "off"
	if showReasoning {
		val, state = "1", "on"
	}
	if err := saveSetting("MINI_THINK", val); err != nil {
		cmdErr(err)
	}
	fmt.Fprintf(os.Stderr, "reasoning %s\n", state)
}

// cmdRefHasLevel reports whether a model reference ends with an explicit thinking level.
func cmdRefHasLevel(ref string) bool {
	rest := ref
	if i := strings.Index(ref, "/"); i >= 0 {
		if _, ok := findProvider(ref[:i]); ok {
			rest = ref[i+1:]
		}
	}
	if j := strings.LastIndex(rest, ":"); j >= 0 && thinkIsLevel(rest[j+1:]) {
		return true
	}
	return false
}

// cmdReportChange prints the model line, any clamp note and any env override warning.
func cmdReportChange(st *cmdState, clamped bool) {
	c := *st.cfg
	fmt.Fprintf(os.Stderr, "model: %s/%s · thinking: %s\n", c.provider, c.model, c.effort)
	if clamped {
		fmt.Fprintf(os.Stderr, "thinking level clamped to %s\n", c.effort)
	}
	if envs := envOverrides(); len(envs) > 0 {
		fmt.Fprintf(os.Stderr, "warning: %s override the saved choice on the next start\n", strings.Join(envs, ", "))
	}
}

// cmdApplyModel selects and saves a model reference and reports the result.
func cmdApplyModel(st *cmdState, ref string) bool {
	old := *st.cfg
	err := selectModel(st.cfg, ref, true)
	if err != nil && !errors.Is(err, errNoKey) {
		cmdErr(err)
		return false
	}
	if err != nil {
		cmdErr(err)
	}
	clamped := !cmdRefHasLevel(ref) && thinkNormalize(old.effort) != thinkNormalize(st.cfg.effort)
	cmdReportChange(st, clamped)
	return true
}

// cmdFetchModels lists models under the key watcher; ok is false when cancelled.
func cmdFetchModels(st *cmdState, c config) ([]modelInfo, bool, error) {
	var models []modelInfo
	var err error
	cancelled, typed := underKeys(st.keys, func(ctx context.Context) {
		uiWait("loading models")
		defer uiWait("")
		models, err = listModels(ctx, c)
	})
	if typed != "" {
		st.initial += typed
	}
	if cancelled {
		return nil, false, nil
	}
	return models, true, err
}

// cmdModelNote is the picker note of one model: display name and thinking levels.
func cmdModelNote(m modelInfo) string {
	var parts []string
	if m.name != "" {
		parts = append(parts, m.name)
	}
	if len(m.levels) > 0 {
		parts = append(parts, strings.Join(m.levels, " "))
	}
	return strings.Join(parts, " · ")
}

// cmdModel handles /model with or without a model reference.
func cmdModel(st *cmdState, ref string) {
	if ref != "" {
		cmdApplyModel(st, ref)
		return
	}
	cmdModelPick(st, *st.cfg)
}

// cmdModelPick shows the model picker for active's provider, switching providers when asked.
func cmdModelPick(st *cmdState, active config) bool {
	for {
		models, ok, err := cmdFetchModels(st, active)
		if !ok {
			fmt.Fprintln(os.Stderr, "interrupted")
			return false
		}
		if err != nil {
			cmdErr(err)
			if active.provider == st.cfg.provider {
				fmt.Fprintln(os.Stderr, "type /model <id> to set a model by name")
			} else {
				fmt.Fprintf(os.Stderr, "type /model %s/<id> to set a model by name\n", active.provider)
			}
			models = nil
		}
		var items []pickItem
		current := -1
		for i, m := range models {
			items = append(items, pickItem{m.id, cmdModelNote(m)})
			if m.id == active.model {
				current = i
			}
		}
		var others []provider
		for _, p := range providers() {
			if p.name == active.provider {
				continue
			}
			others = append(others, p)
			note := "switch provider"
			if p.label != "" {
				note = p.label
			}
			if p.needsKey && providerKey(p) == "" {
				if p.oauth {
					note += " · not signed in"
				} else {
					note += " · no key"
				}
			}
			items = append(items, pickItem{p.name + "/", note})
		}
		if len(items) == 0 {
			return false
		}
		idx, picked := pickOne(st.keys, os.Stdout, "model for "+active.provider, items, current, termWidth())
		if !picked {
			return false
		}
		if idx < len(models) {
			cmdApplyModel(st, active.provider+"/"+models[idx].id)
			return true
		}
		p := others[idx-len(models)]
		if p.needsKey && providerKey(p) == "" {
			if p.oauth {
				if !cmdLoginOAuth(st, p) {
					return false
				}
			} else {
				key, ok := readSecret(st.keys, os.Stdout, "API key for "+p.name+": ")
				if !ok || strings.TrimSpace(key) == "" {
					return false
				}
				p.key = strings.TrimSpace(key)
				if !cmdLoginSave(st, p) {
					return false
				}
			}
		}
		if np, ok := findProvider(p.name); ok {
			p = np
		}
		active = *st.cfg
		active.provider, active.baseURL, active.key = p.name, p.url, providerKey(p)
		active.model = p.model
		if active.model == "" {
			active.model = modelDefault(p.name)
		}
	}
}

// cmdLogin handles /login with or without a provider name.
func cmdLogin(st *cmdState, arg string) {
	if arg != "" {
		p, ok := findProvider(arg)
		if !ok {
			cmdErr(fmt.Errorf("unknown provider %s", arg))
			return
		}
		cmdLoginProvider(st, p)
		return
	}
	all := providers()
	items := make([]pickItem, 0, len(all)+1)
	current := -1
	for i, p := range all {
		if p.name == st.cfg.provider {
			current = i
		}
		head := p.url
		if p.label != "" {
			head = p.label
		}
		var status string
		if p.oauth {
			if providerKey(p) != "" {
				status = "OAuth · signed in"
			} else {
				status = "OAuth · not signed in"
			}
		} else {
			status = "no key needed"
			if providerKey(p) != "" {
				status = "key set"
			} else if p.needsKey {
				status = "no key"
			}
		}
		items = append(items, pickItem{p.name, head + " · " + status})
	}
	items = append(items, pickItem{"add a custom provider", "Base URL + optional API key (OpenAI format only)"})
	idx, ok := pickOne(st.keys, os.Stdout, "provider login", items, current, termWidth())
	if !ok {
		return
	}
	if idx == len(all) {
		cmdLoginCustom(st)
		return
	}
	cmdLoginProvider(st, all[idx])
}

// cmdLoginProvider authenticates with p (OAuth or API key), checks it and makes it current.
func cmdLoginProvider(st *cmdState, p provider) bool {
	if p.oauth {
		if !cmdLoginOAuth(st, p) {
			return false
		}
		if np, ok := findProvider(p.name); ok {
			p = np
		}
		cmdMakeCurrent(st, p)
		return true
	}
	prompt := "API key for " + p.name + ": "
	if !p.needsKey {
		prompt = "API key for " + p.name + " (optional, Enter to skip): "
	}
	key, ok := readSecret(st.keys, os.Stdout, prompt)
	key = strings.TrimSpace(key)
	if !ok || (key == "" && p.needsKey) {
		return false
	}
	if key != "" {
		p.key = key
		if !cmdLoginSave(st, p) {
			return false
		}
		if np, ok := findProvider(p.name); ok {
			p = np
		}
	}
	cmdMakeCurrent(st, p)
	return true
}

// cmdLoginOAuth signs in to an OAuth subscription provider (Codex Subscription or SuperGrok).
func cmdLoginOAuth(st *cmdState, p provider) bool {
	if extTok, extPath, ok := oauthExternalToken(p.name); ok && !oauthHasSavedToken(p.name) {
		items := []pickItem{
			{"use existing CLI login", extPath},
			{"sign in with browser", "OAuth sign-in for " + p.label},
		}
		idx, picked := pickOne(st.keys, os.Stdout, p.label+" sign-in", items, 0, termWidth())
		if !picked {
			return false
		}
		if idx == 0 {
			if err := oauthSaveToken(p.name, extTok); err != nil {
				cmdErr(err)
				return false
			}
			cmdOAuthVerify(st, p)
			return true
		}
	}
	var tok oauthToken
	var err error
	switch p.name {
	case "codex":
		verifier, challenge, state, perr := pkcePair()
		if perr != nil {
			cmdErr(perr)
			return false
		}
		authURL := codexBuildAuthURL(challenge, state)
		ln, lerr := net.Listen("tcp", codexRedirectAddr)
		if lerr == nil {
			cancelled, typed := underKeys(st.keys, func(ctx context.Context) {
				tok, err = codexOAuthWait(ctx, ln, os.Stderr, verifier, state, authURL)
			})
			if typed != "" {
				st.initial += typed
			}
			if cancelled {
				fmt.Fprintln(os.Stderr, "interrupted")
				return false
			}
		} else {
			fmt.Fprintf(os.Stderr, "Open this URL to sign in with ChatGPT Sub:\n  %s\n", authURL)
			_ = openBrowserFn(authURL)
			raw, ok := readLine(st.keys, os.Stdout, "paste redirect URL or code: ", "", nil, termWidth())
			if !ok {
				return false
			}
			var code string
			code, err = parseAuthCallback(raw, state)
			if err == nil {
				uiWait("exchanging token")
				tok, err = codexExchangeCode(context.Background(), code, verifier)
				uiWait("")
			}
		}
	case "supergrok":
		cancelled, typed := underKeys(st.keys, func(ctx context.Context) {
			tok, err = grokDeviceLogin(ctx, os.Stderr)
		})
		if typed != "" {
			st.initial += typed
		}
		if cancelled {
			fmt.Fprintln(os.Stderr, "interrupted")
			return false
		}
	default:
		cmdErr(fmt.Errorf("provider %s does not support OAuth sign-in", p.name))
		return false
	}
	if err != nil {
		cmdErr(err)
		return false
	}
	if err := oauthSaveToken(p.name, tok); err != nil {
		cmdErr(err)
		return false
	}
	cmdOAuthVerify(st, p)
	return true
}

// cmdOAuthVerify checks a newly saved OAuth token by listing models and prints the outcome.
func cmdOAuthVerify(st *cmdState, p provider) {
	c := config{provider: p.name, baseURL: p.url, key: providerKey(p)}
	uiWait("checking login")
	models, err := listModels(context.Background(), c)
	uiWait("")
	if err != nil {
		fmt.Fprintln(os.Stderr, red(fmt.Sprintf("error: %v; credentials were saved; /logout %s removes them", err, p.name)))
		return
	}
	fmt.Fprintf(os.Stderr, "logged in to %s (%d models)\n", p.name, len(models))
}

// cmdLoginSave saves a provider, checks its key by listing models, and reports the result.
func cmdLoginSave(st *cmdState, p provider) bool {
	if err := saveProvider(p); err != nil {
		cmdErr(err)
		return false
	}
	c := config{provider: p.name, baseURL: p.url, key: providerKey(p)}
	uiWait("checking key")
	models, err := listModels(context.Background(), c)
	uiWait("")
	if err != nil {
		fmt.Fprintln(os.Stderr, red(fmt.Sprintf("error: %v; the key was saved; /logout %s removes it", err, p.name)))
	} else {
		fmt.Fprintf(os.Stderr, "logged in to %s (%d models)\n", p.name, len(models))
	}
	return true
}

// cmdLoginCustom asks for a custom provider's name, URL and optional key, then logs in.
func cmdLoginCustom(st *cmdState) bool {
	name, ok := readLine(st.keys, os.Stdout, "provider name: ", "", nil, termWidth())
	name = strings.TrimSpace(name)
	if !ok {
		return false
	}
	if !provValidName(name) {
		cmdErr(fmt.Errorf("invalid provider name %q (use lower-case letters, digits, - and _)", name))
		return false
	}
	url, ok := readLine(st.keys, os.Stdout, "base URL: ", "", nil, termWidth())
	url = strings.TrimSpace(url)
	if !ok {
		return false
	}
	if url == "" {
		cmdErr(errors.New("base URL is required"))
		return false
	}
	url = strings.TrimRight(url, "/")
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		cmdErr(errors.New("base URL must start with http:// or https://"))
		return false
	}
	key, ok := readSecret(st.keys, os.Stdout, "API key for "+name+" (optional, Enter to skip): ")
	if !ok {
		return false
	}
	p := provider{name: name, url: url, key: strings.TrimSpace(key)}
	if !cmdLoginSave(st, p) {
		return false
	}
	if np, ok := findProvider(name); ok {
		p = np
	}
	cmdMakeCurrent(st, p)
	return true
}

// cmdMakeCurrent switches to p: its saved model (or opencode default), else the model picker.
func cmdMakeCurrent(st *cmdState, p provider) {
	if p.model != "" || p.name == "opencode" {
		cmdApplyModel(st, p.name+"/")
		return
	}
	active := *st.cfg
	active.provider, active.baseURL, active.key, active.model = p.name, p.url, providerKey(p), modelDefault(p.name)
	cmdModelPick(st, active)
}

// cmdLogout handles /logout with or without a provider name.
func cmdLogout(st *cmdState, arg string) {
	if arg != "" {
		cmdLogoutName(st, arg)
		return
	}
	var items []pickItem
	var names []string
	current := -1
	for _, p := range providers() {
		if !providerHasSavedAuth(p) {
			continue
		}
		if p.name == st.cfg.provider {
			current = len(items)
		}
		note := p.url
		if p.label != "" {
			note = p.label
		}
		items = append(items, pickItem{p.name, note})
		names = append(names, p.name)
	}
	if len(items) == 0 {
		fmt.Fprintln(os.Stderr, "no saved provider credentials")
		return
	}
	idx, ok := pickOne(st.keys, os.Stdout, "log out of a provider", items, current, termWidth())
	if !ok {
		return
	}
	cmdLogoutName(st, names[idx])
}

// cmdLogoutName removes a provider's stored key/OAuth token and updates the current key if needed.
func cmdLogoutName(st *cmdState, name string) {
	p, ok := findProvider(name)
	if !ok {
		cmdErr(fmt.Errorf("unknown provider %s", name))
		return
	}
	had := p.key != ""
	if err := removeProviderKey(name); err != nil {
		cmdErr(err)
		return
	}
	if p.oauth || p.name == "clinepass" {
		hadOAuth, err := oauthDeleteToken(name)
		if err != nil {
			cmdErr(err)
			return
		}
		had = had || hadOAuth
	}
	if had {
		fmt.Fprintf(os.Stderr, "logged out of %s\n", name)
	} else {
		fmt.Fprintf(os.Stderr, "no saved credentials for %s\n", name)
	}
	if name != st.cfg.provider {
		return
	}
	if np, ok := findProvider(name); ok {
		p = np
	} else {
		p.key = ""
	}
	st.cfg.key = providerKey(p)
	if st.cfg.key != "" {
		if p.oauth || p.name == "clinepass" {
			if _, extPath, ok := oauthExternalToken(name); ok {
				fmt.Fprintf(os.Stderr, "credentials for %s still come from %s\n", name, extPath)
				return
			}
		}
		fmt.Fprintf(os.Stderr, "key for %s still comes from the environment or ~/.config/mini/key\n", name)
	}
}

// cmdThinking handles /thinking with a level or with the level picker.
func cmdThinking(st *cmdState, level string) {
	if level != "" {
		if err := setThinking(st.cfg, level, true); err != nil {
			cmdErr(err)
			return
		}
		fmt.Fprintf(os.Stderr, "thinking: %s\n", st.cfg.effort)
		return
	}
	if _, ok := modelCachedLevels(*st.cfg); !ok {
		if _, ok, err := cmdFetchModels(st, *st.cfg); !ok {
			fmt.Fprintln(os.Stderr, "interrupted")
			return
		} else if err != nil {
			// Fall back to all levels without printing the fetch error.
			_ = err
		}
	}
	levels := modelLevels(*st.cfg)
	items := make([]pickItem, len(levels))
	current := 0
	for i, l := range levels {
		items[i] = pickItem{l, ""}
		if thinkNormalize(l) == thinkNormalize(st.cfg.effort) {
			current = i
		}
	}
	idx, ok := pickOne(st.keys, os.Stdout, "thinking level", items, current, termWidth())
	if !ok {
		return
	}
	if err := setThinking(st.cfg, levels[idx], true); err != nil {
		cmdErr(err)
		return
	}
	fmt.Fprintf(os.Stderr, "thinking: %s\n", st.cfg.effort)
}

// cmdSettings shows the settings picker until Esc; picking an item runs it and returns.
func cmdSettings(st *cmdState) {
	sel := 0
	for {
		code, reason := "off", "off"
		if codeMode {
			code = "on"
		}
		if showReasoning {
			reason = "on"
		}
		loginNote := st.cfg.provider
		if p, ok := findProvider(st.cfg.provider); ok && p.needsKey && st.cfg.key == "" {
			if p.oauth {
				loginNote += " · not signed in"
			} else {
				loginNote += " · no key"
			}
		}
		items := []pickItem{
			{"model", st.cfg.provider + "/" + st.cfg.model},
			{"thinking level", st.cfg.effort},
			{"provider login", loginNote},
			{"codemode", code},
			{"show thinking", reason + " · reasoning"},
		}
		idx, ok := pickOne(st.keys, os.Stdout, "settings", items, sel, termWidth())
		if !ok {
			return
		}
		sel = idx
		switch idx {
		case 0:
			cmdModel(st, "")
		case 1:
			cmdThinking(st, "")
		case 2:
			cmdLogin(st, "")
		case 3:
			cmdCode()
		case 4:
			cmdReasoning("")
		}
	}
}

// cmdCompact compacts the history through compactWith with optional instructions.
func cmdCompact(st *cmdState, instructions string) {
	if err := cfgKeyError(*st.cfg); err != nil {
		cmdErr(err)
		return
	}
	var cerr error
	cancelled, typed := underKeys(st.keys, func(ctx context.Context) {
		cerr = compactAndSaveWith(ctx, st.history, *st.cfg, instructions)
	})
	if typed != "" {
		st.initial += typed
	}
	if cancelled {
		fmt.Fprintln(os.Stderr, "interrupted")
		return
	}
	if cerr != nil {
		cmdErr(cerr)
	}
}

// cmdUndo reverts file edits made during the most recent turn.
func cmdUndo() {
	restored, removed, err := undoPop()
	if err != nil && len(restored) == 0 && len(removed) == 0 {
		fmt.Fprintln(os.Stderr, err.Error())
		return
	}
	cwd, _ := os.Getwd()
	home := homeDir()
	for _, p := range restored {
		fmt.Fprintf(os.Stderr, "restored %s\n", shortPath(p, cwd, home))
	}
	for _, p := range removed {
		fmt.Fprintf(os.Stderr, "removed %s\n", shortPath(p, cwd, home))
	}
	if err != nil {
		cmdErr(err)
	}
}

// cmdCopy copies the last assistant answer to the clipboard.
func cmdCopy(st *cmdState) {
	text := sessLastAnswer(*st.history)
	if text == "" {
		fmt.Fprintln(os.Stderr, "nothing to copy")
		return
	}
	if err := sessCopy(text); err != nil {
		cmdErr(err)
		return
	}
	fmt.Fprintln(os.Stderr, "copied")
}

// cmdExport exports the session to path, expanding a leading ~/, and prints the written path.
func cmdExport(st *cmdState, path string) {
	path = strings.TrimSpace(path)
	if path == "~" {
		path = homeDir()
	} else if strings.HasPrefix(path, "~/") {
		path = filepath.Join(homeDir(), path[2:])
	}
	written, err := sessExport(*st.history, path)
	if err != nil {
		cmdErr(err)
		return
	}
	fmt.Fprintln(os.Stderr, written)
}

// cmdCheckTrust prompts to trust a never-seen-before folder on interactive startup.
// Returns false if the user chose to quit.
func cmdCheckTrust(st *cmdState) bool {
	cwd, err := os.Getwd()
	if err != nil || cwd == "" {
		return true
	}
	if isDirTrusted(cwd) {
		sessionTrustChecked = true
		sessionTrusted = true
		return true
	}
	root := trustRoot(cwd)
	fmt.Fprintf(os.Stderr, "Do you trust the files in this folder?\n  %s\n", root)
	fmt.Fprintln(os.Stderr, dim("mini will load project instructions and skills from .mini and .agents here."))
	items := []pickItem{
		{"Yes, trust this folder", "remember and load .mini and .agents skills"},
		{"No, skip project files", "use global skills only for this session"},
		{"No, exit", "quit mini"},
	}
	idx, ok := pickOne(st.keys, os.Stdout, "trust folder", items, 0, termWidth())
	if !ok || idx == 1 {
		sessionTrustChecked = true
		sessionTrusted = false
		resetSystemPrompt()
		return true
	}
	if idx == 2 {
		return false
	}
	if err := trustDir(cwd); err != nil {
		cmdErr(err)
	}
	sessionTrustChecked = true
	sessionTrusted = true
	resetSystemPrompt()
	return true
}

// cmdSkills handles /skills [list|trust|clear|off <name>|<name> [prompt]].
func cmdSkills(st *cmdState, rest string) {
	cwd, _ := os.Getwd()
	home := homeDir()
	rest = strings.TrimSpace(rest)

	if rest == "clear" {
		skillClearActive()
		fmt.Fprintln(os.Stderr, "cleared active skills")
		return
	}
	if rest == "trust" {
		if err := trustDir(cwd); err != nil {
			cmdErr(err)
			return
		}
		sessionTrustChecked = true
		sessionTrusted = true
		resetSystemPrompt()
		proj := projectOnlySkills(cwd)
		fmt.Fprintf(os.Stderr, "trusted %s (%d project skills)\n", trustRoot(cwd), len(proj))
		return
	}
	if rest == "list" {
		skills := discoverSkills(cwd, isProjectTrusted(cwd))
		if len(skills) == 0 {
			fmt.Fprintln(os.Stderr, "no skills found in .mini/skills, .agents/skills, or ~/.config/mini/skills")
		} else {
			for _, sk := range skills {
				tag := sk.source
				if skillIsActive(sk.name) {
					tag += " · active"
				}
				if sk.description != "" {
					fmt.Fprintf(os.Stderr, "%s\t%s (%s)\n", sk.name, sk.description, tag)
				} else {
					fmt.Fprintf(os.Stderr, "%s\t(%s)\n", sk.name, tag)
				}
			}
		}
		if !isProjectTrusted(cwd) {
			if proj := projectOnlySkills(cwd); len(proj) > 0 {
				fmt.Fprintf(os.Stderr, "note: %d project skills in .mini/.agents skipped (folder not trusted; run /skills trust)\n", len(proj))
			}
		}
		return
	}
	if strings.HasPrefix(rest, "off ") {
		name := strings.TrimSpace(rest[4:])
		if skillDeactivate(name) {
			fmt.Fprintf(os.Stderr, "deactivated skill: %s\n", name)
		} else {
			fmt.Fprintf(os.Stderr, "skill %s is not active\n", name)
		}
		return
	}
	if rest != "" {
		name, prompt := rest, ""
		if i := strings.IndexAny(rest, " \t\n"); i >= 0 {
			name, prompt = rest[:i], strings.TrimSpace(rest[i:])
		}
		skills := discoverSkills(cwd, isProjectTrusted(cwd))
		var found *skill
		for i := range skills {
			if skills[i].name == name {
				found = &skills[i]
				break
			}
		}
		if found == nil && !isProjectTrusted(cwd) {
			for _, sk := range projectOnlySkills(cwd) {
				if sk.name == name {
					if !cmdCheckTrust(st) {
						st.quit = true
						return
					}
					if isProjectTrusted(cwd) {
						s := sk
						found = &s
					}
					break
				}
			}
		}
		if found == nil {
			cmdErr(fmt.Errorf("unknown skill %q (run /skills to list available skills)", name))
			return
		}
		skillActivate(*found)
		fmt.Fprintf(os.Stderr, "activated skill: %s (%s)\n", found.name, shortPath(found.path, cwd, home))
		if prompt != "" {
			if err := cfgKeyError(*st.cfg); err != nil {
				cmdErr(err)
				return
			}
			*st.history = append(*st.history, map[string]any{"role": "user", "content": prompt})
			var rerr error
			cancelled, typed := underKeys(st.keys, func(ctx context.Context) {
				rerr = run(ctx, st.history, *st.cfg)
			})
			st.initial += typed
			needNL()
			if cancelled {
				fmt.Fprintln(os.Stderr, "interrupted")
			} else if rerr != nil {
				cmdErr(rerr)
			}
			saveSession(*st.history)
		}
		return
	}

	// Interactive picker loop (re-opens immediately if user chooses to trust the folder).
	for {
		trusted := isProjectTrusted(cwd)
		skills := discoverSkills(cwd, trusted)
		var untrustedProj []skill
		if !trusted {
			untrustedProj = projectOnlySkills(cwd)
		}
		if len(skills) == 0 && len(untrustedProj) == 0 {
			fmt.Fprintln(os.Stderr, "no skills found in .mini/skills, .agents/skills, or ~/.config/mini/skills")
			return
		}
		var items []pickItem
		hasTrustRow := len(untrustedProj) > 0
		if hasTrustRow {
			items = append(items, pickItem{
				"trust this folder",
				fmt.Sprintf("load %d project skills from .mini / .agents", len(untrustedProj)),
			})
		}
		for _, sk := range skills {
			var parts []string
			if sk.description != "" {
				parts = append(parts, sk.description)
			}
			parts = append(parts, sk.source)
			if skillIsActive(sk.name) {
				parts = append(parts, "active")
			}
			items = append(items, pickItem{sk.name, strings.Join(parts, " · ")})
		}
		idx, ok := pickOne(st.keys, os.Stdout, "skills", items, 0, termWidth())
		if !ok {
			return
		}
		if hasTrustRow && idx == 0 {
			if err := trustDir(cwd); err != nil {
				cmdErr(err)
				return
			}
			sessionTrustChecked = true
			sessionTrusted = true
			resetSystemPrompt()
			mcpInit(context.Background(), cwd, true)
			fmt.Fprintf(os.Stderr, "trusted %s\n", trustRoot(cwd))
			continue
		}
		if hasTrustRow {
			idx--
		}
		sk := skills[idx]
		if skillIsActive(sk.name) {
			skillDeactivate(sk.name)
			fmt.Fprintf(os.Stderr, "deactivated skill: %s\n", sk.name)
		} else {
			skillActivate(sk)
			fmt.Fprintf(os.Stderr, "activated skill: %s (%s)\n", sk.name, shortPath(sk.path, cwd, home))
		}
		return
	}
}

// cmdReload re-reads the config file, keeping the session id, and prints the model line.
func cmdReload(st *cmdState) {
	settings = nil
	next, err := loadConfig()
	if err != nil && !errors.Is(err, errNoKey) {
		cmdErr(err)
		return
	}
	next.session = st.cfg.session
	*st.cfg = next
	showReasoning = setting("MINI_THINK", "") == "1"
	codeMode = setting("MINI_CODE", "") == "1"
	resetSystemPrompt()
	if cwd, err := os.Getwd(); err == nil {
		mcpInit(context.Background(), cwd, isProjectTrusted(cwd))
	}
	fmt.Fprintf(os.Stderr, "model: %s/%s · thinking: %s\n", next.provider, next.model, next.effort)
}
