package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// makeTestJWT builds an unsigned 3-part JWT with the given payload claims for tests.
func makeTestJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	b, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	pay := base64.RawURLEncoding.EncodeToString(b)
	return hdr + "." + pay + ".sig"
}

func TestProviderHeaders(t *testing.T) {
	cases := []struct {
		name   string
		cfg    config
		key    string
		acct   string
		want   map[string]string
		absent []string
	}{
		{
			name:   "opencode",
			cfg:    config{provider: "opencode", session: "sess-1"},
			key:    "k-oc",
			want:   map[string]string{"Authorization": "Bearer k-oc", "X-Title": "mini", "x-opencode-session": "sess-1", "User-Agent": "mini/" + version},
			absent: []string{"X-Response-Format", "ChatGPT-Account-Id", "x-grok-client-identifier", "HTTP-Referer"},
		},
		{
			name:   "clinepass",
			cfg:    config{provider: "clinepass", session: "sess-2"},
			key:    "k-cp",
			want:   map[string]string{"Authorization": "Bearer k-cp", "X-Title": "mini", "X-Response-Format": "openai"},
			absent: []string{"x-opencode-session", "ChatGPT-Account-Id", "x-grok-client-identifier"},
		},
		{
			name:   "codex",
			cfg:    config{provider: "codex", session: "sess-3"},
			key:    "tok-codex",
			acct:   "acct-123",
			want:   map[string]string{"Authorization": "Bearer tok-codex", "ChatGPT-Account-Id": "acct-123", "OpenAI-Beta": "responses=experimental", "originator": codexOriginator, "session_id": "sess-3"},
			absent: []string{"x-opencode-session", "x-grok-client-identifier", "X-Response-Format"},
		},
		{
			name:   "supergrok",
			cfg:    config{provider: "supergrok", session: "sess-4"},
			key:    "tok-grok",
			want:   map[string]string{"Authorization": "Bearer tok-grok", "x-grok-client-identifier": "grok-shell", "x-grok-client-version": grokClientVersion, "User-Agent": "xai-grok-cli"},
			absent: []string{"x-opencode-session", "ChatGPT-Account-Id", "X-Response-Format"},
		},
		{
			name:   "openrouter",
			cfg:    config{provider: "openrouter", session: "sess-5"},
			key:    "k-or",
			want:   map[string]string{"Authorization": "Bearer k-or", "X-Title": "mini", "HTTP-Referer": "https://github.com/arnavprabhu/mini"},
			absent: []string{"x-opencode-session", "ChatGPT-Account-Id", "x-grok-client-identifier"},
		},
		{
			name:   "custom openai format",
			cfg:    config{provider: "myserver", session: "sess-6"},
			key:    "k-custom",
			want:   map[string]string{"Authorization": "Bearer k-custom", "X-Title": "mini", "User-Agent": "mini/" + version},
			absent: []string{"x-opencode-session", "ChatGPT-Account-Id", "x-grok-client-identifier", "X-Response-Format", "HTTP-Referer"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest("POST", "https://example.com/v1/chat/completions", nil)
			applyProviderHeaders(req, tc.cfg, tc.key, tc.acct)
			for k, want := range tc.want {
				if got := req.Header.Get(k); got != want {
					t.Errorf("header %s = %q, want %q", k, got, want)
				}
			}
			for _, k := range tc.absent {
				if got := req.Header.Get(k); got != "" {
					t.Errorf("unexpected header %s = %q", k, got)
				}
			}
		})
	}
}

