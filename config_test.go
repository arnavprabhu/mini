package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// cfgTestSetup points HOME at a temp dir, clears mini env vars and resets caches.
func cfgTestSetup(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	settings = nil
	t.Cleanup(func() { settings = nil })
	for _, name := range []string{
		"MINI_PROVIDER", "MINI_BASE_URL", "MINI_MODEL", "MINI_EFFORT", "MINI_API_KEY",
		"OPENCODE_API_KEY", "CLINE_API_KEY", "CLINEPASS_API_KEY", "OPENROUTER_API_KEY", "CODEX_HOME",
	} {
		t.Setenv(name, "")
	}
	modelCacheMu.Lock()
	modelCache = map[string][]modelInfo{}
	modelCacheMu.Unlock()
	t.Cleanup(func() {
		modelCacheMu.Lock()
		modelCache = map[string][]modelInfo{}
		modelCacheMu.Unlock()
	})
	return dir
}

// cfgTestWrite writes the config file with mode 0644 and clears the settings cache.
func cfgTestWrite(t *testing.T, content string) string {
	t.Helper()
	p := cfgPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	settings = nil
	return p
}

// cfgTestRead reads the config file.
func cfgTestRead(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(cfgPath())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// cfgTestMode checks that the config file is private (skipped on Windows).
func cfgTestMode(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	st, err := os.Stat(cfgPath())
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("config mode = %o, want 600", st.Mode().Perm())
	}
}

