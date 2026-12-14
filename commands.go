package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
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
	{"/login", "save a provider API key", nil},
	{"/logout", "remove a saved provider key", nil},
	{"/settings", "change settings", nil},
	{"/new", "start a new session", []string{"/clear"}},
	{"/resume", "resume a saved session", nil},
	{"/name", "name the current session", nil},
	{"/session", "show session and usage info", []string{"/status"}},
	{"/fork", "fork from an earlier message", nil},
	{"/clone", "copy the current session", nil},
	{"/compact", "summarize the history now", nil},
	{"/copy", "copy the last answer", nil},
	{"/export", "export the session", nil},
	{"/reload", "reload the config file", nil},
	{"/hotkeys", "show the editor keys", nil},
	{"/code", "toggle codemode", nil},
	{"/reasoning", "toggle showing reasoning", nil},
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
		cmdReasoning()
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

// cmdReasoning toggles showing the model's reasoning.
func cmdReasoning() {
	showReasoning = !showReasoning
	state := "off"
	if showReasoning {
		state = "on"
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

// cmdFetchModels lists models under the key watcher and prints the failure hint.
func cmdFetchModels(st *cmdState, c config) ([]modelInfo, bool) {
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
		fmt.Fprintln(os.Stderr, "interrupted")
		return nil, false
	}
	if err != nil {
		cmdErr(err)
		fmt.Fprintln(os.Stderr, "type /model <id> to set a model by name")
		return nil, false
	}
	return models, true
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
		models, ok := cmdFetchModels(st, active)
		if !ok {
			return false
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
			if p.needsKey && providerKey(p) == "" {
				note += " · no key"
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
			ref := models[idx].id
			if active.provider != st.cfg.provider {
				ref = active.provider + "/" + ref
			}
			cmdApplyModel(st, ref)
			return true
		}
		p := others[idx-len(models)]
		if p.needsKey && providerKey(p) == "" {
			key, ok := readSecret(st.keys, os.Stdout, "API key for "+p.name+": ")
			if !ok || strings.TrimSpace(key) == "" {
				return false
			}
			p.key = strings.TrimSpace(key)
			if !cmdLoginSave(st, p) {
				return false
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
		status := "no key needed"
		if providerKey(p) != "" {
			status = "key set"
		} else if p.needsKey {
			status = "no key"
		}
		items = append(items, pickItem{p.name, p.url + " · " + status})
	}
	items = append(items, pickItem{"add a custom provider", "name, base URL and optional key"})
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

// cmdLoginProvider asks for a provider's key, saves it, checks it and makes it current.
func cmdLoginProvider(st *cmdState, p provider) bool {
	key, ok := readSecret(st.keys, os.Stdout, "API key for "+p.name+": ")
	key = strings.TrimSpace(key)
	if !ok || key == "" {
		return false
	}
	p.key = key
	if !cmdLoginSave(st, p) {
		return false
	}
	if np, ok := findProvider(p.name); ok {
		p = np
	}
	cmdMakeCurrent(st, p)
	return true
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
	key, ok := readSecret(st.keys, os.Stdout, "API key (optional): ")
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

// cmdMakeCurrent switches to p: its saved or default model, or the model picker.
func cmdMakeCurrent(st *cmdState, p provider) {
	model := p.model
	if model == "" {
		model = modelDefault(p.name)
	}
	if model != "" {
		cmdApplyModel(st, p.name+"/")
		return
	}
	active := *st.cfg
	active.provider, active.baseURL, active.key, active.model = p.name, p.url, providerKey(p), ""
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
		if p.key == "" {
			continue
		}
		if p.name == st.cfg.provider {
			current = len(items)
		}
		items = append(items, pickItem{p.name, p.url})
		names = append(names, p.name)
	}
	if len(items) == 0 {
		fmt.Fprintln(os.Stderr, "no saved provider keys")
		return
	}
	idx, ok := pickOne(st.keys, os.Stdout, "log out of a provider", items, current, termWidth())
	if !ok {
		return
	}
	cmdLogoutName(st, names[idx])
}

// cmdLogoutName removes a provider's stored key and updates the current key if needed.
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
	if had {
		fmt.Fprintf(os.Stderr, "logged out of %s\n", name)
	} else {
		fmt.Fprintf(os.Stderr, "no saved key for %s\n", name)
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
			loginNote += " · no key"
		}
		items := []pickItem{
			{"model", st.cfg.provider + "/" + st.cfg.model},
			{"thinking level", st.cfg.effort},
			{"provider login", loginNote},
			{"codemode", code},
			{"show reasoning", reason},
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
			cmdReasoning()
		}
	}
}

// cmdNew starts a fresh session, keeping the old session file on disk.
func cmdNew(st *cmdState) {
	sessNew()
	*st.history = nil
	sessionStats = usage{}
	st.cfg.session = fmt.Sprintf("%016x", rand.Int63())
	resetSystemPrompt()
}

// cmdResume shows the session picker and loads the chosen session into history.
func cmdResume(st *cmdState) {
	infos := sessList()
	if len(infos) == 0 {
		fmt.Fprintln(os.Stderr, "no saved sessions for this directory")
		return
	}
	items := make([]pickItem, len(infos))
	for i, info := range infos {
		label := info.name
		if label == "" {
			label = cutWidth(oneLine(info.first), 60)
		}
		if label == "" {
			label = info.id
		}
		word := "messages"
		if info.messages == 1 {
			word = "message"
		}
		items[i] = pickItem{label, fmt.Sprintf("%s · %d %s", cmdAge(info.updated), info.messages, word)}
	}
	idx, ok := pickOne(st.keys, os.Stdout, "resume a session", items, 0, termWidth())
	if !ok {
		return
	}
	h, err := sessLoad(infos[idx].id)
	if err != nil {
		cmdErr(err)
		return
	}
	*st.history = h
	sessionStats = usage{}
	fmt.Fprintf(os.Stderr, "resumed %d messages\n", len(h))
}

// cmdName sets the session name, or prints the current name.
func cmdName(st *cmdState, rest string) {
	if rest != "" {
		sessSetName(rest, *st.history)
		return
	}
	if name := sessName(); name != "" {
		fmt.Fprintln(os.Stderr, name)
		return
	}
	fmt.Fprintln(os.Stderr, "this session has no name; use /name <name>")
}

// cmdFork forks before the chosen typed user message and returns its full text as initial.
func cmdFork(st *cmdState) {
	h := *st.history
	turns := sessUserTurns(h)
	if len(turns) == 0 {
		fmt.Fprintln(os.Stderr, "no messages to fork")
		return
	}
	items := make([]pickItem, len(turns))
	for i := range turns {
		items[i] = pickItem{turns[len(turns)-1-i].text, ""}
	}
	idx, ok := pickOne(st.keys, os.Stdout, "fork from a message", items, 0, termWidth())
	if !ok {
		return
	}
	turn := turns[len(turns)-1-idx]
	full := sessContent(h[turn.index])
	*st.history = sessFork(h, turn.index)
	st.initial = full
}

// cmdClone copies the history into a new session and prints its id.
func cmdClone(st *cmdState) {
	sessClone(*st.history)
	fmt.Fprintln(os.Stderr, sessID())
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

// cmdReload re-reads the config file, keeping the session id, and prints the model line.
func cmdReload(st *cmdState) {
	next, err := loadConfig()
	if err != nil && !errors.Is(err, errNoKey) {
		cmdErr(err)
		return
	}
	next.session = st.cfg.session
	*st.cfg = next
	resetSystemPrompt()
	fmt.Fprintf(os.Stderr, "model: %s/%s · thinking: %s\n", next.provider, next.model, next.effort)
}
