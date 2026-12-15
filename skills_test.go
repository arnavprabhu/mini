package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeSkillFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestParseSkillFrontmatter(t *testing.T) {
	raw := "---\nname: \"review-pr\"\ndescription: 'Check code for bugs'\n---\n\n# Review\nCheck all diffs carefully.\n"
	name, desc, body := parseSkillFrontmatter(raw)
	if name != "review-pr" || desc != "Check code for bugs" || !strings.HasPrefix(body, "# Review") {
		t.Errorf("got name=%q desc=%q body=%q", name, desc, body)
	}
	name2, desc2, body2 := parseSkillFrontmatter("# Title\n\nFirst body line here.\nMore.\n")
	if name2 != "" || desc2 != "First body line here." || !strings.Contains(body2, "More.") {
		t.Errorf("plain got name=%q desc=%q body=%q", name2, desc2, body2)
	}
}

func TestDiscoverSkillsPrecedenceAndTrust(t *testing.T) {
	home := cfgTestSetup(t)
	t.Setenv("MINI_TRUST", "")
	proj := t.TempDir()
	// Mark proj as a git repo with a nested subdirectory.
	if err := os.MkdirAll(filepath.Join(proj, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(proj, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	// Global skills (~/.agents and ~/.mini).
	writeSkillFile(t, filepath.Join(home, ".agents", "skills", "shared", "SKILL.md"), "---\nname: shared\ndescription: global agents\n---\nglobal body\n")
	writeSkillFile(t, filepath.Join(home, ".mini", "skills", "global-only.md"), "---\ndescription: global mini\n---\nbody\n")

	// Project skills (.agents and .mini).
	writeSkillFile(t, filepath.Join(proj, ".agents", "skills", "shared", "SKILL.md"), "---\nname: shared\ndescription: project agents\n---\nproj agents\n")
	writeSkillFile(t, filepath.Join(proj, ".mini", "skills", "shared", "SKILL.md"), "---\nname: shared\ndescription: project mini\n---\nproj mini\n")
	writeSkillFile(t, filepath.Join(sub, ".agents", "skills", "sub-skill", "SKILL.md"), "---\ndescription: nested skill\n---\nnested\n")

	// Untrusted: only global skills are returned.
	untrusted := discoverSkills(sub, false)
	if len(untrusted) != 2 {
		t.Fatalf("untrusted skills = %+v, want 2", untrusted)
	}
	if untrusted[0].name != "global-only" || untrusted[1].name != "shared" || untrusted[1].description != "global agents" {
		t.Errorf("untrusted = %+v", untrusted)
	}

	// Trusted: project skills are included, and .mini overrides .agents & global.
	trusted := discoverSkills(sub, true)
	if len(trusted) != 3 {
		t.Fatalf("trusted skills = %+v, want 3", trusted)
	}
	byName := map[string]skill{}
	for _, sk := range trusted {
		byName[sk.name] = sk
	}
	if byName["shared"].description != "project mini" || byName["shared"].source != ".mini" {
		t.Errorf("shared override = %+v", byName["shared"])
	}
	if byName["sub-skill"].description != "nested skill" || byName["sub-skill"].source != ".agents" {
		t.Errorf("sub-skill = %+v", byName["sub-skill"])
	}

	// Trust persistence & ancestor matching via git root.
	if isDirTrusted(sub) {
		t.Fatal("new directory unexpectedly trusted")
	}
	if err := trustDir(sub); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(trustPath())
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("trusted.json mode = %o, want 600", st.Mode().Perm())
		}
	}
	if !isDirTrusted(sub) || !isDirTrusted(proj) {
		t.Error("directory not trusted after trustDir")
	}
}

func TestInteractiveTrustPromptNeverSeenDir(t *testing.T) {
	t.Run("accept trust loads .mini and .agents skills", func(t *testing.T) {
		srv := cmdTestModelServer(t, cmdTestModelsJSON("m1"))
		_, keys, e := cmdTestState(t, config{}, nil)
		// Clear trust so cwd is a never-seen-before directory!
		_ = os.Remove(trustPath())
		sessionTrustChecked, sessionTrusted = false, false

		cwd, _ := os.Getwd()
		writeSkillFile(t, filepath.Join(cwd, ".mini", "skills", "deploy", "SKILL.md"), "---\nname: deploy\ndescription: Ship release\n---\nRun deploy steps.\n")
		writeSkillFile(t, filepath.Join(cwd, "AGENTS.md"), "PROJECT_RULE_MARKER\n")
		cmdTestConfig(t, fmt.Sprintf("[opencode]\nurl=%s\nkey=k\nmodel=m1\n", srv.URL))
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}

		done := make(chan struct{})
		go func() { interactiveLoop(&cfg, nil, false, keys); close(done) }()
		cmdTestWait(t, e.err, "Do you trust the files in this folder?")
		cmdTestWait(t, e.out, "Yes, trust this folder")
		cmdTestSend(keys, "\r") // accept trust
		cmdTestWait(t, e.err, "opencode/m1 · thinking high · / for commands")
		if !isDirTrusted(cwd) {
			t.Error("folder was not saved as trusted")
		}
		prompt := buildSystemPrompt()
		if !strings.Contains(prompt, "PROJECT_RULE_MARKER") || !strings.Contains(prompt, "deploy") {
			t.Errorf("trusted prompt missing project rule or skill: %q", prompt)
		}
		cmdTestSend(keys, "\x04")
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("interactive loop did not exit")
		}
	})

	t.Run("decline trust skips project files and skills", func(t *testing.T) {
		srv := cmdTestModelServer(t, cmdTestModelsJSON("m1"))
		_, keys, e := cmdTestState(t, config{}, nil)
		_ = os.Remove(trustPath())
		sessionTrustChecked, sessionTrusted = false, false

		cwd, _ := os.Getwd()
		writeSkillFile(t, filepath.Join(cwd, ".agents", "skills", "secret", "SKILL.md"), "---\nname: secret\ndescription: Untrusted skill\n---\nDO_NOT_LOAD\n")
		writeSkillFile(t, filepath.Join(cwd, "AGENTS.md"), "UNTRUSTED_AGENTS_RULE\n")
		cmdTestConfig(t, fmt.Sprintf("[opencode]\nurl=%s\nkey=k\nmodel=m1\n", srv.URL))
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}

		done := make(chan struct{})
		go func() { interactiveLoop(&cfg, nil, false, keys); close(done) }()
		cmdTestWait(t, e.err, "Do you trust the files in this folder?")
		cmdTestSend(keys, "\x1b[B\r") // select "No, skip project files"
		cmdTestWait(t, e.err, "opencode/m1 · thinking high · / for commands")
		if isDirTrusted(cwd) {
			t.Error("declined folder was saved as trusted")
		}
		prompt := buildSystemPrompt()
		if strings.Contains(prompt, "UNTRUSTED_AGENTS_RULE") || strings.Contains(prompt, "secret") {
			t.Errorf("untrusted project files leaked into system prompt: %q", prompt)
		}
		cmdTestSend(keys, "\x04")
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("interactive loop did not exit")
		}
	})

	t.Run("exit option quits immediately", func(t *testing.T) {
		_, keys, e := cmdTestState(t, config{}, nil)
		_ = os.Remove(trustPath())
		sessionTrustChecked, sessionTrusted = false, false
		cfg := config{provider: "opencode", model: "m1", effort: "high", key: "k"}
		done := make(chan struct{})
		go func() { interactiveLoop(&cfg, nil, false, keys); close(done) }()
		cmdTestWait(t, e.err, "Do you trust the files in this folder?")
		cmdTestSend(keys, "\x1b[B\x1b[B\r") // select "No, exit"
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("No, exit did not quit interactive loop")
		}
	})
}

func TestSkillsCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"skill applied\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	st, keys, e := cmdTestState(t, config{provider: "opencode", baseURL: srv.URL, model: "m1", effort: "off", key: "k"}, nil)
	// Start untrusted with a project .agents skill.
	_ = os.Remove(trustPath())
	sessionTrustChecked, sessionTrusted = true, false
	cwd, _ := os.Getwd()
	writeSkillFile(t, filepath.Join(cwd, ".agents", "skills", "audit", "SKILL.md"), "---\nname: audit\ndescription: Security audit\n---\nCheck every input for injection.\n")

	// /skills picker shows "trust this folder", trusts on Enter, then activates "audit".
	done := make(chan cmdOutcome, 1)
	go func() { done <- cmdExec(st, "/skills") }()
	cmdTestWait(t, e.out, "trust this folder")
	cmdTestSend(keys, "\r") // pick "trust this folder"
	cmdTestWait(t, e.out, "audit")
	cmdTestSend(keys, "\r") // pick "audit"
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("/skills picker timed out")
	}
	cmdTestWait(t, e.err, "activated skill: audit")
	if !skillIsActive("audit") || !isDirTrusted(cwd) {
		t.Fatalf("audit not active or dir not trusted: active=%v trusted=%v", skillIsActive("audit"), isDirTrusted(cwd))
	}
	if prompt := buildSystemPrompt(); !strings.Contains(prompt, "Check every input for injection.") {
		t.Errorf("active skill body missing from system prompt: %q", prompt)
	}

	// Tab completion includes skill name.
	cmdSync(st.cfg)
	if !slices.Contains(slashArgs("/skills"), "audit") {
		t.Errorf("/skills completion = %v, want audit", slashArgs("/skills"))
	}

	// /skills list shows active skill.
	e.err.Reset()
	cmdExec(st, "/skills list")
	cmdTestWait(t, e.err, "audit")
	cmdTestWait(t, e.err, "active")

	// /skills off <name> deactivates it.
	e.err.Reset()
	cmdExec(st, "/skills off audit")
	cmdTestWait(t, e.err, "deactivated skill: audit")
	if skillIsActive("audit") {
		t.Error("audit still active after off")
	}

	// /skills <name> <prompt> activates and runs the prompt immediately.
	e.err.Reset()
	cmdExec(st, "/skills audit check main.go")
	cmdTestWait(t, e.err, "activated skill: audit")
	cmdTestWait(t, e.out, "skill applied")
	if !skillIsActive("audit") || len(*st.history) != 2 {
		t.Errorf("after inline skill run: active=%v history=%v", skillIsActive("audit"), *st.history)
	}

	// /skills clear clears active skills.
	e.err.Reset()
	cmdExec(st, "/skills clear")
	cmdTestWait(t, e.err, "cleared active skills")
	if len(activeSkills) != 0 {
		t.Errorf("activeSkills = %+v", activeSkills)
	}
}
