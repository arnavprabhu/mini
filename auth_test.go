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

func TestCodexOAuthStorageAndDiscovery(t *testing.T) {
	dir := cfgTestSetup(t)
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
	had, err := oauthDeleteToken("codex")
	if err != nil || !had {
		t.Fatalf("delete = %v %v", had, err)
	}
	got, ok := oauthGetToken("codex")
	if !ok || got.AccessToken != jwtTok {
		t.Errorf("after delete external fallback = %+v ok=%v", got, ok)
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
		input, _ := body["input"].([]map[string]any)
		if len(input) != 4 || input[2]["type"] != "function_call" || input[3]["type"] != "function_call_output" {
			t.Errorf("input items = %+v", input)
		}
	})

	t.Run("stream parsing and end-to-end streamChat + models", func(t *testing.T) {
		cfgTestSetup(t)
		jwtTok := makeTestJWT(t, map[string]any{
			"exp": float64(time.Now().Add(time.Hour).Unix()),
			"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct_stream"},
		})
		if err := oauthSaveToken("codex", oauthToken{AccessToken: jwtTok, AccountID: "acct_stream"}); err != nil {
			t.Fatal(err)
		}
		var gotPath, gotAcct, gotBeta, gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" && r.URL.Path == "/models" {
				fmt.Fprint(w, `{"models":[{"slug":"gpt-6.3-astra","display_name":"GPT-6.3 Astra","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]},{"slug":"gpt-6.2-sol","supported_reasoning_levels":["medium","max"]}]}`)
				return
			}
			gotPath = r.URL.Path
			gotAcct = r.Header.Get("ChatGPT-Account-Id")
			gotBeta = r.Header.Get("OpenAI-Beta")
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)
			fmt.Fprint(w, strings.Join([]string{
				`data: {"type":"response.reasoning_summary_text.delta","delta":"thinking..."}`,
				`data: {"type":"response.output_text.delta","delta":"hello world"}`,
				`data: {"type":"response.output_item.added","output_index":1,"item":{"id":"fc_1","type":"function_call","call_id":"call_42","name":"read","arguments":""}}`,
				`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"{\"path\":\"a.go\"}"}`,
				`data: {"type":"response.completed","response":{"usage":{"input_tokens":120,"output_tokens":30,"input_tokens_details":{"cached_tokens":40}}}}`,
			}, "\n")+"\n")
		}))
		defer srv.Close()

		cfg := config{provider: "codex", baseURL: srv.URL, model: "gpt-6.3-astra", effort: "high", key: jwtTok, session: "s1"}
		models, err := listModels(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(models) != 2 || !slices.Equal(models[0].levels, []string{"low", "high"}) || !slices.Equal(models[1].levels, []string{"medium", "max"}) {
			t.Fatalf("codex models = %+v", models)
		}
		text, reason, field, calls, u, err := streamChat(context.Background(), cfg,
			[]map[string]any{{"role": "user", "content": "hi"}},
			func(string) {}, func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		if gotPath != "/responses" || gotAcct != "acct_stream" || gotBeta != "responses=experimental" || !strings.Contains(gotBody, `"store":false`) {
			t.Errorf("request: path=%q acct=%q beta=%q body=%s", gotPath, gotAcct, gotBeta, gotBody)
		}
		if text != "hello world" || reason != "thinking..." || field != "reasoning" || len(calls) != 1 || calls[0].id != "call_42" || u.prompt != 120 || u.cached != 40 {
			t.Errorf("output: text=%q reason=%q calls=%+v u=%+v", text, reason, calls, u)
		}
	})
}