func TestOpencodeAndClinePassEnvVars(t *testing.T) {
	t.Run("OPENCODE_API_KEY", func(t *testing.T) {
		cfgTestSetup(t)
		t.Setenv("OPENCODE_API_KEY", "oc-env-key")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "opencode" || cfg.key != "oc-env-key" {
			t.Errorf("cfg = %+v", cfg)
		}
	})
	t.Run("CLINEPASS_API_KEY fallback", func(t *testing.T) {
		cfgTestSetup(t)
		t.Setenv("MINI_PROVIDER", "clinepass")
		t.Setenv("CLINEPASS_API_KEY", "cp-alt-key")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.provider != "clinepass" || cfg.key != "cp-alt-key" || cfg.model != "cline-pass/deepseek-v4.1-flash" {
			t.Errorf("cfg = %+v", cfg)
		}
		t.Setenv("CLINE_API_KEY", "cp-primary-key")
		cfg, err = loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.key != "cp-primary-key" {
			t.Errorf("CLINE_API_KEY did not beat CLINEPASS_API_KEY: %q", cfg.key)
		}
	})
}

func TestClinePassModelsFiltering(t *testing.T) {
	cfgTestSetup(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Response-Format") != "openai" {
			t.Errorf("missing X-Response-Format header: %q", r.Header.Get("X-Response-Format"))
		}
		fmt.Fprint(w, `{"data":[{"id":"openai/gpt-6"},{"id":"cline-pass/deepseek-v4.1-flash","name":"DeepSeek"},{"id":"cline-pass/glm-5.3","name":"GLM"}]}`)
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

func TestJWTExtraction(t *testing.T) {
	tok := makeTestJWT(t, map[string]any{
		"exp": float64(1900000000),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_abc123",
		},
	})
	if got := jwtAccountID(tok); got != "acct_abc123" {
		t.Errorf("jwtAccountID = %q, want acct_abc123", got)
	}
	if got := jwtExpiry(tok); got != 1900000000 {
		t.Errorf("jwtExpiry = %d, want 1900000000", got)
	}
	if got := jwtAccountID("not-a-jwt"); got != "" {
		t.Errorf("bad jwt account = %q", got)
	}
}

func TestOAuthStorageAndExternalDiscovery(t *testing.T) {
	dir := cfgTestSetup(t)

	// External ~/.codex/auth.json discovery
	codexDir := filepath.Join(dir, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jwtTok := makeTestJWT(t, map[string]any{
		"exp": float64(time.Now().Add(time.Hour).Unix()),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_from_jwt",
		},
	})
	codexAuth := fmt.Sprintf(`{"auth_mode":"chatgpt","tokens":{"access_token":%q,"refresh_token":"ref-c","id_token":%q}}`, jwtTok, jwtTok)
	if err := os.WriteFile(filepath.Join(codexDir, "auth.json"), []byte(codexAuth), 0o600); err != nil {
		t.Fatal(err)
	}
	tok, ok := oauthGetToken("codex")
	if !ok || tok.AccessToken != jwtTok || tok.RefreshToken != "ref-c" || tok.AccountID != "acct_from_jwt" {
		t.Fatalf("codex external tok = %+v ok=%v", tok, ok)
	}

	// External ~/.grok/auth.json discovery with RFC3339 expiry
	grokDir := filepath.Join(dir, ".grok")
	if err := os.MkdirAll(grokDir, 0o755); err != nil {
		t.Fatal(err)
	}
	expTime := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	grokAuth := fmt.Sprintf(`{"access_token":"grok-ext","refresh_token":"ref-g","expires_at":%q}`, expTime.Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(grokDir, "auth.json"), []byte(grokAuth), 0o600); err != nil {
		t.Fatal(err)
	}
	gtok, ok := oauthGetToken("supergrok")
	if !ok || gtok.AccessToken != "grok-ext" || gtok.RefreshToken != "ref-g" || gtok.ExpiresAt != expTime.Unix() {
		t.Fatalf("supergrok external tok = %+v ok=%v", gtok, ok)
	}

	// Saving to mini's auth.json overrides external file and enforces mode 0600.
	saved := oauthToken{AccessToken: "mini-saved", RefreshToken: "mini-ref", AccountID: "acct-saved"}
	if err := oauthSaveToken("codex", saved); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(authPath())
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("auth.json mode = %o, want 600", st.Mode().Perm())
		}
	}
	got, ok := oauthGetToken("codex")
	if !ok || got.AccessToken != "mini-saved" || got.AccountID != "acct-saved" {
		t.Errorf("saved override = %+v ok=%v", got, ok)
	}
	had, err := oauthDeleteToken("codex")
	if err != nil || !had {
		t.Fatalf("delete = %v %v", had, err)
	}
	if oauthHasSavedToken("codex") {
		t.Error("oauthHasSavedToken true after delete")
	}
	// External file untouched and still discovered.
	got, ok = oauthGetToken("codex")
	if !ok || got.AccessToken != jwtTok {
		t.Errorf("after delete external fallback = %+v ok=%v", got, ok)
	}
}

