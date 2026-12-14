package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
		"OPENAI_API_KEY", "OPENROUTER_API_KEY", "DEEPSEEK_API_KEY", "GROQ_API_KEY", "GEMINI_API_KEY",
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

func TestReadSettingsAndProviders(t *testing.T) {
	cfgTestSetup(t)
	cfgTestWrite(t, `MINI_PROVIDER=openrouter
MINI_MODEL=file-model

# section comment
[openrouter]
key=stored-or
model=stored-or-model

[groq]
url=https://groq.example/v1

[zeta]
url=https://zeta.example/v1
key=z-key
model=z-model

[alpha]
url=https://alpha.example/v1

[bad.name]
url=https://ignored.example/v1
`)
	got := readSettings()
	if len(got) != 2 || got["MINI_PROVIDER"] != "openrouter" || got["MINI_MODEL"] != "file-model" {
		t.Errorf("readSettings = %v", got)
	}
	all := providers()
	if len(all) != len(provBuiltins)+2 {
		t.Fatalf("providers returned %d, want %d", len(all), len(provBuiltins)+2)
	}
	for i, want := range []string{"opencode", "openai", "openrouter", "deepseek", "groq", "gemini", "ollama", "lmstudio", "llamacpp"} {
		if all[i].name != want {
			t.Errorf("built-in %d = %s, want %s", i, all[i].name, want)
		}
	}
	if all[len(all)-2].name != "alpha" || all[len(all)-1].name != "zeta" {
		t.Errorf("custom order = %s, %s", all[len(all)-2].name, all[len(all)-1].name)
	}
	p, ok := findProvider("openrouter")
	if !ok || p.key != "stored-or" || p.model != "stored-or-model" || p.url != "https://openrouter.ai/api/v1" || p.keyEnv != "OPENROUTER_API_KEY" || !p.needsKey || !p.builtin {
		t.Errorf("openrouter = %+v ok=%v", p, ok)
	}
	p, ok = findProvider("groq")
	if !ok || p.url != "https://groq.example/v1" || p.keyEnv != "GROQ_API_KEY" || !p.builtin {
		t.Errorf("groq = %+v ok=%v", p, ok)
	}
	p, ok = findProvider("zeta")
	if !ok || p.url != "https://zeta.example/v1" || p.key != "z-key" || p.model != "z-model" || p.keyEnv != "" || !p.needsKey || p.builtin {
		t.Errorf("zeta = %+v ok=%v", p, ok)
	}
	if _, ok := findProvider("bad.name"); ok {
		t.Error("invalid section name was listed as a provider")
	}
	if _, ok := findProvider("nope"); ok {
		t.Error("unknown provider found")
	}
	ollama, _ := findProvider("ollama")
	if ollama.needsKey || ollama.keyEnv != "" {
		t.Errorf("ollama = %+v", ollama)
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
			cfg.model != "file-model" || cfg.effort != "low" || cfg.key != "file-top-key" {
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
		t.Setenv("MINI_PROVIDER", "groq")
		t.Setenv("MINI_BASE_URL", "https://env-base/v1")
		t.Setenv("MINI_MODEL", "env-model")
		t.Setenv("MINI_EFFORT", "max")
		t.Setenv("MINI_API_KEY", "env-key")
		t.Setenv("GROQ_API_KEY", "groq-env-key")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "groq" || cfg.baseURL != "https://env-base/v1" ||
			cfg.model != "env-model" || cfg.effort != "max" || cfg.key != "env-key" {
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
		cfgTestWrite(t, `MINI_PROVIDER=openai

[openai]
model=gpt-x
`)
		t.Setenv("OPENAI_API_KEY", "sk-env-key")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "openai" || cfg.baseURL != "https://api.openai.com/v1" ||
			cfg.model != "gpt-x" || cfg.key != "sk-env-key" {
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
		t.Setenv("MINI_PROVIDER", "openai")
		cfg, err := loadConfig()
		if !errors.Is(err, errNoKey) {
			t.Fatalf("err = %v, want errNoKey", err)
		}
		want := "no API key for openai: run mini and use /login, or set OPENAI_API_KEY"
		if err.Error() != want {
			t.Errorf("err = %q, want %q", err, want)
		}
		if cfg.provider != "openai" || cfg.baseURL != "https://api.openai.com/v1" || cfg.key != "" {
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

	if err := saveProvider(provider{name: "openai", url: "https://api.openai.com/v1", key: "sk-test", model: "gpt-x", builtin: true}); err != nil {
		t.Fatal(err)
	}
	got = cfgTestRead(t)
	start := strings.Index(got, "[openai]")
	if start < 0 {
		t.Fatalf("openai section missing:\n%s", got)
	}
	sec := got[start:]
	if strings.Contains(sec, "url=") {
		t.Errorf("built-in default url written:\n%s", got)
	}
	if !strings.Contains(sec, "key=sk-test") || !strings.Contains(sec, "model=gpt-x") {
		t.Errorf("openai fields missing:\n%s", got)
	}

	if err := saveProvider(provider{name: "openai", url: "https://alt.openai/v1", key: "sk-test", model: "gpt-y", builtin: true}); err != nil {
		t.Fatal(err)
	}
	got = cfgTestRead(t)
	if !strings.Contains(got, "url=https://alt.openai/v1") || !strings.Contains(got, "model=gpt-y") {
		t.Errorf("updated openai section wrong:\n%s", got)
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

func TestSelectModel(t *testing.T) {
	t.Run("model only", func(t *testing.T) {
		cfgTestSetup(t)
		cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "high", key: "k"}
		if err := selectModel(&cfg, "new-model", false); err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "opencode" || cfg.baseURL != "u" || cfg.model != "new-model" || cfg.effort != "high" || cfg.key != "k" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("unknown prefix keeps slashes and colon", func(t *testing.T) {
		cfgTestSetup(t)
		cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "high", key: "k"}
		if err := selectModel(&cfg, "meta/llama-3:free", false); err != nil {
			t.Fatal(err)
		}
		if cfg.model != "meta/llama-3:free" || cfg.provider != "opencode" || cfg.effort != "high" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("known provider and id with slash and colon", func(t *testing.T) {
		cfgTestSetup(t)
		t.Setenv("OPENROUTER_API_KEY", "or-key")
		cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "medium", key: "k"}
		if err := selectModel(&cfg, "openrouter/deepseek/deepseek-chat:free", false); err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "openrouter" || cfg.baseURL != "https://openrouter.ai/api/v1" ||
			cfg.model != "deepseek/deepseek-chat:free" || cfg.key != "or-key" || cfg.effort != "medium" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("level suffix", func(t *testing.T) {
		cfgTestSetup(t)
		t.Setenv("OPENAI_API_KEY", "oa-key")
		cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "low", key: "k"}
		if err := selectModel(&cfg, "openai/gpt-5:high", false); err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "openai" || cfg.model != "gpt-5" || cfg.effort != "high" || cfg.key != "oa-key" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("none level", func(t *testing.T) {
		cfgTestSetup(t)
		cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "high", key: "k"}
		if err := selectModel(&cfg, "m:none", false); err != nil {
			t.Fatal(err)
		}
		if cfg.model != "m" || cfg.effort != "off" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("unknown prefix with level", func(t *testing.T) {
		cfgTestSetup(t)
		cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "low", key: "k"}
		if err := selectModel(&cfg, "meta/llama-3:max", false); err != nil {
			t.Fatal(err)
		}
		if cfg.model != "meta/llama-3" || cfg.effort != "max" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("provider only uses stored model", func(t *testing.T) {
		cfgTestSetup(t)
		cfgTestWrite(t, "[openrouter]\nkey=k-or\nmodel=stored-or\n")
		cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "high", key: "k"}
		if err := selectModel(&cfg, "openrouter/", false); err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "openrouter" || cfg.baseURL != "https://openrouter.ai/api/v1" ||
			cfg.model != "stored-or" || cfg.key != "k-or" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("provider only uses default model", func(t *testing.T) {
		cfgTestSetup(t)
		keyPath := cfgKeyPath()
		if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keyPath, []byte("oc-key\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := config{provider: "openai", baseURL: "u", model: "old", effort: "high", key: "k"}
		if err := selectModel(&cfg, "opencode/", false); err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "opencode" || cfg.model != "deepseek-v4.1-flash" || cfg.key != "oc-key" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("provider only without model", func(t *testing.T) {
		cfgTestSetup(t)
		cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "high", key: "k"}
		err := selectModel(&cfg, "openai/", false)
		if err == nil || !strings.Contains(err.Error(), "pick a model") {
			t.Fatalf("err = %v, want pick a model", err)
		}
		if cfg.provider != "openai" || cfg.baseURL != "https://api.openai.com/v1" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("switch provider without key", func(t *testing.T) {
		cfgTestSetup(t)
		cfgTestWrite(t, "[openrouter]\nmodel=foo\n")
		cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "high", key: "k"}
		err := selectModel(&cfg, "openrouter/foo", false)
		if !errors.Is(err, errNoKey) {
			t.Fatalf("err = %v, want errNoKey", err)
		}
		if !strings.Contains(err.Error(), "openrouter") || !strings.Contains(err.Error(), "OPENROUTER_API_KEY") {
			t.Errorf("err = %q", err)
		}
		if cfg.provider != "openrouter" || cfg.baseURL != "https://openrouter.ai/api/v1" ||
			cfg.model != "foo" || cfg.key != "" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("custom and keyless providers", func(t *testing.T) {
		cfgTestSetup(t)
		cfgTestWrite(t, `[work]
url=https://llm.example.com/v1
key=abc
model=big-model

[ollama]
model=llama3
`)
		cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "high", key: "k"}
		if err := selectModel(&cfg, "work/big-model:low", false); err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "work" || cfg.baseURL != "https://llm.example.com/v1" ||
			cfg.model != "big-model" || cfg.key != "abc" || cfg.effort != "low" {
			t.Errorf("work cfg = %+v", cfg)
		}
		if err := selectModel(&cfg, "ollama/", false); err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "ollama" || cfg.baseURL != "http://localhost:11434/v1" ||
			cfg.model != "llama3" || cfg.key != "" {
			t.Errorf("ollama cfg = %+v", cfg)
		}
	})
	t.Run("stored key beats environment", func(t *testing.T) {
		cfgTestSetup(t)
		cfgTestWrite(t, "[openrouter]\nkey=stored\nmodel=m\n")
		t.Setenv("OPENROUTER_API_KEY", "env-or")
		cfg := config{}
		if err := selectModel(&cfg, "openrouter/", false); err != nil {
			t.Fatal(err)
		}
		if cfg.key != "stored" {
			t.Errorf("key = %q", cfg.key)
		}
	})
	t.Run("save keeps comments and writes files", func(t *testing.T) {
		cfgTestSetup(t)
		cfgTestWrite(t, `# keep
MINI_PROVIDER=opencode
MINI_MODEL=old
MINI_EFFORT=low

[openrouter]
# section note
key=or-key
model=old-model
`)
		cfg := config{provider: "opencode", baseURL: "https://opencode.ai/inference/go/openai/v1", model: "old", effort: "low", key: "k"}
		if err := selectModel(&cfg, "openrouter/new-model:high", true); err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "openrouter" || cfg.model != "new-model" || cfg.effort != "high" || cfg.key != "or-key" {
			t.Errorf("cfg = %+v", cfg)
		}
		got := cfgTestRead(t)
		for _, want := range []string{
			"# keep", "# section note", "MINI_PROVIDER=openrouter", "MINI_MODEL=new-model",
			"MINI_EFFORT=high", "key=or-key", "model=new-model",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in:\n%s", want, got)
			}
		}
		if strings.Contains(got, "url=") {
			t.Errorf("built-in default url written:\n%s", got)
		}
		cfgTestMode(t)
	})
	t.Run("save with missing key saves and reports it", func(t *testing.T) {
		cfgTestSetup(t)
		cfg := config{provider: "opencode", baseURL: "https://opencode.ai/inference/go/openai/v1", model: "old", effort: "high", key: ""}
		err := selectModel(&cfg, "openrouter/new-model", true)
		if !errors.Is(err, errNoKey) {
			t.Fatalf("err = %v, want errNoKey", err)
		}
		got := cfgTestRead(t)
		for _, want := range []string{"MINI_PROVIDER=openrouter", "MINI_MODEL=new-model", "[openrouter]", "model=new-model"} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in:\n%s", want, got)
			}
		}
	})
	t.Run("save with environment override", func(t *testing.T) {
		cfgTestSetup(t)
		t.Setenv("MINI_MODEL", "env-model")
		cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "high", key: "k"}
		if err := selectModel(&cfg, "new-model", true); err != nil {
			t.Fatal(err)
		}
		if got := envOverrides(); !slices.Equal(got, []string{"MINI_MODEL"}) {
			t.Errorf("envOverrides = %v", got)
		}
	})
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

func TestThinkingLevelsFromModels(t *testing.T) {
	cfgTestSetup(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[{"id":"deepseek-v4.1-flash","capabilities":{"reasoning":{"supported":true,"effort":["low","high"]}}},{"id":"gpt-x","capabilities":{"reasoning":{"supported":true,"effort":["none","max"]}}}]}`))
	}))
	defer srv.Close()
	cfg := config{provider: "opencode", baseURL: srv.URL, model: "deepseek-v4.1-flash", effort: "high"}
	if _, err := listModels(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if got := modelLevels(cfg); !slices.Equal(got, []string{"low", "high"}) {
		t.Errorf("modelLevels = %v", got)
	}
	if err := setThinking(&cfg, "medium", false); err == nil || !strings.Contains(err.Error(), "low, high") {
		t.Errorf("medium err = %v", err)
	}
	if err := setThinking(&cfg, "high", false); err != nil || cfg.effort != "high" {
		t.Errorf("high effort=%q err=%v", cfg.effort, err)
	}
	cfg2 := config{provider: "opencode", baseURL: srv.URL, model: "gpt-x", effort: "high"}
	if err := setThinking(&cfg2, "off", false); err != nil || cfg2.effort != "off" {
		t.Errorf("off for none level: effort=%q err=%v", cfg2.effort, err)
	}
	if err := setThinking(&cfg2, "none", false); err != nil || cfg2.effort != "off" {
		t.Errorf("none for none level: effort=%q err=%v", cfg2.effort, err)
	}
	if err := setThinking(&cfg2, "low", false); err == nil {
		t.Error("low accepted for a model without low")
	}
	other := config{baseURL: "http://unknown", model: "x"}
	if got := modelLevels(other); !slices.Equal(got, thinkLevels) {
		t.Errorf("fallback levels = %v", got)
	}
}

func TestListModels(t *testing.T) {
	t.Run("extra fields headers and cache", func(t *testing.T) {
		cfgTestSetup(t)
		fail := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/models" {
				t.Errorf("%s %s", r.Method, r.URL.Path)
			}
			if r.Header.Get("Authorization") != "Bearer test-key" {
				t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
			}
			if r.Header.Get("User-Agent") != "mini/"+version {
				t.Errorf("User-Agent = %q", r.Header.Get("User-Agent"))
			}
			if fail {
				w.WriteHeader(401)
				w.Write([]byte("unauthorized"))
				return
			}
			w.Write([]byte(`{"object":"list","data":[
				{"id":"plain","name":"Plain Model","capabilities":{"reasoning":{"supported":true,"effort":["low","high"]}}},
				{"id":"bare","extra":"ignored"},
				{"id":"noreason","name":"No Reason","capabilities":{"reasoning":{"supported":false}}}
			]}`))
		}))
		defer srv.Close()
		cfg := config{baseURL: srv.URL, model: "plain", key: "test-key"}
		models, err := listModels(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(models) != 3 {
			t.Fatalf("models = %+v", models)
		}
		if models[0].id != "plain" || models[0].name != "Plain Model" || !slices.Equal(models[0].levels, []string{"low", "high"}) {
			t.Errorf("models[0] = %+v", models[0])
		}
		if models[1].id != "bare" || models[1].name != "" || len(models[1].levels) != 0 {
			t.Errorf("models[1] = %+v", models[1])
		}
		if models[2].id != "noreason" || models[2].name != "No Reason" || len(models[2].levels) != 0 {
			t.Errorf("models[2] = %+v", models[2])
		}
		if got := modelLevels(cfg); !slices.Equal(got, []string{"low", "high"}) {
			t.Errorf("modelLevels(plain) = %v", got)
		}
		bare := config{baseURL: srv.URL, model: "bare"}
		if got := modelLevels(bare); !slices.Equal(got, thinkLevels) {
			t.Errorf("modelLevels(bare) = %v", got)
		}
		// A failed refresh keeps the last successful list.
		fail = true
		if _, err := listModels(context.Background(), cfg); err == nil {
			t.Fatal("expected 401 error")
		}
		if got := modelLevels(cfg); !slices.Equal(got, []string{"low", "high"}) {
			t.Errorf("cached levels lost after failure: %v", got)
		}
	})
	t.Run("plain list", func(t *testing.T) {
		cfgTestSetup(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"data":[{"id":"m1"},{"id":"m2"}]}`))
		}))
		defer srv.Close()
		cfg := config{baseURL: srv.URL, key: "k"}
		models, err := listModels(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(models) != 2 || models[0].id != "m1" || models[0].name != "" || models[0].levels != nil {
			t.Errorf("models = %+v", models)
		}
		if got := modelLevels(config{baseURL: srv.URL, model: "m1"}); !slices.Equal(got, thinkLevels) {
			t.Errorf("modelLevels = %v", got)
		}
	})
	t.Run("empty key sends no auth header", func(t *testing.T) {
		cfgTestSetup(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(r.Header.Values("Authorization")) != 0 {
				t.Errorf("Authorization header sent: %q", r.Header.Values("Authorization"))
			}
			w.Write([]byte(`{"data":[{"id":"x"}]}`))
		}))
		defer srv.Close()
		models, err := listModels(context.Background(), config{baseURL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		if len(models) != 1 || models[0].id != "x" {
			t.Errorf("models = %+v", models)
		}
	})
	t.Run("401 error", func(t *testing.T) {
		cfgTestSetup(t)
		body := strings.Repeat("x", 200) + "TAIL"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(401)
			w.Write([]byte(body))
		}))
		defer srv.Close()
		_, err := listModels(context.Background(), config{baseURL: srv.URL, key: "k"})
		if err == nil {
			t.Fatal("expected error")
		}
		if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), strings.Repeat("x", 200)) {
			t.Errorf("err = %q", err)
		}
		if strings.Contains(err.Error(), "TAIL") {
			t.Errorf("error body not clipped to 200 bytes: %q", err)
		}
	})
	t.Run("bad json", func(t *testing.T) {
		cfgTestSetup(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("not json"))
		}))
		defer srv.Close()
		if _, err := listModels(context.Background(), config{baseURL: srv.URL}); err == nil {
			t.Error("malformed JSON accepted")
		}
	})
}