func TestLoadConfigPrecedence(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		cfgTestSetup(t)
		cfg, err := loadConfig()
		if !errors.Is(err, errNoKey) {
			t.Fatalf("err = %v, want errNoKey", err)
		}
		if cfg.provider != "opencode" || cfg.baseURL != "https://opencode.ai/inference/go/openai/v1" ||
			cfg.model != "deepseek-v4.1-flash" || cfg.effort != "high" || cfg.key != "" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("file", func(t *testing.T) {
		cfgTestSetup(t)
		cfgTestWrite(t, `MINI_PROVIDER=openrouter
MINI_BASE_URL=https://file-base/v1
MINI_MODEL=file-model
MINI_EFFORT=low
MINI_API_KEY=file-top-key

[openrouter]
key=section-key
model=stored-model
`)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "openrouter" || cfg.baseURL != "https://file-base/v1" ||
			cfg.model != "file-model" || cfg.effort != "low" || cfg.key != "section-key" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("environment", func(t *testing.T) {
		cfgTestSetup(t)
		cfgTestWrite(t, `MINI_PROVIDER=openrouter
MINI_BASE_URL=https://file-base/v1
MINI_MODEL=file-model
MINI_EFFORT=low
MINI_API_KEY=file-top-key

[openrouter]
key=section-key
model=stored-model
`)
		t.Setenv("MINI_PROVIDER", "clinepass")
		t.Setenv("MINI_BASE_URL", "https://env-base/v1")
		t.Setenv("MINI_MODEL", "env-model")
		t.Setenv("MINI_EFFORT", "max")
		t.Setenv("MINI_API_KEY", "env-key")
		t.Setenv("CLINE_API_KEY", "cline-env-key")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "clinepass" || cfg.baseURL != "https://env-base/v1" ||
			cfg.model != "env-model" || cfg.effort != "max" || cfg.key != "cline-env-key" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("stored model and section url", func(t *testing.T) {
		cfgTestSetup(t)
		cfgTestWrite(t, `MINI_PROVIDER=openrouter

[openrouter]
url=https://override.example/v1
key=stored-key
model=stored-model
`)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "openrouter" || cfg.baseURL != "https://override.example/v1" ||
			cfg.model != "stored-model" || cfg.key != "stored-key" || cfg.effort != "high" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("provider env key", func(t *testing.T) {
		cfgTestSetup(t)
		cfgTestWrite(t, `MINI_PROVIDER=clinepass

[clinepass]
model=cline-pass/glm-5.3
`)
		t.Setenv("CLINE_API_KEY", "sk-env-key")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "clinepass" || cfg.baseURL != "https://api.cline.bot/api/v1" ||
			cfg.model != "cline-pass/glm-5.3" || cfg.key != "sk-env-key" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("unknown provider", func(t *testing.T) {
		cfgTestSetup(t)
		t.Setenv("MINI_PROVIDER", "nope")
		_, err := loadConfig()
		if err == nil || errors.Is(err, errNoKey) {
			t.Errorf("err = %v, want unknown provider error", err)
		}
	})
}

func TestLoadConfigLegacy(t *testing.T) {
	t.Run("MINI_BASE_URL and MINI_API_KEY", func(t *testing.T) {
		cfgTestSetup(t)
		t.Setenv("MINI_BASE_URL", "https://legacy.example/v1")
		t.Setenv("MINI_API_KEY", "legacy-key")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "custom" || cfg.baseURL != "https://legacy.example/v1" ||
			cfg.model != "deepseek-v4.1-flash" || cfg.effort != "high" || cfg.key != "legacy-key" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("legacy key file", func(t *testing.T) {
		cfgTestSetup(t)
		keyPath := cfgKeyPath()
		if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keyPath, []byte("  file-key \n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "opencode" || cfg.baseURL != "https://opencode.ai/inference/go/openai/v1" ||
			cfg.model != "deepseek-v4.1-flash" || cfg.key != "file-key" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("MINI_BASE_URL and legacy key file", func(t *testing.T) {
		cfgTestSetup(t)
		keyPath := cfgKeyPath()
		if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keyPath, []byte("file-key\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MINI_BASE_URL", "https://legacy.example/v1")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "custom" || cfg.baseURL != "https://legacy.example/v1" ||
			cfg.model != "deepseek-v4.1-flash" || cfg.key != "file-key" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("missing key called out", func(t *testing.T) {
		cfgTestSetup(t)
		t.Setenv("MINI_PROVIDER", "clinepass")
		cfg, err := loadConfig()
		if !errors.Is(err, errNoKey) {
			t.Fatalf("err = %v, want errNoKey", err)
		}
		want := "no API key for clinepass: run mini and use /login, or set CLINE_API_KEY"
		if err.Error() != want {
			t.Errorf("err = %q, want %q", err, want)
		}
		if cfg.provider != "clinepass" || cfg.baseURL != "https://api.cline.bot/api/v1" || cfg.key != "" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
}

func TestSaveSetting(t *testing.T) {
	cfgTestSetup(t)
	cfgTestWrite(t, `# top comment
UNKNOWN=keep me

MINI_MODEL=old-model
# trailing top comment
[openrouter]
# section comment
key=sk-or-file
model=big
extra=keep-section
`)
	if err := saveSetting("MINI_MODEL", "new-model"); err != nil {
		t.Fatal(err)
	}
	got := cfgTestRead(t)
	for _, want := range []string{
		"# top comment", "UNKNOWN=keep me", "# trailing top comment",
		"[openrouter]", "# section comment", "key=sk-or-file", "model=big", "extra=keep-section",
		"MINI_MODEL=new-model",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("after update missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "MINI_MODEL=old-model") {
		t.Errorf("old setting left in:\n%s", got)
	}
	cfgTestMode(t)

	if err := saveSetting("MINI_EFFORT", "low"); err != nil {
		t.Fatal(err)
	}
	got = cfgTestRead(t)
	if !strings.Contains(got, "MINI_EFFORT=low") {
		t.Errorf("missing inserted setting:\n%s", got)
	}
	if strings.Index(got, "MINI_EFFORT=low") > strings.Index(got, "[openrouter]") {
		t.Errorf("setting inserted after a section:\n%s", got)
	}

	if err := saveSetting("MINI_MODEL", ""); err != nil {
		t.Fatal(err)
	}
	got = cfgTestRead(t)
	if strings.Contains(got, "MINI_MODEL") {
		t.Errorf("removed setting still present:\n%s", got)
	}
	if !strings.Contains(got, "model=big") || !strings.Contains(got, "UNKNOWN=keep me") {
		t.Errorf("removing setting changed other lines:\n%s", got)
	}
	cfgTestMode(t)
}

func TestSaveSettingCreatesFile(t *testing.T) {
	cfgTestSetup(t)
	if err := saveSetting("MINI_PROVIDER", "ollama"); err != nil {
		t.Fatal(err)
	}
	if got := cfgTestRead(t); !strings.Contains(got, "MINI_PROVIDER=ollama") {
		t.Errorf("file = %q", got)
	}
	cfgTestMode(t)
}

func TestSaveProvider(t *testing.T) {
	cfgTestSetup(t)
	cfgTestWrite(t, `# top comment
UNKNOWN=keep

[other]
key=other-key
model=other-model
`)
	if err := saveProvider(provider{name: "work", url: "https://work.example/v1", key: "abc", model: "big"}); err != nil {
		t.Fatal(err)
	}
	got := cfgTestRead(t)
	for _, want := range []string{
		"# top comment", "UNKNOWN=keep", "[other]", "key=other-key", "model=other-model",
		"[work]", "url=https://work.example/v1", "key=abc", "model=big",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	cfgTestMode(t)

	if err := saveProvider(provider{name: "clinepass", url: "https://api.cline.bot/api/v1", key: "sk-test", model: "cline-pass/glm-5.3", builtin: true}); err != nil {
		t.Fatal(err)
	}
	got = cfgTestRead(t)
	start := strings.Index(got, "[clinepass]")
	if start < 0 {
		t.Fatalf("clinepass section missing:\n%s", got)
	}
	sec := got[start:]
	if strings.Contains(sec, "url=") {
		t.Errorf("built-in default url written:\n%s", got)
	}
	if !strings.Contains(sec, "key=sk-test") || !strings.Contains(sec, "model=cline-pass/glm-5.3") {
		t.Errorf("clinepass fields missing:\n%s", got)
	}

	if err := saveProvider(provider{name: "clinepass", url: "https://alt.cline/v1", key: "sk-test", model: "cline-pass/kimi-k3", builtin: true}); err != nil {
		t.Fatal(err)
	}
	got = cfgTestRead(t)
	if !strings.Contains(got, "url=https://alt.cline/v1") || !strings.Contains(got, "model=cline-pass/kimi-k3") {
		t.Errorf("updated clinepass section wrong:\n%s", got)
	}

	if err := saveProvider(provider{name: "small"}); err == nil {
		t.Error("custom provider without url accepted")
	}
}

func TestSaveProviderPreservesSectionLines(t *testing.T) {
	cfgTestSetup(t)
	cfgTestWrite(t, `[work]
# inside
url=https://old.example/v1
key=oldkey
extra=stay
model=old
`)
	if err := saveProvider(provider{name: "work", url: "https://new.example/v1", key: "newkey", model: "newmodel"}); err != nil {
		t.Fatal(err)
	}
	got := cfgTestRead(t)
	for _, want := range []string{
		"# inside", "extra=stay", "url=https://new.example/v1", "key=newkey", "model=newmodel",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	for _, old := range []string{"old.example", "oldkey", "model=old"} {
		if strings.Contains(got, old) {
			t.Errorf("old value %q left in:\n%s", old, got)
		}
	}
	if p, ok := findProvider("work"); !ok || p.key != "newkey" || p.model != "newmodel" || p.url != "https://new.example/v1" {
		t.Errorf("findProvider(work) = %+v %v", p, ok)
	}
}

func TestRemoveProviderKey(t *testing.T) {
	cfgTestSetup(t)
	p := cfgTestWrite(t, `# keep
[work]
# inside
url=https://work.example/v1
key=secret
model=big

[other]
key=other-key
model=other-model
`)
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := removeProviderKey("work"); err != nil {
		t.Fatal(err)
	}
	got := cfgTestRead(t)
	if strings.Contains(got, "key=secret") {
		t.Errorf("key line not removed:\n%s", got)
	}
	for _, want := range []string{
		"# keep", "[work]", "# inside", "url=https://work.example/v1", "model=big",
		"[other]", "key=other-key", "model=other-model",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	cfgTestMode(t)
	if err := removeProviderKey("absent"); err != nil {
		t.Errorf("absent provider: %v", err)
	}
	if got := cfgTestRead(t); got == "" {
		t.Error("config emptied")
	}
}

func TestEnvOverrides(t *testing.T) {
	cfgTestSetup(t)
	if got := envOverrides(); len(got) != 0 {
		t.Errorf("empty env: %v", got)
	}
	t.Setenv("MINI_PROVIDER", "openai")
	if got := envOverrides(); !slices.Equal(got, []string{"MINI_PROVIDER"}) {
		t.Errorf("one var: %v", got)
	}
	t.Setenv("MINI_BASE_URL", "https://x/v1")
	if got := envOverrides(); !slices.Equal(got, []string{"MINI_PROVIDER", "MINI_BASE_URL"}) {
		t.Errorf("two vars: %v", got)
	}
	t.Setenv("MINI_MODEL", "m")
	if got := envOverrides(); !slices.Equal(got, []string{"MINI_MODEL", "MINI_PROVIDER", "MINI_BASE_URL"}) {
		t.Errorf("three vars: %v", got)
	}
}

func TestProviderKeyOpencodePrecedence(t *testing.T) {
	cfgTestSetup(t)
	cfgTestWrite(t, `MINI_API_KEY=top-key

[opencode]
key=section-key
`)
	keyPath := cfgKeyPath()
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("file-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oc, ok := findProvider("opencode")
	if !ok {
		t.Fatal("opencode missing")
	}
	if got := providerKey(oc); got != "section-key" {
		t.Errorf("section step: got %q", got)
	}
	t.Setenv("MINI_API_KEY", "env-key")
	if got := providerKey(oc); got != "env-key" {
		t.Errorf("environment step: got %q", got)
	}
	t.Setenv("MINI_API_KEY", "")
	t.Setenv("OPENCODE_API_KEY", "oc-env-key")
	if err := removeProviderKey("opencode"); err != nil {
		t.Fatal(err)
	}
	oc, _ = findProvider("opencode")
	if got := providerKey(oc); got != "oc-env-key" {
		t.Errorf("OPENCODE_API_KEY step: got %q", got)
	}
	t.Setenv("OPENCODE_API_KEY", "")
	if got := providerKey(oc); got != "top-key" {
		t.Errorf("top config step: got %q", got)
	}
	if err := saveSetting("MINI_API_KEY", ""); err != nil {
		t.Fatal(err)
	}
	if got := providerKey(oc); got != "file-key" {
		t.Errorf("key file step: got %q", got)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if got := providerKey(oc); got != "" {
		t.Errorf("missing key step: got %q", got)
	}
}

func TestProviderKeyLegacyCustom(t *testing.T) {
	cfgTestSetup(t)
	cfgTestWrite(t, `MINI_BASE_URL=https://legacy.example/v1
MINI_API_KEY=top-key
`)
	keyPath := cfgKeyPath()
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("file-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := providerKey(provider{name: "custom", key: "section-key"}); got != "section-key" {
		t.Errorf("section step: got %q", got)
	}
	t.Setenv("MINI_API_KEY", "env-key")
	cfg, err := loadConfig()
	if err != nil || cfg.key != "env-key" {
		t.Errorf("environment step: cfg=%+v err=%v", cfg, err)
	}
	if got := providerKey(provider{name: "custom", key: "section-key"}); got != "env-key" {
		t.Errorf("environment beats section: got %q", got)
	}
	t.Setenv("MINI_API_KEY", "")
	cfg, err = loadConfig()
	if err != nil || cfg.key != "top-key" {
		t.Errorf("top config step: cfg=%+v err=%v", cfg, err)
	}
	if err := saveSetting("MINI_API_KEY", ""); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadConfig()
	if err != nil || cfg.key != "file-key" {
		t.Errorf("key file step: cfg=%+v err=%v", cfg, err)
	}
}

func TestProviderKeyOtherProviders(t *testing.T) {
	cfgTestSetup(t)
	cfgTestWrite(t, `MINI_PROVIDER=openrouter
MINI_API_KEY=top-key

[openrouter]
key=section-key
`)
	t.Setenv("MINI_API_KEY", "mini-env-key")
	t.Setenv("OPENROUTER_API_KEY", "or-env-key")
	p, _ := findProvider("openrouter")
	if got := providerKey(p); got != "section-key" {
		t.Errorf("section step: got %q", got)
	}
	if err := removeProviderKey("openrouter"); err != nil {
		t.Fatal(err)
	}
	p, _ = findProvider("openrouter")
	if got := providerKey(p); got != "or-env-key" {
		t.Errorf("provider env step: got %q", got)
	}
	t.Setenv("OPENROUTER_API_KEY", "")
	if got := providerKey(p); got != "" {
		t.Errorf("MINI_API_KEY must not apply: got %q", got)
	}
	cfg, err := loadConfig()
	if !errors.Is(err, errNoKey) || cfg.key != "" || cfg.provider != "openrouter" {
		t.Errorf("loadConfig without provider key: cfg=%+v err=%v", cfg, err)
	}
	t.Setenv("OPENROUTER_API_KEY", "or-env-key")
	cfg, err = loadConfig()
	if err != nil || cfg.key != "or-env-key" {
		t.Errorf("loadConfig with provider key: cfg=%+v err=%v", cfg, err)
	}
}

func TestSelectModelKeepsMiniAPIKeyForOpencode(t *testing.T) {
	cfgTestSetup(t)
	t.Setenv("MINI_API_KEY", "env-key")
	cfg, err := loadConfig()
	if err != nil || cfg.key != "env-key" {
		t.Fatalf("loadConfig: cfg=%+v err=%v", cfg, err)
	}
	if err := selectModel(&cfg, "opencode/some-model", false); err != nil {
		t.Fatalf("selectModel: %v", err)
	}
	if cfg.provider != "opencode" || cfg.model != "some-model" || cfg.key != "env-key" {
		t.Errorf("cfg = %+v", cfg)
	}
}

func TestSelectModelDoesNotSendMiniAPIKeyToOtherProvider(t *testing.T) {
	cfgTestSetup(t)
	t.Setenv("MINI_API_KEY", "open-secret")
	cfg, err := loadConfig()
	if err != nil || cfg.key != "open-secret" {
		t.Fatalf("loadConfig: cfg=%+v err=%v", cfg, err)
	}
	err = selectModel(&cfg, "openrouter/some-model", true)
	if !errors.Is(err, errNoKey) {
		t.Fatalf("err = %v, want errNoKey", err)
	}
	if cfg.provider != "openrouter" || cfg.model != "some-model" || cfg.key != "" {
		t.Errorf("cfg = %+v", cfg)
	}
	if got := cfgTestRead(t); strings.Contains(got, "open-secret") {
		t.Errorf("opencode key leaked into config:\n%s", got)
	}
	cfg2, err := loadConfig()
	if !errors.Is(err, errNoKey) || cfg2.provider != "openrouter" || cfg2.key != "" {
		t.Errorf("next start: cfg=%+v err=%v", cfg2, err)
	}
}

func TestCustomProvidersNeedNoKey(t *testing.T) {
	t.Run("legacy", func(t *testing.T) {
		cfgTestSetup(t)
		t.Setenv("MINI_BASE_URL", "https://legacy.example/v1")
		cfg, err := loadConfig()
		if err != nil || cfg.provider != "custom" || cfg.key != "" {
			t.Fatalf("cfg=%+v err=%v", cfg, err)
		}
		if err := cfgKeyError(cfg); err != nil {
			t.Errorf("cfgKeyError = %v", err)
		}
	})
	t.Run("section", func(t *testing.T) {
		cfgTestSetup(t)
		cfgTestWrite(t, `MINI_PROVIDER=work

[work]
url=https://llm.example.com/v1
model=big
`)
		cfg, err := loadConfig()
		if err != nil || cfg.provider != "work" || cfg.key != "" {
			t.Fatalf("cfg=%+v err=%v", cfg, err)
		}
		if err := cfgKeyError(cfg); err != nil {
			t.Errorf("cfgKeyError = %v", err)
		}
		cfg = config{provider: "opencode", baseURL: "u", model: "m", effort: "high", key: "k"}
		if err := selectModel(&cfg, "work/big", false); err != nil || cfg.key != "" {
			t.Errorf("selectModel: cfg=%+v err=%v", cfg, err)
		}
	})
}

func TestSelectModelAllOrNothing(t *testing.T) {
	cfgTestSetup(t)
	cfgTestWrite(t, "# keep\nMINI_MODEL=old\n")
	modelCacheMu.Lock()
	modelCache[clinepassURL] = []modelInfo{{id: "gpt-x", levels: []string{"low", "high"}}}
	modelCacheMu.Unlock()
	t.Setenv("CLINE_API_KEY", "cp-key")
	before := config{provider: "opencode", baseURL: opencodeURL, model: "old", effort: "xhigh", key: "k"}
	cfg := before
	fileBefore := cfgTestRead(t)
	if err := selectModel(&cfg, "clinepass/gpt-x:max", true); err == nil {
		t.Fatal("disallowed level accepted")
	}
	if cfg != before {
		t.Errorf("cfg changed after failed select: %+v", cfg)
	}
	if got := cfgTestRead(t); got != fileBefore {
		t.Errorf("config changed after failed select:\n%s", got)
	}
}

func TestSelectModelClampsAndSavesLevel(t *testing.T) {
	cfgTestSetup(t)
	modelCacheMu.Lock()
	modelCache[clinepassURL] = []modelInfo{{id: "gpt-x", levels: []string{"low", "high", "max"}}}
	modelCacheMu.Unlock()
	t.Setenv("CLINE_API_KEY", "cp-key")
	cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "xhigh", key: "k"}
	if err := selectModel(&cfg, "clinepass/gpt-x", true); err != nil {
		t.Fatal(err)
	}
	if cfg.provider != "clinepass" || cfg.model != "gpt-x" || cfg.effort != "high" {
		t.Errorf("cfg = %+v", cfg)
	}
	got := cfgTestRead(t)
	for _, want := range []string{"MINI_PROVIDER=clinepass", "MINI_MODEL=gpt-x", "MINI_EFFORT=high", "model=gpt-x"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestSetThinking(t *testing.T) {
	cfgTestSetup(t)
	cfg := config{provider: "opencode", baseURL: "http://unused", model: "deepseek-v4.1-flash", effort: "high"}
	for _, level := range thinkLevels {
		if err := setThinking(&cfg, level, false); err != nil {
			t.Errorf("level %s: %v", level, err)
		}
		if cfg.effort != level {
			t.Errorf("level %s set effort %q", level, cfg.effort)
		}
	}
	if err := setThinking(&cfg, "none", false); err != nil || cfg.effort != "off" {
		t.Errorf("none: effort=%q err=%v", cfg.effort, err)
	}
	cfg.effort = "low"
	err := setThinking(&cfg, "turbo", false)
	if err == nil {
		t.Fatal("turbo accepted")
	}
	for _, level := range thinkLevels {
		if !strings.Contains(err.Error(), level) {
			t.Errorf("error %q does not list %s", err, level)
		}
	}
	if cfg.effort != "low" {
		t.Errorf("failed set changed effort to %q", cfg.effort)
	}

	if err := setThinking(&cfg, "medium", true); err != nil {
		t.Fatal(err)
	}
	if got := cfgTestRead(t); !strings.Contains(got, "MINI_EFFORT=medium") {
		t.Errorf("saved file = %q", got)
	}
	cfgTestMode(t)
}
