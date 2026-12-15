package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// searchBinLook locates bgrep (blood-lang.org) first, then rg; overridden in tests.
var searchBinLook = findSearchBin

// findSearchBin finds bgrep on PATH or standard user bin dirs, else rg.
func findSearchBin() (string, string) {
	if p, err := exec.LookPath("bgrep"); err == nil {
		return "bgrep", p
	}
	home := homeDir()
	for _, cand := range []string{
		filepath.Join(home, ".local", "bin", "bgrep"),
		filepath.Join(home, ".cargo", "bin", "bgrep"),
	} {
		if isFile(cand) {
			return "bgrep", cand
		}
	}
	if p, err := exec.LookPath("rg"); err == nil {
		return "rg", p
	}
	return "", ""
}

// skipSearchDir reports whether a directory name should be skipped during recursive search.
func skipSearchDir(name string) bool {
	switch name {
	case ".git", "node_modules", ".hg", ".svn":
		return true
	}
	return false
}

// matchGlob matches path (forward-slash normalized) against pattern supporting *, ? and **.
func matchGlob(pattern, rel string) bool {
	pattern = filepath.ToSlash(strings.TrimPrefix(pattern, "./"))
	rel = filepath.ToSlash(strings.TrimPrefix(rel, "./"))
	if !strings.Contains(pattern, "/") {
		ok, _ := filepath.Match(pattern, filepath.Base(rel))
		return ok
	}
	pParts := strings.Split(pattern, "/")
	rParts := strings.Split(rel, "/")
	return matchGlobParts(pParts, rParts)
}

func matchGlobParts(p, r []string) bool {
	for len(p) > 0 {
		if p[0] == "**" {
			for len(p) > 1 && p[1] == "**" {
				p = p[1:]
			}
			if len(p) == 1 {
				return true
			}
			for i := 0; i <= len(r); i++ {
				if matchGlobParts(p[1:], r[i:]) {
					return true
				}
			}
			return false
		}
		if len(r) == 0 {
			return false
		}
		ok, err := filepath.Match(p[0], r[0])
		if err != nil || !ok {
			return false
		}
		p, r = p[1:], r[1:]
	}
	return len(r) == 0
}

// capLines caps multiline output at maxLines lines with a truncation note.
func capLines(s string, maxLines int, unit string) string {
	lines := textLines(s)
	if len(lines) <= maxLines {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[:maxLines], "\n") + fmt.Sprintf("\n…[%d more %s truncated]", len(lines)-maxLines, unit)
}

// toolGrep searches file contents using bgrep (blood-lang.org), falling back to rg or Go regexp.
func toolGrep(ctx context.Context, a map[string]any) (string, error) {
	pattern := str(a, "pattern")
	root := str(a, "path")
	if root == "" {
		root = "."
	}
	glob := str(a, "glob")
	ignoreCase, _ := a["ignore_case"].(bool)

	if kind, bin := searchBinLook(); bin != "" {
		out, ok, err := runExternalGrep(ctx, kind, bin, pattern, root, glob, ignoreCase)
		if ok {
			return out, err
		}
	}
	return grepFallback(ctx, pattern, root, glob, ignoreCase)
}

func runExternalGrep(ctx context.Context, kind, bin, pattern, root, glob string, ignoreCase bool) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	args := []string{"-n", "--no-heading", "--color", "never"}
	if ignoreCase {
		args = append(args, "-i")
	}
	if glob != "" {
		args = append(args, "-g", glob)
	}
	args = append(args, "--", pattern, root)
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if ctx.Err() != nil {
			return "", true, ctx.Err()
		}
		if ee, ok := err.(*exec.ExitError); ok {
			if ee.ExitCode() == 1 && stderr.Len() == 0 {
				return "(no matches)", true, nil
			}
			// If bgrep rejected a flag (exit 2), fall back cleanly for glob/color flags.
			if kind == "bgrep" && ee.ExitCode() == 2 && (glob != "" || strings.Contains(stderr.String(), "unexpected") || strings.Contains(stderr.String(), "unrecognized")) {
				return "", false, nil
			}
			return "", true, fmt.Errorf("%s: %s", kind, strings.TrimSpace(stderr.String()))
		}
		return "", false, nil
	}
	res := strings.TrimSpace(stdout.String())
	if res == "" {
		return "(no matches)", true, nil
	}
	return capLines(res, 200, "matches"), true, nil
}

func grepFallback(ctx context.Context, pattern, root, glob string, ignoreCase bool) (string, error) {
	expr := pattern
	if ignoreCase {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return "", fmt.Errorf("invalid regex: %w", err)
	}
	const maxMatches = 200
	var matches []string
	truncated := false

	scanFile := func(path, display string) {
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer f.Close()
		var probe [512]byte
		n, _ := f.Read(probe[:])
		if bytes.IndexByte(probe[:n], 0) >= 0 {
			return // skip binary files
		}
		if _, err := f.Seek(0, 0); err != nil {
			return
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		lineNo := 0
		for sc.Scan() {
			if ctx.Err() != nil {
				return
			}
			lineNo++
			line := sc.Text()
			if re.MatchString(line) {
				if len(matches) >= maxMatches {
					truncated = true
					return
				}
				matches = append(matches, fmt.Sprintf("%s:%d:%s", display, lineNo, line))
			}
		}
	}

	fi, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		scanFile(root, root)
	} else {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || ctx.Err() != nil || truncated {
				return nil
			}
			if d.IsDir() {
				if p != root && skipSearchDir(d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				rel = p
			}
			if glob != "" && !matchGlob(glob, rel) {
				return nil
			}
			display := rel
			if root != "." {
				display = p
			}
			scanFile(p, filepath.ToSlash(display))
			return nil
		})
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if len(matches) == 0 {
		return "(no matches)", nil
	}
	out := strings.Join(matches, "\n")
	if truncated {
		out += "\n…[truncated at 200 matches]"
	}
	return out, nil
}

// toolGlob finds files matching a glob pattern using bgrep --files (when available) or Go walk.
func toolGlob(ctx context.Context, a map[string]any) (string, error) {
	pattern := str(a, "pattern")
	root := str(a, "path")
	if root == "" {
		root = "."
	}
	if kind, bin := searchBinLook(); bin != "" {
		out, ok, err := runExternalGlob(ctx, kind, bin, pattern, root)
		if ok {
			return out, err
		}
	}
	return globFallback(ctx, pattern, root)
}

func runExternalGlob(ctx context.Context, kind, bin, pattern, root string) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	args := []string{"--files"}
	if pattern != "" {
		args = append(args, "-g", pattern)
	}
	args = append(args, root)
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if ctx.Err() != nil {
			return "", true, ctx.Err()
		}
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 && stderr.Len() == 0 {
			return "(no files)", true, nil
		}
		return "", false, nil
	}
	lines := textLines(stdout.String())
	if len(lines) == 0 {
		return "(no files)", true, nil
	}
	sort.Strings(lines)
	return capLines(strings.Join(lines, "\n"), 500, "files"), true, nil
}

func globFallback(ctx context.Context, pattern, root string) (string, error) {
	if _, err := os.Stat(root); err != nil {
		return "", err
	}
	var paths []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if p != root && skipSearchDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			rel = p
		}
		if matchGlob(pattern, rel) {
			display := rel
			if root != "." {
				display = p
			}
			paths = append(paths, filepath.ToSlash(display))
		}
		return nil
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if len(paths) == 0 {
		return "(no files)", nil
	}
	sort.Strings(paths)
	return capLines(strings.Join(paths, "\n"), 500, "files"), nil
}
