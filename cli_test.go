package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestHelperMiniCLI runs main() inside a subprocess for CLI tests.
func TestHelperMiniCLI(t *testing.T) {
	if os.Getenv("MINI_TEST_CLI_HELPER") != "1" {
		return
	}
	var args []string
	if err := json.Unmarshal([]byte(os.Getenv("MINI_TEST_CLI_ARGS")), &args); err != nil {
		fmt.Fprintln(os.Stderr, "bad MINI_TEST_CLI_ARGS:", err)
		os.Exit(2)
	}
	os.Args = append([]string{"mini"}, args...)
	main()
	os.Exit(0)
}

// miniCLIEnv builds a clean environment for a mini CLI subprocess.
func miniCLIEnv(home string, args []string) []string {
	argBytes, _ := json.Marshal(args)
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "MINI_") {
			continue
		}
		switch name {
		case "CLINE_API_KEY", "CLINEPASS_API_KEY", "OPENCODE_API_KEY", "OPENROUTER_API_KEY", "CODEX_HOME":
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"HOME="+home,
		"USERPROFILE="+home,
		"MINI_TEST_CLI_HELPER=1",
		"MINI_TEST_CLI_ARGS="+string(argBytes),
		"MINI_NO_UPDATE_CHECK=1",
	)
}

// runMiniCLI runs the test binary's main() in a subprocess and returns stdout, stderr and exit code.
func runMiniCLI(t *testing.T, home, dir string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperMiniCLI$")
	cmd.Dir = dir
	cmd.Env = miniCLIEnv(home, args)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run mini CLI: %v", err)
		}
	}
	return stdout.String(), stderr.String(), code
}

func TestMiniCLIClinePassListModelsWithoutKey(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	out, errOut, code := runMiniCLI(t, home, cwd, "-provider", "clinepass", "-list-models")
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, errOut)
	}
	if !strings.Contains(out, "cline-pass/deepseek-v4.1-flash") {
		t.Errorf("output missing default ClinePass models:\n%s", out)
	}
}

func TestMiniCLIProviderFlags(t *testing.T) {
	t.Run("openrouter list-models without key or default model", func(t *testing.T) {
		home, cwd := t.TempDir(), t.TempDir()
		authCh := make(chan string, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/models" {
				t.Errorf("path = %q, want /models", r.URL.Path)
			}
			authCh <- r.Header.Get("Authorization")
			fmt.Fprint(w, `{"data":[{"id":"openrouter/model-a","name":"Model A"}]}`)
		}))
		defer srv.Close()
		cfgPath := filepath.Join(home, ".config", "mini", "config")
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgPath, []byte("[openrouter]\nurl="+srv.URL+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, errOut, code := runMiniCLI(t, home, cwd, "-provider", "openrouter", "-list-models")
		if code != 0 {
			t.Fatalf("exit = %d, stderr = %s", code, errOut)
		}
		if !strings.Contains(out, "openrouter/model-a") {
			t.Errorf("output missing model:\n%s", out)
		}
		if got := <-authCh; got != "" {
			t.Errorf("Authorization = %q, want none", got)
		}
	})

	t.Run("-provider X -m X/model does not double-prefix", func(t *testing.T) {
		home, cwd := t.TempDir(), t.TempDir()
		modelCh := make(chan string, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode request: %v", err)
			}
			modelCh <- body.Model
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
		}))
		defer srv.Close()
		cfgPath := filepath.Join(home, ".config", "mini", "config")
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgPath, []byte("[demo]\nurl="+srv.URL+"\nmodel=initial\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, errOut, code := runMiniCLI(t, home, cwd, "-provider", "demo", "-m", "demo/chosen-model", "-p", "hi")
		if code != 0 {
			t.Fatalf("exit = %d, stderr = %s", code, errOut)
		}
		select {
		case got := <-modelCh:
			if got != "chosen-model" {
				t.Errorf("request model = %q, want chosen-model", got)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("model request timed out")
		}
	})
}

func TestResolveProviderModelRef(t *testing.T) {
	for _, c := range []struct{ prov, ref, want string }{
		{"openrouter", "openrouter/deepseek/deepseek-chat", "openrouter/deepseek/deepseek-chat"},
		{"x", "x/model", "x/model"},
		{"x", "model", "x/model"},
		{"x", "", "x/"},
	} {
		if got := resolveProviderModelRef(c.prov, c.ref); got != c.want {
			t.Errorf("resolveProviderModelRef(%q, %q) = %q, want %q", c.prov, c.ref, got, c.want)
		}
	}
}
