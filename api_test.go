package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseStreamReasoningContent(t *testing.T) {
	s := `data: {"choices":[{"index":0,"delta":{"reasoning_content":"think "}}]}
data: {"choices":[{"index":0,"delta":{"reasoning_content":"more","content":"answer"}}]}
data: [DONE]
`
	text, reason, field, calls, _, err := parseStream(strings.NewReader(s), func(string) {}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if text != "answer" || reason != "think more" || field != "reasoning_content" || len(calls) != 0 {
		t.Errorf("text=%q reason=%q field=%q calls=%v", text, reason, field, calls)
	}
}

func TestPostStreamAuthorizationHeader(t *testing.T) {
	for _, key := range []string{"", "secret-key"} {
		want := ""
		if key != "" {
			want = "Bearer " + key
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Authorization"); got != want {
				t.Errorf("key %q: Authorization = %q, want %q", key, got, want)
			}
			w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
		}))
		cfg := config{baseURL: srv.URL, model: "m", effort: "off", key: key}
		text, _, _, _, _, err := postStream(context.Background(), cfg, []byte(`{}`), func(string) {}, func(string) {})
		srv.Close()
		if err != nil || text != "ok" {
			t.Errorf("key %q: text=%q err=%v", key, text, err)
		}
	}
}

func TestChatBodyEffortOff(t *testing.T) {
	for _, effort := range []string{"off", "none"} {
		body := chatBody(config{model: "m", effort: effort}, nil, nil, "")
		if _, ok := body["reasoning_effort"]; ok {
			t.Errorf("effort %q still sent reasoning_effort", effort)
		}
	}
	body := chatBody(config{model: "m", effort: "high"}, nil, nil, "")
	if body["reasoning_effort"] != "high" {
		t.Errorf("effort high sent %v", body["reasoning_effort"])
	}
}

func TestParseStreamReasoningLastFieldWins(t *testing.T) {
	s := `data: {"choices":[{"index":0,"delta":{"reasoning":"a","reasoning_content":"b"}}]}
data: [DONE]
`
	_, reason, field, _, _, err := parseStream(strings.NewReader(s), func(string) {}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if reason != "ab" || field != "reasoning_content" {
		t.Errorf("reason=%q field=%q", reason, field)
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
		t.Setenv("CLINE_API_KEY", "cp-key")
		cfg := config{provider: "opencode", baseURL: "u", model: "old", effort: "low", key: "k"}
		if err := selectModel(&cfg, "clinepass/cline-pass/glm-5.3:high", false); err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "clinepass" || cfg.model != "cline-pass/glm-5.3" || cfg.effort != "high" || cfg.key != "cp-key" {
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
		before := config{provider: "opencode", baseURL: "u", model: "old", effort: "high", key: "k"}
		cfg := before
		err := selectModel(&cfg, "openrouter/", false)
		if err == nil || !strings.Contains(err.Error(), "pick a model") {
			t.Fatalf("err = %v, want pick a model", err)
		}
		if cfg != before {
			t.Errorf("failed select changed cfg: %+v", cfg)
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

[local]
url=http://localhost:11434/v1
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
		if err := selectModel(&cfg, "local/", false); err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "local" || cfg.baseURL != "http://localhost:11434/v1" ||
			cfg.model != "llama3" || cfg.key != "" {
			t.Errorf("local cfg = %+v", cfg)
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

func TestThinkingLevelsFromModels(t *testing.T) {
	cfgTestSetup(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[{"id":"deepseek-v4.1-flash","capabilities":{"reasoning":{"supported":true,"effort":["low","high"]}}},{"id":"gpt-x","capabilities":{"reasoning":{"supported":true,"effort":["none","max"]}}},{"id":"mix","capabilities":{"reasoning":{"supported":true,"effort":["none","low","off","high"]}}}]}`))
	}))
	defer srv.Close()
	cfg := config{provider: "opencode", baseURL: srv.URL, model: "deepseek-v4.1-flash", effort: "high"}
	if _, err := listModels(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if got := modelLevels(cfg); !slices.Equal(got, []string{"off", "low", "high"}) {
		t.Errorf("modelLevels = %v", got)
	}
	if err := setThinking(&cfg, "medium", false); err == nil || !strings.Contains(err.Error(), "off, low, high") {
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
	mix := config{provider: "opencode", baseURL: srv.URL, model: "mix", effort: "high"}
	if got := modelLevels(mix); !slices.Equal(got, []string{"off", "low", "high"}) {
		t.Errorf("modelLevels(mix) = %v", got)
	}
	if err := setThinking(&mix, "none", false); err != nil || mix.effort != "off" {
		t.Errorf("none on mix: effort=%q err=%v", mix.effort, err)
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
		if got := modelLevels(cfg); !slices.Equal(got, []string{"off", "low", "high"}) {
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
		if got := modelLevels(cfg); !slices.Equal(got, []string{"off", "low", "high"}) {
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

func TestThinkClamp(t *testing.T) {
	cfgTestSetup(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[{"id":"m","capabilities":{"reasoning":{"effort":["low","high","max"]}}}]}`))
	}))
	defer srv.Close()
	base := config{provider: "openai", baseURL: srv.URL, model: "m"}
	if _, err := listModels(context.Background(), base); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		in, want string
		changed  bool
	}{
		{"xhigh", "high", true},
		{"minimal", "low", true},
		{"off", "off", false},
		{"high", "high", false},
	} {
		cfg := base
		cfg.effort = tc.in
		if got := thinkClamp(&cfg); got != tc.changed || cfg.effort != tc.want {
			t.Errorf("thinkClamp(%s) = %v, effort %s; want %v, %s", tc.in, got, cfg.effort, tc.changed, tc.want)
		}
	}
	unknown := base
	unknown.model, unknown.effort = "other", "xhigh"
	if thinkClamp(&unknown) || unknown.effort != "xhigh" {
		t.Errorf("unknown model changed: effort=%q", unknown.effort)
	}
	unknownBase := config{baseURL: "http://unknown", model: "m", effort: "xhigh"}
	if thinkClamp(&unknownBase) || unknownBase.effort != "xhigh" {
		t.Errorf("unknown base changed: effort=%q", unknownBase.effort)
	}
}

func TestOpenRouterHeaders(t *testing.T) {
	req, _ := http.NewRequest("POST", openrouterURL+"/chat/completions", nil)
	applyProviderHeaders(req, config{provider: "openrouter", session: "s1"}, "or-key", "")
	if req.Header.Get("Authorization") != "Bearer or-key" ||
		req.Header.Get("X-Title") != "mini" ||
		req.Header.Get("HTTP-Referer") != "https://github.com/arnavprabhu/mini" ||
		req.Header.Get("x-opencode-session") != "" {
		t.Errorf("headers = %+v", req.Header)
	}
}

func TestClinePassProvider(t *testing.T) {
	cfgTestSetup(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Response-Format") != "openai" {
			t.Errorf("missing X-Response-Format header: %q", r.Header.Get("X-Response-Format"))
		}
		w.Write([]byte(`{"data":[{"id":"openai/gpt-6"},{"id":"cline-pass/deepseek-v4.1-flash","name":"DeepSeek"},{"id":"cline-pass/glm-5.3","name":"GLM"}]}`))
	}))
	defer srv.Close()
	models, err := listModels(context.Background(), config{provider: "clinepass", baseURL: srv.URL, key: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].id != "cline-pass/deepseek-v4.1-flash" || models[1].id != "cline-pass/glm-5.3" {
		t.Errorf("models = %+v", models)
	}
}
