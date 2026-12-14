//go:build !windows

package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// savedStty holds the terminal state printed by "stty -g", for sysRestore.
var savedStty string

// sysStty runs stty with the arguments, attached to the real stdin.
func sysStty(args ...string) (string, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// sysProcSetup puts the command in its own process group, so a cancel kills the whole tree.
func sysProcSetup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}

// sysTerminalSetup saves the terminal state and switches to raw-ish input.
func sysTerminalSetup() error {
	saved, err := sysStty("-g")
	if err != nil {
		return err
	}
	savedStty = saved
	_, err = sysStty("-icanon", "-echo", "-isig", "-icrnl")
	return err
}

// sysRestore puts the terminal back the way sysTerminalSetup found it.
func sysRestore() {
	if savedStty == "" {
		return
	}
	cmd := exec.Command("stty", savedStty)
	cmd.Stdin = os.Stdin
	cmd.Run()
}

// sysOutputSetup does nothing on Unix.
func sysOutputSetup() {}

// sysOutputRestore does nothing on Unix.
func sysOutputRestore() {}

// sysTermWidth is the terminal width in columns from "stty size", 80 when unknown.
func sysTermWidth() int {
	out, err := sysStty("size")
	if err != nil {
		return 80
	}
	if f := strings.Fields(out); len(f) == 2 {
		if w, err := strconv.Atoi(f[1]); err == nil && w > 4 {
			return w
		}
	}
	return 80
}

// sysShell is the program that runs a script.
func sysShell(script string) (string, []string) {
	return "bash", []string{"-c", script}
}

func sysShellKind() string { return "bash" }
