package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type config struct {
	provider, baseURL, model, effort, key, session string
}

// settings is the parsed top part of ~/.config/mini/config; nil until the file was read.
var settings map[string]string

// cfgData is the parsed config file: top settings and provider sections.
type cfgData struct {
	settings map[string]string
	sections map[string]cfgSection
}

// cfgSection holds the fields of one [provider] section.
type cfgSection struct{ url, key, model string }

// cfgPath is the config file path.
func cfgPath() string { return filepath.Join(homeDir(), ".config", "mini", "config") }

// cfgKeyPath is the legacy opencode key file path.
func cfgKeyPath() string { return filepath.Join(homeDir(), ".config", "mini", "key") }

// cfgHeaderName returns the name of a [section] header line, if it is one.
func cfgHeaderName(line string) (string, bool) {
	t := strings.TrimSpace(line)
	if len(t) >= 2 && t[0] == '[' && t[len(t)-1] == ']' {
		return strings.TrimSpace(t[1 : len(t)-1]), true
	}
	return "", false
}

// cfgTopKV splits a NAME=value line into its trimmed key and value.
func cfgTopKV(line string) (string, string, bool) {
	t := strings.TrimSpace(line)
	if t == "" || strings.HasPrefix(t, "#") {
		return "", "", false
	}
	k, v, ok := strings.Cut(t, "=")
	if !ok {
		return "", "", false
	}
	return strings.TrimSpace(k), strings.TrimSpace(v), true
}

// cfgSectionKV splits a lower-case section field line into its key and value.
func cfgSectionKV(line string) (string, string, bool) {
	k, v, ok := cfgTopKV(line)
	if !ok {
		return "", "", false
	}
	return strings.ToLower(k), v, true
}

// cfgReadFile parses the config file; a missing file is an empty config.
func cfgReadFile() cfgData {
	d := cfgData{map[string]string{}, map[string]cfgSection{}}
	raw, err := os.ReadFile(cfgPath())
	if err != nil {
		return d
	}
	inSec, cur := false, ""
	for _, line := range strings.Split(string(raw), "\n") {
		if name, ok := cfgHeaderName(line); ok {
			inSec, cur = true, ""
			if provValidName(name) {
				cur = name
				if _, exists := d.sections[name]; !exists {
					d.sections[name] = cfgSection{}
				}
			}
			continue
		}
		if !inSec {
			if k, v, ok := cfgTopKV(line); ok {
				d.settings[k] = v
			}
		} else if cur != "" {
			if k, v, ok := cfgSectionKV(line); ok {
				sec := d.sections[cur]
				switch k {
				case "url":
					sec.url = v
				case "key":
					sec.key = v
				case "model":
					sec.model = v
				}
				d.sections[cur] = sec
			}
		}
	}
	return d
}