func TestOAuthAutoRefreshAnd401Retry(t *testing.T) {
	cfgTestSetup(t)
	oldCodexURL, oldGrokURL := codexTokenURL, grokTokenURL
	t.Cleanup(func() { codexTokenURL, grokTokenURL = oldCodexURL, oldGrokURL })

	var refreshHits atomic.Int32
	tokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshHits.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.FormValue("grant_type") != "refresh_token" {
			t.Errorf("grant_type = %q", r.FormValue("grant_type"))
		}
		fmt.Fprint(w, `{"access_token":"fresh-tok","refresh_token":"fresh-ref","expires_in":3600}`)
	}))
	defer tokSrv.Close()
	grokTokenURL = tokSrv.URL

	// Proactive refresh when expired.
	if err := oauthSaveToken("supergrok", oauthToken{
		AccessToken:  "old-tok",
		RefreshToken: "old-ref",
		ExpiresAt:    time.Now().Add(-10 * time.Second).Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	var gotAuth string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer apiSrv.Close()

	cfg := config{provider: "supergrok", baseURL: apiSrv.URL, model: "grok-4.7", effort: "off", key: "old-tok"}
	text, _, _, _, _, err := streamChat(context.Background(), cfg, []map[string]any{{"role": "user", "content": "yo"}}, func(string) {}, func(string) {})
	if err != nil || text != "hi" || gotAuth != "Bearer fresh-tok" || refreshHits.Load() != 1 {
		t.Fatalf("proactive refresh: text=%q auth=%q hits=%d err=%v", text, gotAuth, refreshHits.Load(), err)
	}

	// Reactive 401 refresh + retry when token looks non-expired locally.
	if err := oauthSaveToken("supergrok", oauthToken{
		AccessToken:  "revoked-tok",
		RefreshToken: "ref-2",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	api401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			if r.Header.Get("Authorization") != "Bearer revoked-tok" {
				t.Errorf("attempt 1 auth = %q", r.Header.Get("Authorization"))
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fresh-tok" {
			t.Errorf("attempt 2 auth = %q", r.Header.Get("Authorization"))
		}
		fmt.Fprint(w, `{"data":[{"id":"grok-4.7"}]}`)
	}))
	defer api401.Close()

	models, err := listModels(context.Background(), config{provider: "supergrok", baseURL: api401.URL, key: "revoked-tok"})
	if err != nil || len(models) != 1 || attempts.Load() != 2 {
		t.Fatalf("401 retry listModels: models=%+v attempts=%d err=%v", models, attempts.Load(), err)
	}
}

