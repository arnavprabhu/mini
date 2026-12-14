//go:build windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// Console mode flags and the creation flag used by the Windows calls below.
const (
	sysEnableProcessedInput = 0x0001
	sysEnableLineInput      = 0x0002
	sysEnableEchoInput      = 0x0004
	sysEnableVTProcessing   = 0x0004
	sysEnableVTInput        = 0x0200
	sysCreateNewGroup       = 0x00000200
	sysUTF8                 = 65001
)

var (
	sysKernel32 = syscall.NewLazyDLL("kernel32.dll")

	sysProcGetConsoleMode      = sysKernel32.NewProc("GetConsoleMode")
	sysProcSetConsoleMode      = sysKernel32.NewProc("SetConsoleMode")
	sysProcGetConsoleCP        = sysKernel32.NewProc("GetConsoleCP")
	sysProcSetConsoleCP        = sysKernel32.NewProc("SetConsoleCP")
	sysProcGetConsoleOutputCP  = sysKernel32.NewProc("GetConsoleOutputCP")
	sysProcSetConsoleOutputCP  = sysKernel32.NewProc("SetConsoleOutputCP")
	sysProcGetScreenBufferInfo = sysKernel32.NewProc("GetConsoleScreenBufferInfo")
)

// sysTermSaved reports whether sysTerminalSetup saved the terminal state.
var (
	sysTermSaved                    bool
	sysSavedInMode, sysSavedOutMode uint32
	sysSavedInCP, sysSavedOutCP     uint32
)

// sysCoord, sysRect and sysScreenBufferInfo mirror the Windows console structs.
type sysCoord struct{ X, Y int16 }

type sysRect struct{ Left, Top, Right, Bottom int16 }

type sysScreenBufferInfo struct {
	size, cursor sysCoord
	attrs        uint16
	window       sysRect
	maxSize      sysCoord
}

func sysGetConsoleMode(h syscall.Handle) (uint32, error) {
	var mode uint32
	r, _, err := sysProcGetConsoleMode.Call(uintptr(h), uintptr(unsafe.Pointer(&mode)))
	if r == 0 {
		return 0, err
	}
	return mode, nil
}

// sysSetConsoleMode sets the mode of a console handle; failures are ignored.
func sysSetConsoleMode(h syscall.Handle, mode uint32) {
	sysProcSetConsoleMode.Call(uintptr(h), uintptr(mode))
}

func sysConsoleCP(get *syscall.LazyProc) uint32 {
	r, _, _ := get.Call()
	return uint32(r)
}

func sysSetCP(set *syscall.LazyProc, cp uint32) {
	set.Call(uintptr(cp))
}

