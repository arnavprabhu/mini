package main

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"
)

// needsBash skips a test that runs bash scripts on a machine where the shell
// is PowerShell: those scripts do not exist there.
func needsBash(t *testing.T) {
	t.Helper()
	if sysShellKind() != "bash" {
		t.Skip("the test runs bash scripts and this machine has no bash")
	}
}

func TestSysPickShell(t *testing.T) {
	for _, c := range []struct {
		name     string
		bash     []string
		pwsh     bool
		wantName string
		wantKind string
	}{
		{"first bash wins", []string{`C:\Git\bin\bash.exe`, `C:\Other\bash.exe`}, true, `C:\Git\bin\bash.exe`, "bash"},
		{"pwsh", nil, true, "pwsh.exe", "powershell"},
		{"powershell", nil, false, "powershell.exe", "powershell"},
	} {
		name, kind := sysPickShell(c.bash, c.pwsh)
		if name != c.wantName || kind != c.wantKind {
			t.Errorf("%s: got (%q, %q), want (%q, %q)", c.name, name, kind, c.wantName, c.wantKind)
		}
	}
}

func TestSysShell(t *testing.T) {
	const script = "echo hi"
	name, args := sysShell(script)
	if name == "" || len(args) < 2 || args[len(args)-1] != script {
		t.Fatalf("sysShell(%q) = %q %q", script, name, args)
	}
	if runtime.GOOS != "windows" {
		if name != "bash" || sysShellKind() != "bash" || len(args) != 2 || args[0] != "-c" {
			t.Errorf("unix shell = %q %q (%s), want bash -c", name, args, sysShellKind())
		}
		return
	}
	switch kind := sysShellKind(); kind {
	case "bash":
		if len(args) != 2 || args[0] != "-c" {
			t.Errorf("bash args = %q", args)
		}
	case "powershell":
		if len(args) != 5 || args[0] != "-NoLogo" || args[1] != "-NoProfile" || args[2] != "-NonInteractive" || args[3] != "-Command" {
			t.Errorf("powershell args = %q", args)
		}
	default:
		t.Errorf("unknown shell kind %q", kind)
	}
}

// TestShellKillsProcessTree checks that a timeout kills the whole tree: the
// background sleep must not keep the script alive.
func TestShellKillsProcessTree(t *testing.T) {
	needsBash(t)
	start := time.Now()
	got, err := shell(context.Background(), "sleep 30 & wait", 2)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("shell returned after %s, want a few seconds", d)
	}
	if !strings.HasSuffix(got, "[timed out after 2s]") {
		t.Errorf("result = %q, want the timeout marker", got)
	}
}