func TestCodexOAuthPKCEFlow(t *testing.T) {
	cfgTestSetup(t)
	oldTokenURL, oldAddr, oldURI, oldOpen := codexTokenURL, codexRedirectAddr, codexRedirectURI, openBrowserFn
	t.Cleanup(func() {
		codexTokenURL, codexRedirectAddr, codexRedirectURI, openBrowserFn = oldTokenURL, oldAddr, oldURI, oldOpen
	})

	jwtTok := makeTestJWT(t, map[string]any{
		"exp": float64(time.Now().Add(time.Hour).Unix()),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_pkce",
		},
	})
	var gotVerifier, gotCode string
	tokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotVerifier = r.FormValue("code_verifier")
		gotCode = r.FormValue("code")
		fmt.Fprintf(w, `{"access_token":%q,"refresh_token":"ref-pkce","expires_in":3600}`, jwtTok)
	}))
	defer tokSrv.Close()
	codexTokenURL = tokSrv.URL

	// Pick an ephemeral free port for the loopback callback server.
	tmpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := tmpLn.Addr().String()
	tmpLn.Close()
	codexRedirectAddr = addr
	codexRedirectURI = "http://" + addr + "/auth/callback"

	openBrowserFn = func(authURL string) error {
		u, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		state := u.Query().Get("state")
		go func() {
			cb := fmt.Sprintf("http://%s/auth/callback?code=auth-code-99&state=%s", addr, state)
			resp, err := http.Get(cb)
			if err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}

	var out bytes.Buffer
	tok, err := codexOAuthLogin(context.Background(), &out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != jwtTok || tok.RefreshToken != "ref-pkce" || tok.AccountID != "acct_pkce" {
		t.Errorf("tok = %+v", tok)
	}
	if gotCode != "auth-code-99" || gotVerifier == "" {
		t.Errorf("code=%q verifier=%q", gotCode, gotVerifier)
	}

	// Test manual paste parser.
	code, err := parseAuthCallback("http://localhost:1455/auth/callback?code=manual123&state=s1", "s1")
	if err != nil || code != "manual123" {
		t.Errorf("parseAuthCallback = %q %v", code, err)
	}
	if _, err := parseAuthCallback("http://localhost:1455/auth/callback?code=x&state=wrong", "s1"); err == nil {
		t.Error("state mismatch accepted")
	}
}

func TestGrokDeviceLoginFlow(t *testing.T) {
	cfgTestSetup(t)
	oldDevURL, oldTokURL, oldInt, oldOpen := grokDeviceAuthURL, grokTokenURL, grokDefaultInterval, openBrowserFn
	t.Cleanup(func() {
		grokDeviceAuthURL, grokTokenURL, grokDefaultInterval, openBrowserFn = oldDevURL, oldTokURL, oldInt, oldOpen
	})
	grokDefaultInterval = 5 * time.Millisecond
	opened := ""
	openBrowserFn = func(u string) error { opened = u; return nil }

	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/device/code":
			fmt.Fprint(w, `{"device_code":"dev-1","user_code":"ABCD-1234","verification_uri":"https://accounts.x.ai/oauth2/device","verification_uri_complete":"https://accounts.x.ai/oauth2/device?user_code=ABCD-1234","expires_in":60,"interval":0}`)
		case "/token":
			n := polls.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"authorization_pending"}`)
				return
			}
			fmt.Fprint(w, `{"access_token":"grok-live-tok","refresh_token":"grok-live-ref","expires_in":7200}`)
		}
	}))
	defer srv.Close()
	grokDeviceAuthURL = srv.URL + "/device/code"
	grokTokenURL = srv.URL + "/token"

	var out bytes.Buffer
	tok, err := grokDeviceLogin(context.Background(), &out)
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "grok-live-tok" || tok.RefreshToken != "grok-live-ref" {
		t.Errorf("tok = %+v", tok)
	}
	if !strings.Contains(out.String(), "ABCD-1234") || opened != "https://accounts.x.ai/oauth2/device?user_code=ABCD-1234" {
		t.Errorf("out=%q opened=%q", out.String(), opened)
	}
}

func TestCodexResponsesAPI(t *testing.T) {
	t.Run("request body and history conversion", func(t *testing.T) {
		history := []map[string]any{
			{"role": "system", "content": "sys prompt"},
			{"role": "user", "content": "list files"},
			{
				"role":    "assistant",
				"content": "checking",
				"tool_calls": []any{
					map[string]any{
						"id":   "call_1",
						"type": "function",
						"function": map[string]any{
							"name":      "bash",
							"arguments": `{"command":"ls"}`,
						},
					},
				},
			},
			{"role": "tool", "tool_call_id": "call_1", "content": "a.go\n"},
		}
		cfg := config{provider: "codex", model: "gpt-6.3-astra", effort: "high"}
		body := responsesBody(cfg, history, responsesToolSchemas(), "")
		if body["instructions"] != "sys prompt" || body["store"] != false || body["stream"] != true || body["tool_choice"] != "auto" {
			t.Errorf("body meta wrong: %+v", body)
		}
		reasoning, _ := body["reasoning"].(map[string]any)
		if reasoning["effort"] != "high" {
			t.Errorf("reasoning = %+v", reasoning)
		}
		input, _ := body["input"].([]map[string]any)
		if len(input) != 4 {
			t.Fatalf("input len = %d, want 4: %+v", len(input), input)
		}
		if input[0]["role"] != "user" || input[1]["role"] != "assistant" || input[2]["type"] != "function_call" || input[3]["type"] != "function_call_output" {
			t.Errorf("input items = %+v", input)
		}
		if input[2]["call_id"] != "call_1" || input[2]["name"] != "bash" || input[3]["call_id"] != "call_1" {
			t.Errorf("tool items = %+v / %+v", input[2], input[3])
		}
	})

	t.Run("stream parsing and end-to-end streamChat + models", func(t *testing.T) {
		cfgTestSetup(t)
		jwtTok := makeTestJWT(t, map[string]any{
			"exp":                         float64(time.Now().Add(time.Hour).Unix()),
			"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct_stream"},
		})
		if err := oauthSaveToken("codex", oauthToken{AccessToken: jwtTok, AccountID: "acct_stream"}); err != nil {
			t.Fatal(err)
		}
		var gotPath, gotAcct, gotBeta, gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" && r.URL.Path == "/models" {
				if r.Header.Get("ChatGPT-Account-Id") != "acct_stream" {
					t.Errorf("models ChatGPT-Account-Id = %q", r.Header.Get("ChatGPT-Account-Id"))
				}
				fmt.Fprint(w, `{"models":[{"slug":"gpt-6.3-astra","display_name":"GPT-6.3 Astra","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]},{"slug":"gpt-6.2-sol","supported_reasoning_levels":["medium","max"]}]}`)
				return
			}
			gotPath = r.URL.Path
			gotAcct = r.Header.Get("ChatGPT-Account-Id")
			gotBeta = r.Header.Get("OpenAI-Beta")
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)
			fmt.Fprint(w, strings.Join([]string{
				`event: response.reasoning_summary_text.delta`,
				`data: {"type":"response.reasoning_summary_text.delta","delta":"thinking..."}`,
				``,
				`event: response.output_text.delta`,
				`data: {"type":"response.output_text.delta","delta":"hello "}`,
				``,
				`event: response.output_text.delta`,
				`data: {"type":"response.output_text.delta","delta":"world"}`,
				``,
				`event: response.output_item.added`,
				`data: {"type":"response.output_item.added","output_index":1,"item":{"id":"fc_1","type":"function_call","call_id":"call_42","name":"read","arguments":""}}`,
				``,
				`event: response.function_call_arguments.delta`,
				`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"{\"path\":\"a.go\"}"}`,
				``,
				`event: response.completed`,
				`data: {"type":"response.completed","response":{"usage":{"input_tokens":120,"output_tokens":30,"input_tokens_details":{"cached_tokens":40}}}}`,
				``,
			}, "\n"))
		}))
		defer srv.Close()

		cfg := config{provider: "codex", baseURL: srv.URL, model: "gpt-6.3-astra", effort: "high", key: jwtTok, session: "s1"}
		models, err := listModels(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(models) != 2 || models[0].id != "gpt-6.3-astra" || !slices.Equal(models[0].levels, []string{"low", "high"}) || !slices.Equal(models[1].levels, []string{"medium", "max"}) {
			t.Fatalf("codex models = %+v", models)
		}

		var gotText, gotReason string
		text, reason, field, calls, u, err := streamChat(context.Background(), cfg,
			[]map[string]any{{"role": "user", "content": "hi"}},
			func(s string) { gotText += s }, func(s string) { gotReason += s })
		if err != nil {
			t.Fatal(err)
		}
		if gotPath != "/responses" || gotAcct != "acct_stream" || gotBeta != "responses=experimental" {
			t.Errorf("request: path=%q acct=%q beta=%q", gotPath, gotAcct, gotBeta)
		}
		if !strings.Contains(gotBody, `"store":false`) || !strings.Contains(gotBody, `"instructions"`) {
			t.Errorf("responses body missing fields: %s", gotBody)
		}
		if text != "hello world" || gotText != "hello world" || reason != "thinking..." || gotReason != "thinking..." || field != "reasoning" {
			t.Errorf("output: text=%q reason=%q field=%q", text, reason, field)
		}
		if len(calls) != 1 || calls[0].id != "call_42" || calls[0].name != "read" || calls[0].arguments != `{"path":"a.go"}` {
			t.Errorf("calls = %+v", calls)
		}
		if u.prompt != 120 || u.completion != 30 || u.cached != 40 {
			t.Errorf("usage = %+v", u)
		}
	})

	t.Run("stream error event", func(t *testing.T) {
		s := "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"message\":\"quota exceeded\"}}}\n"
		if _, _, _, _, _, err := parseResponsesStream(strings.NewReader(s), func(string) {}, func(string) {}); err == nil || err.Error() != "quota exceeded" {
			t.Errorf("err = %v, want quota exceeded", err)
		}
	})
}