// readSettings parses the NAME=value lines before the first section of the config.
func readSettings() map[string]string {
	return cfgReadFile().settings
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

// cfgReadLines reads the config file as lines without the final newline.
func cfgReadLines() ([]string, error) {
	b, err := os.ReadFile(cfgPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || len(b) == 0 {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"), nil
}

// cfgWriteLines writes lines to the config file atomically with mode 0600.
func cfgWriteLines(lines []string) error {
	if len(lines) == 0 {
		return cfgWriteData("")
	}
	return cfgWriteData(strings.Join(lines, "\n") + "\n")
}

// cfgWriteData replaces the config file through a temp file in the same directory.
func cfgWriteData(data string) error {
	path := cfgPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "config-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_ = f.Chmod(0o600)
	_, err = io.WriteString(f, data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	settings = nil
	return nil
}

// cfgKeyFile returns the trimmed contents of ~/.config/mini/key, or "".
func cfgKeyFile() string {
	b, err := os.ReadFile(cfgKeyPath())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// provider is one built-in or configured LLM provider.
type provider struct {
	name, url, key, model string // key and model as stored in the config file
	keyEnv                string // environment variable to try, "" when none
	needsKey, builtin     bool
}

// provBuiltins lists the built-in providers in their display order.
var provBuiltins = []provider{
	{name: "opencode", url: "https://opencode.ai/inference/go/openai/v1", needsKey: true, builtin: true},
	{name: "openai", url: "https://api.openai.com/v1", keyEnv: "OPENAI_API_KEY", needsKey: true, builtin: true},
	{name: "openrouter", url: "https://openrouter.ai/api/v1", keyEnv: "OPENROUTER_API_KEY", needsKey: true, builtin: true},
	{name: "deepseek", url: "https://api.deepseek.com/v1", keyEnv: "DEEPSEEK_API_KEY", needsKey: true, builtin: true},
	{name: "groq", url: "https://api.groq.com/openai/v1", keyEnv: "GROQ_API_KEY", needsKey: true, builtin: true},
	{name: "gemini", url: "https://generativelanguage.googleapis.com/v1beta/openai", keyEnv: "GEMINI_API_KEY", needsKey: true, builtin: true},
	{name: "ollama", url: "http://localhost:11434/v1", needsKey: false, builtin: true},
	{name: "lmstudio", url: "http://localhost:1234/v1", needsKey: false, builtin: true},
	{name: "llamacpp", url: "http://localhost:8080/v1", needsKey: false, builtin: true},
}

// provValidName reports whether name is a valid lower-case provider section name.
func provValidName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// provBuiltin returns the built-in provider with the given name.
func provBuiltin(name string) (provider, bool) {
	for _, p := range provBuiltins {
		if p.name == name {
			return p, true
		}
	}
	return provider{}, false
}

// providers lists built-ins in order, then configured custom providers by name.
func providers() []provider {
	d := cfgReadFile()
	out := make([]provider, 0, len(provBuiltins)+len(d.sections))
	for _, p := range provBuiltins {
		if s, ok := d.sections[p.name]; ok {
			if s.url != "" {
				p.url = s.url
			}
			p.key, p.model = s.key, s.model
		}
		out = append(out, p)
	}
	var names []string
	for name, s := range d.sections {
		if s.url != "" {
			if _, ok := provBuiltin(name); !ok {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	for _, name := range names {
		s := d.sections[name]
		out = append(out, provider{name: name, url: s.url, key: s.key, model: s.model, needsKey: true})
	}
	return out
}

// findProvider looks up a provider by name.
func findProvider(name string) (provider, bool) {
	for _, p := range providers() {
		if p.name == name {
			return p, true
		}
	}
	return provider{}, false
}

// providerKey returns a provider's stored key, its environment variable, or the legacy key file.
func providerKey(p provider) string {
	if p.key != "" {
		return p.key
	}
	if p.keyEnv != "" {
		if v := os.Getenv(p.keyEnv); v != "" {
			return v
		}
	}
	if p.name == "opencode" {
		return cfgKeyFile()
	}
	return ""
}

// provNoKeyErr builds the missing-key error, wrapping errNoKey.
func provNoKeyErr(p provider) error {
	name := p.keyEnv
	if name == "" {
		name = "MINI_API_KEY"
	}
	return fmt.Errorf("%w for %s: run mini and use /login, or set %s", errNoKey, p.name, name)
}

// saveSetting writes or updates a NAME=value line in the top part; empty removes it.
func saveSetting(name, value string) error {
	lines, err := cfgReadLines()
	if err != nil {
		return err
	}
	end := len(lines)
	for i, line := range lines {
		if _, ok := cfgHeaderName(line); ok {
			end = i
			break
		}
	}
	newTop := make([]string, 0, end+1)
	written := false
	for _, line := range lines[:end] {
		if k, _, ok := cfgTopKV(line); ok && k == name {
			if value != "" && !written {
				newTop = append(newTop, name+"="+value)
				written = true
			}
			continue
		}
		newTop = append(newTop, line)
	}
	if value != "" && !written {
		pos := len(newTop)
		for pos > 0 && strings.TrimSpace(newTop[pos-1]) == "" {
			pos--
		}
		newTop = append(newTop, "")
		copy(newTop[pos+1:], newTop[pos:])
		newTop[pos] = name + "=" + value
	}
	return cfgWriteLines(append(newTop, lines[end:]...))
}

// cfgSectionBounds finds a section header and the index just past its lines.
func cfgSectionBounds(lines []string, name string) (int, int) {
	start := -1
	for i, line := range lines {
		if n, ok := cfgHeaderName(line); ok && n == name {
			start = i
			break
		}
	}
	if start < 0 {
		return -1, -1
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if _, ok := cfgHeaderName(lines[i]); ok {
			end = i
			break
		}
	}
	return start, end
}

// saveProvider writes or updates a provider section, keeping all other lines.
func saveProvider(p provider) error {
	if !provValidName(p.name) {
		return fmt.Errorf("invalid provider name %q", p.name)
	}
	base, builtin := provBuiltin(p.name)
	if !builtin && p.url == "" {
		return fmt.Errorf("provider %s needs a url", p.name)
	}
	writeURL := p.url != "" && (!builtin || p.url != base.url)
	dropURL := builtin && p.url == base.url
	lines, err := cfgReadLines()
	if err != nil {
		return err
	}
	start, end := cfgSectionBounds(lines, p.name)
	if start < 0 {
		if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
			lines = append(lines, "")
		}
		lines = append(lines, "["+p.name+"]")
		if writeURL {
			lines = append(lines, "url="+p.url)
		}
		if p.key != "" {
			lines = append(lines, "key="+p.key)
		}
		if p.model != "" {
			lines = append(lines, "model="+p.model)
		}
		return cfgWriteLines(lines)
	}
	var sec []string
	hasURL, hasKey, hasModel := false, false, false
	for _, line := range lines[start+1 : end] {
		k, _, ok := cfgSectionKV(line)
		switch {
		case ok && k == "url" && writeURL:
			line, hasURL = "url="+p.url, true
		case ok && k == "url" && dropURL:
			continue
		case ok && k == "url":
			hasURL = true
		case ok && k == "key":
			hasKey = true
			if p.key != "" {
				line = "key=" + p.key
			}
		case ok && k == "model":
			hasModel = true
			if p.model != "" {
				line = "model=" + p.model
			}
		}
		sec = append(sec, line)
	}
	pos := len(sec)
	for pos > 0 && strings.TrimSpace(sec[pos-1]) == "" {
		pos--
	}
	var add []string
	if writeURL && !hasURL {
		add = append(add, "url="+p.url)
	}
	if p.key != "" && !hasKey {
		add = append(add, "key="+p.key)
	}
	if p.model != "" && !hasModel {
		add = append(add, "model="+p.model)
	}
	if len(add) > 0 {
		sec = append(sec[:pos], append(add, sec[pos:]...)...)
	}
	out := append(append([]string{}, lines[:start+1]...), sec...)
	out = append(out, lines[end:]...)
	return cfgWriteLines(out)
}

// removeProviderKey deletes the key line of a provider section, keeping its other fields.
func removeProviderKey(name string) error {
	lines, err := cfgReadLines()
	if err != nil {
		return err
	}
	start, end := cfgSectionBounds(lines, name)
	if start < 0 {
		return nil
	}
	out := append([]string{}, lines[:start+1]...)
	for _, line := range lines[start+1 : end] {
		if k, _, ok := cfgSectionKV(line); !ok || k != "key" {
			out = append(out, line)
		}
	}
	out = append(out, lines[end:]...)
	return cfgWriteLines(out)
}

// errNoKey marks a missing API key for a provider that needs one.
var errNoKey = errors.New("no API key")

// cfgKeyError reports a missing key for the config's current provider.
func cfgKeyError(cfg config) error {
	p, ok := findProvider(cfg.provider)
	if !ok {
		p = provider{name: cfg.provider, needsKey: true}
	}
	if p.needsKey && cfg.key == "" {
		return provNoKeyErr(p)
	}
	return nil
}

// loadConfig reads the environment and config file, resolving provider, URL, model, effort and key.
func loadConfig() (config, error) {
	d := cfgReadFile()
	get := func(name, def string) string {
		if v := os.Getenv(name); v != "" {
			return v
		}
		if v := d.settings[name]; v != "" {
			return v
		}
		return def
	}
	provName := get("MINI_PROVIDER", "")
	explicitProv := provName != ""
	if provName == "" {
		provName = "opencode"
	}
	base := get("MINI_BASE_URL", "")
	legacy := !explicitProv && base != ""
	if legacy {
		provName = "custom"
	}
	cfg := config{provider: provName, effort: get("MINI_EFFORT", "high"), session: fmt.Sprintf("%016x", rand.Int63())}
	p, found := findProvider(provName)
	if !found {
		if base == "" {
			return cfg, fmt.Errorf("unknown provider %q", provName)
		}
		p = provider{name: provName, url: base, needsKey: true}
	}
	cfg.baseURL = p.url
	if base != "" {
		cfg.baseURL = base
	}
	model := get("MINI_MODEL", "")
	if model == "" {
		model = p.model
	}
	if model == "" {
		model = modelDefault(provName)
		if model == "" && legacy {
			model = modelDefault("opencode")
		}
	}
	cfg.model = model
	key := get("MINI_API_KEY", "")
	if key == "" {
		key = providerKey(p)
	}
	if key == "" && legacy {
		key = cfgKeyFile()
	}
	cfg.key = key
	if p.needsKey && cfg.key == "" {
		return cfg, provNoKeyErr(p)
	}
	return cfg, nil
}

// thinkLevels lists the thinking levels mini understands.
var thinkLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// thinkNormalize treats none as another word for off.
func thinkNormalize(level string) string {
	if level == "none" {
		return "off"
	}
	return level
}

// thinkIsLevel reports whether s is a known thinking level word.
func thinkIsLevel(s string) bool {
	n := thinkNormalize(s)
	for _, l := range thinkLevels {
		if l == n {
			return true
		}
	}
	return false
}

// modelDefault is the default model of a built-in provider (only opencode has one).
func modelDefault(provName string) string {
	if provName == "opencode" {
		return "deepseek-v4.1-flash"
	}
	return ""
}

// modelInfo is one entry of a provider's model list.
type modelInfo struct {
	id, name string
	levels   []string
}

// modelCache keeps the last successful model list per base URL.
var modelCache = map[string][]modelInfo{}
var modelCacheMu sync.Mutex

// modelListPayload is the OpenAI /models response, including OpenCode's extra fields.
type modelListPayload struct {
	Data []struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		Capabilities *struct {
			Reasoning *struct {
				Effort []string `json:"effort"`
			} `json:"reasoning"`
		} `json:"capabilities"`
	} `json:"data"`
}

// listModels fetches GET <baseURL>/models and caches the successful result per base URL.
func listModels(ctx context.Context, cfg config) ([]modelInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", cfg.baseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	if cfg.key != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.key)
	}
	req.Header.Set("User-Agent", "mini/"+version)
	resp, err := apiClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
	}
	var payload modelListPayload
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}
	models := make([]modelInfo, 0, len(payload.Data))
	for _, m := range payload.Data {
		if m.ID == "" {
			continue
		}
		info := modelInfo{id: m.ID, name: m.Name}
		if m.Capabilities != nil && m.Capabilities.Reasoning != nil {
			for _, l := range m.Capabilities.Reasoning.Effort {
				if l = strings.TrimSpace(l); l != "" {
					info.levels = append(info.levels, l)
				}
			}
		}
		models = append(models, info)
	}
	modelCacheMu.Lock()
	modelCache[cfg.baseURL] = models
	modelCacheMu.Unlock()
	return models, nil
}

// modelLevels returns the cached levels for the current model, else thinkLevels.
func modelLevels(cfg config) []string {
	modelCacheMu.Lock()
	models := modelCache[cfg.baseURL]
	modelCacheMu.Unlock()
	for _, m := range models {
		if m.id == cfg.model && len(m.levels) > 0 {
			return append([]string(nil), m.levels...)
		}
	}
	return thinkLevels
}

// setThinking sets the thinking level, saving MINI_EFFORT when asked.
func setThinking(cfg *config, level string, save bool) error {
	want := thinkNormalize(level)
	allowed := modelLevels(*cfg)
	ok := false
	for _, l := range allowed {
		ok = ok || thinkNormalize(l) == want
	}
	if !ok {
		return fmt.Errorf("thinking level %q not available; choose one of %s", level, strings.Join(allowed, ", "))
	}
	cfg.effort = want
	if save {
		return saveSetting("MINI_EFFORT", cfg.effort)
	}
	return nil
}

// selectModel applies a model or provider/model[:level] reference, saving when asked.
func selectModel(cfg *config, ref string, save bool) error {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return errors.New("model is empty")
	}
	var p provider
	hasProv := false
	rest := ref
	if i := strings.Index(ref, "/"); i >= 0 {
		if p, hasProv = findProvider(ref[:i]); hasProv {
			rest = ref[i+1:]
		}
	}
	level := ""
	if j := strings.LastIndex(rest, ":"); j >= 0 && thinkIsLevel(rest[j+1:]) {
		level, rest = rest[j+1:], rest[:j]
	}
	if !hasProv && rest == "" {
		return errors.New("model is empty")
	}
	providerOnly := hasProv && rest == ""
	if hasProv {
		cfg.provider, cfg.baseURL, cfg.key = p.name, p.url, providerKey(p)
	}
	if providerOnly {
		picked := p.model
		if picked == "" {
			picked = modelDefault(p.name)
		}
		if picked == "" {
			return fmt.Errorf("provider %s has no default model: pick a model as %s/<model>", p.name, p.name)
		}
		cfg.model = picked
	} else {
		cfg.model = rest
	}
	if level != "" {
		if err := setThinking(cfg, level, false); err != nil {
			return err
		}
	}
	if save {
		for _, kv := range [][2]string{{"MINI_PROVIDER", cfg.provider}, {"MINI_MODEL", cfg.model}} {
			if err := saveSetting(kv[0], kv[1]); err != nil {
				return err
			}
		}
		if level != "" {
			if err := saveSetting("MINI_EFFORT", cfg.effort); err != nil {
				return err
			}
		}
		sp, ok := findProvider(cfg.provider)
		if !ok {
			sp = provider{name: cfg.provider, url: cfg.baseURL, needsKey: true}
		}
		sp.model = cfg.model
		if err := saveProvider(sp); err != nil {
			return err
		}
	}
	if hasProv && p.needsKey && cfg.key == "" {
		return provNoKeyErr(p)
	}
	return nil
}

// envOverrides lists the environment variables that override a saved model choice.
func envOverrides() []string {
	var out []string
	for _, name := range []string{"MINI_MODEL", "MINI_PROVIDER", "MINI_BASE_URL"} {
		if os.Getenv(name) != "" {
			out = append(out, name)
		}
	}
	return out
}