// sysProcSetup gives the command its own process group and kills the whole tree on cancel.
func sysProcSetup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: sysCreateNewGroup}
	cmd.Cancel = func() error {
		kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		if err := kill.Run(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}

// sysTerminalSetup saves the console state and switches stdin to raw-ish input.
func sysTerminalSetup() error {
	in := syscall.Handle(os.Stdin.Fd())
	inMode, err := sysGetConsoleMode(in)
	if err != nil {
		return errors.New("stdin is not a console")
	}
	out := syscall.Handle(os.Stdout.Fd())
	outMode, outErr := sysGetConsoleMode(out)
	sysSavedInMode, sysSavedOutMode = inMode, outMode
	sysSavedInCP = sysConsoleCP(sysProcGetConsoleCP)
	sysSavedOutCP = sysConsoleCP(sysProcGetConsoleOutputCP)
	sysTermSaved = true
	sysSetConsoleMode(in, inMode&^(sysEnableLineInput|sysEnableEchoInput|sysEnableProcessedInput)|sysEnableVTInput)
	if outErr == nil {
		sysSetConsoleMode(out, outMode|sysEnableVTProcessing)
	}
	sysSetCP(sysProcSetConsoleCP, sysUTF8)
	sysSetCP(sysProcSetConsoleOutputCP, sysUTF8)
	return nil
}

// sysRestore puts the console back the way sysTerminalSetup found it.
func sysRestore() {
	if !sysTermSaved {
		return
	}
	sysTermSaved = false
	sysSetConsoleMode(syscall.Handle(os.Stdin.Fd()), sysSavedInMode)
	sysSetConsoleMode(syscall.Handle(os.Stdout.Fd()), sysSavedOutMode)
	sysSetCP(sysProcSetConsoleCP, sysSavedInCP)
	sysSetCP(sysProcSetConsoleOutputCP, sysSavedOutCP)
}

// The output state saved by sysOutputSetup, for sysOutputRestore.
var (
	sysOutSaved            bool
	sysOutCP               uint32
	sysOutMode, sysErrMode uint32
	sysOutOK, sysErrOK     bool
)

// sysOutputSetup turns on virtual terminal output on consoles and sets UTF-8 output.
func sysOutputSetup() {
	sysOutCP = sysConsoleCP(sysProcGetConsoleOutputCP)
	mode, err := sysGetConsoleMode(syscall.Handle(os.Stdout.Fd()))
	sysOutMode, sysOutOK = mode, err == nil
	mode, err = sysGetConsoleMode(syscall.Handle(os.Stderr.Fd()))
	sysErrMode, sysErrOK = mode, err == nil
	sysOutSaved = true
	if sysOutOK {
		sysSetConsoleMode(syscall.Handle(os.Stdout.Fd()), sysOutMode|sysEnableVTProcessing)
	}
	if sysErrOK {
		sysSetConsoleMode(syscall.Handle(os.Stderr.Fd()), sysErrMode|sysEnableVTProcessing)
	}
	sysSetCP(sysProcSetConsoleOutputCP, sysUTF8)
}

// sysOutputRestore puts the console back the way sysOutputSetup found it.
func sysOutputRestore() {
	if !sysOutSaved {
		return
	}
	sysOutSaved = false
	if sysOutOK {
		sysSetConsoleMode(syscall.Handle(os.Stdout.Fd()), sysOutMode)
	}
	if sysErrOK {
		sysSetConsoleMode(syscall.Handle(os.Stderr.Fd()), sysErrMode)
	}
	sysSetCP(sysProcSetConsoleOutputCP, sysOutCP)
}

// sysTermWidth is the console window width in columns, 80 when unknown.
func sysTermWidth() int {
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		var info sysScreenBufferInfo
		r, _, _ := sysProcGetScreenBufferInfo.Call(uintptr(syscall.Handle(f.Fd())), uintptr(unsafe.Pointer(&info)))
		if w := int(info.window.Right-info.window.Left) + 1; r != 0 && w > 4 {
			return w
		}
	}
	return 80
}

var (
	sysShellOnce                   sync.Once
	sysShellName, sysShellKindName string
)

func sysFindShell() (string, string) {
	sysShellOnce.Do(func() {
		sysShellName, sysShellKindName = sysPickShell(sysBashCandidates(), sysOnPath("pwsh.exe") != "")
	})
	return sysShellName, sysShellKindName
}

func sysShell(script string) (string, []string) {
	name, kind := sysFindShell()
	if kind == "powershell" {
		return name, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script}
	}
	return name, []string{"-c", script}
}

func sysShellKind() string {
	_, kind := sysFindShell()
	return kind
}

// sysOnPath returns the first file called name on PATH, or "".
func sysOnPath(name string) string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return ""
}

// sysUnderRoot reports whether p is root or inside it, ignoring case.
func sysUnderRoot(p, root string) bool {
	if root == "" {
		return false
	}
	p = strings.ToLower(filepath.Clean(p))
	root = strings.ToLower(filepath.Clean(root))
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// sysBashCandidates lists the Git Bash programs that exist, best first.
func sysBashCandidates() []string {
	var out []string
	add := func(p string) bool {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			out = append(out, p)
			return true
		}
		return false
	}
	if git := sysOnPath("git.exe"); git != "" {
		add(filepath.Join(filepath.Dir(filepath.Dir(git)), "bin", "bash.exe"))
	}
	if dir := os.Getenv("ProgramFiles"); dir != "" {
		add(filepath.Join(dir, "Git", "bin", "bash.exe"))
	}
	if dir := os.Getenv("LocalAppData"); dir != "" {
		add(filepath.Join(dir, "Programs", "Git", "bin", "bash.exe"))
	}
	root := os.Getenv("SystemRoot")
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		p := filepath.Join(dir, "bash.exe")
		if dir != "" && !sysUnderRoot(p, root) && add(p) {
			break // the one in System32 starts WSL, which sees another file system
		}
	}
	return out
}