func TestInteractiveOAuthLoginAndLogout(t *testing.T) {
	oldDevURL, oldTokURL, oldInt, oldOpen := grokDeviceAuthURL, grokTokenURL, grokDefaultInterval, openBrowserFn
	t.Cleanup(func() {
		grokDeviceAuthURL, grokTokenURL, grokDefaultInterval, openBrowserFn = oldDevURL, oldTokURL, oldInt, oldOpen
	})
	grokDefaultInterval = 5 * time.Millisecond
	openBrowserFn = func(string) error { return nil }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/device/code":
			fmt.Fprint(w, `{"device_code":"d1","user_code":"GROK-99","verification_uri":"https://accounts.x.ai/oauth2/device","expires_in":60,"interval":0}`)
		case "/token":
			fmt.Fprint(w, `{"access_token":"sg-tok","refresh_token":"sg-ref","expires_in":3600}`)
		case "/models":
			fmt.Fprint(w, `{"data":[{"id":"grok-4.7","name":"Grok 4.7"},{"id":"grok-4.6","name":"Grok 4.6"}]}`)
		}
	}))
	defer srv.Close()
	grokDeviceAuthURL = srv.URL + "/device/code"
	grokTokenURL = srv.URL + "/token"

	st, keys, e := cmdTestState(t, config{provider: "opencode", baseURL: "http://old", model: "m", effort: "high", key: "k"}, nil)
	cmdTestConfig(t, fmt.Sprintf("[supergrok]\nurl=%s\n", srv.URL))

	done := make(chan cmdOutcome, 1)
	go func() { done <- cmdExec(st, "/login supergrok") }()
	cmdTestWait(t, e.err, "GROK-99")
	cmdTestWait(t, e.out, "model for supergrok")
	cmdTestSend(keys, "\r") // pick highlighted default grok-4.7
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("supergrok login timed out")
	}
	cmdTestWait(t, e.err, "logged in to supergrok (2 models)")
	cmdTestWait(t, e.err, "model: supergrok/grok-4.7")
	if st.cfg.provider != "supergrok" || st.cfg.model != "grok-4.7" || st.cfg.key != "sg-tok" {
		t.Errorf("cfg = %+v", st.cfg)
	}
	if !oauthHasSavedToken("supergrok") {
		t.Error("supergrok token not saved")
	}

	// /logout supergrok removes saved OAuth token.
	cmdSync(st.cfg)
	if !slices.Contains(slashArgs("/logout"), "supergrok") {
		t.Errorf("/logout args = %v missing supergrok", slashArgs("/logout"))
	}
	cmdExec(st, "/logout supergrok")
	cmdTestWait(t, e.err, "logged out of supergrok")
	if oauthHasSavedToken("supergrok") || st.cfg.key != "" {
		t.Errorf("after logout: saved=%v key=%q", oauthHasSavedToken("supergrok"), st.cfg.key)
	}
}
