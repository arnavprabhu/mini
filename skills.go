package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// skill represents one discovered Agent Skill from .mini/skills or .agents/skills.
type skill struct {
	name        string
	description string
	path        string // absolute path to SKILL.md or <name>.md
	source      string // display source label, e.g. ".mini", ".agents", "~/.mini", "~/.agents"
	project     bool   // true when loaded from a project directory
}

// Session trust and active skill state.
var (
	trustMu             sync.Mutex
	sessionTrustChecked bool
	sessionTrusted      bool
	activeSkills        []skill
)

// trustPath is the trusted folders store path (~/.config/mini/trusted.json).
func trustPath() string { return filepath.Join(homeDir(), ".config", "mini", "trusted.json") }

// canonicalDir resolves symlinks (when possible) and cleans dir.
func canonicalDir(dir string) string {
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err == nil {
		dir = abs
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return filepath.Clean(dir)
}

// trustRoot returns the project root directory to trust for cwd: its git root, or cwd itself.
func trustRoot(cwd string) string {
	cwd = canonicalDir(cwd)
	if cwd == "" {
		return ""
	}
	if root := gitRoot(cwd); root != "" {
		return canonicalDir(root)
	}
	return cwd
}

// trustReadAll reads the list of trusted directory paths from ~/.config/mini/trusted.json.
func trustReadAll() []string {
	b, err := os.ReadFile(trustPath())
	if err != nil {
		return nil
	}
	var dirs []string
	if json.Unmarshal(b, &dirs) != nil {
		return nil
	}
	return dirs
}

// trustWriteAll writes the trusted directory paths atomically with mode 0600.
func trustWriteAll(dirs []string) error {
	path := trustPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	sort.Strings(dirs)
	data, err := json.MarshalIndent(dirs, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	f, err := os.CreateTemp(dir, "trusted-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_ = f.Chmod(0o600)
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// isSubpath reports whether target is equal to or inside base.
func isSubpath(base, target string) bool {
	base = canonicalDir(base)
	target = canonicalDir(target)
	if base == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// isDirTrusted reports whether cwd (or its git root / an ancestor) is trusted.
func isDirTrusted(cwd string) bool {
	if os.Getenv("MINI_TRUST") == "1" {
		return true
	}
	root := trustRoot(cwd)
	if root == "" {
		return false
	}
	trustMu.Lock()
	dirs := trustReadAll()
	trustMu.Unlock()
	for _, d := range dirs {
		if isSubpath(d, root) {
			return true
		}
	}
	return false
}

// trustDir records cwd's trust root in ~/.config/mini/trusted.json.
func trustDir(cwd string) error {
	root := trustRoot(cwd)
	if root == "" {
		return nil
	}
	trustMu.Lock()
	defer trustMu.Unlock()
	dirs := trustReadAll()
	for _, d := range dirs {
		if canonicalDir(d) == root {
			return nil
		}
	}
	dirs = append(dirs, root)
	return trustWriteAll(dirs)
}

// isProjectTrusted reports whether project-level skills and instructions should be loaded for cwd.
func isProjectTrusted(cwd string) bool {
	if sessionTrustChecked {
		return sessionTrusted
	}
	return isDirTrusted(cwd)
}

// parseSkillFrontmatter parses optional YAML frontmatter (--- ... ---) from a skill file.
// It returns name, description, and the markdown body.
func parseSkillFrontmatter(raw string) (name, desc, body string) {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	body = s
	if strings.HasPrefix(s, "---\n") {
		if end := strings.Index(s[4:], "\n---"); end >= 0 {
			fm := s[4 : 4+end]
			rest := s[4+end+4:]
			if strings.HasPrefix(rest, "\n") {
				rest = rest[1:]
			}
			body = strings.TrimLeft(rest, "\n")
			for _, line := range strings.Split(fm, "\n") {
				k, v, ok := strings.Cut(line, ":")
				if !ok {
					continue
				}
				k = strings.ToLower(strings.TrimSpace(k))
				v = strings.TrimSpace(v)
				v = strings.Trim(v, `"'`)
				switch k {
				case "name":
					if v != "" {
						name = v
					}
				case "description":
					if v != "" {
						desc = v
					}
				}
			}
		}
	}
	if desc == "" {
		for _, line := range strings.Split(body, "\n") {
			t := strings.TrimSpace(line)
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			desc = cutWidth(t, 80)
			break
		}
	}
	return name, desc, body
}

// scanSkillDir loads skills from one directory (<dir>/<name>/SKILL.md or <dir>/<name>.md).
func scanSkillDir(dir, source string, project bool) []skill {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []skill
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		var path, defName string
		full := filepath.Join(dir, e.Name())
		fi, err := os.Stat(full) // follow symlinks to skill directories/files
		if err != nil {
			continue
		}
		if fi.IsDir() {
			defName = e.Name()
			for _, cand := range []string{"SKILL.md", "skill.md"} {
				p := filepath.Join(full, cand)
				if isFile(p) {
					path = p
					break
				}
			}
		} else if strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			defName = strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
			path = full
		}
		if path == "" {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		name, desc, _ := parseSkillFrontmatter(string(raw))
		if name == "" {
			name = defName
		}
		out = append(out, skill{
			name:        name,
			description: desc,
			path:        path,
			source:      source,
			project:     project,
		})
	}
	return out
}

// projectWalkDirs returns directories from gitRoot(cwd) down to cwd (or just cwd).
func projectWalkDirs(cwd string) []string {
	if cwd == "" {
		return nil
	}
	root := gitRoot(cwd)
	if root == "" {
		root = cwd
	}
	var dirs []string
	for d := cwd; ; d = filepath.Dir(d) {
		dirs = append(dirs, d)
		if d == root || d == filepath.Dir(d) {
			break
		}
	}
	for i, j := 0, len(dirs)-1; i < j; i, j = i+1, j-1 {
		dirs[i], dirs[j] = dirs[j], dirs[i]
	}
	return dirs
}

// discoverSkills finds skills from global (~/.agents/skills, ~/.mini/skills, ~/.config/mini/skills)
// and, when includeProject is true, project (.agents/skills, .mini/skills) directories.
// Closer project directories and .mini override .agents and global skills of the same name.
func discoverSkills(cwd string, includeProject bool) []skill {
	home := homeDir()
	byName := map[string]skill{}
	add := func(dir, source string, project bool) {
		for _, sk := range scanSkillDir(dir, source, project) {
			byName[sk.name] = sk
		}
	}
	// Global user skills (lowest precedence first).
	add(filepath.Join(home, ".agents", "skills"), "~/.agents", false)
	add(filepath.Join(home, ".mini", "skills"), "~/.mini", false)
	add(filepath.Join(home, ".config", "mini", "skills"), "~/.config/mini", false)

	// Project skills from git root down to cwd (.mini beats .agents at each level).
	if includeProject && cwd != "" {
		for _, d := range projectWalkDirs(cwd) {
			add(filepath.Join(d, ".agents", "skills"), ".agents", true)
			add(filepath.Join(d, ".mini", "skills"), ".mini", true)
		}
	}

	out := make([]skill, 0, len(byName))
	for _, sk := range byName {
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// projectOnlySkills returns skills present in project .mini/.agents directories for cwd.
func projectOnlySkills(cwd string) []skill {
	if cwd == "" {
		return nil
	}
	byName := map[string]skill{}
	for _, d := range projectWalkDirs(cwd) {
		for _, sk := range scanSkillDir(filepath.Join(d, ".agents", "skills"), ".agents", true) {
			byName[sk.name] = sk
		}
		for _, sk := range scanSkillDir(filepath.Join(d, ".mini", "skills"), ".mini", true) {
			byName[sk.name] = sk
		}
	}
	out := make([]skill, 0, len(byName))
	for _, sk := range byName {
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// skillIsActive reports whether a skill with name is currently active in the session.
func skillIsActive(name string) bool {
	for _, sk := range activeSkills {
		if sk.name == name {
			return true
		}
	}
	return false
}

// skillActivate adds or replaces sk in activeSkills and resets the cached system prompt.
func skillActivate(sk skill) {
	for i := range activeSkills {
		if activeSkills[i].name == sk.name {
			activeSkills[i] = sk
			resetSystemPrompt()
			return
		}
	}
	activeSkills = append(activeSkills, sk)
	resetSystemPrompt()
}

// skillDeactivate removes name from activeSkills; reports whether it was active.
func skillDeactivate(name string) bool {
	for i := range activeSkills {
		if activeSkills[i].name == name {
			activeSkills = append(activeSkills[:i], activeSkills[i+1:]...)
			resetSystemPrompt()
			return true
		}
	}
	return false
}

// skillClearActive removes all active skills from the session.
func skillClearActive() {
	if len(activeSkills) > 0 {
		activeSkills = nil
		resetSystemPrompt()
	}
}

// skillsPromptSection formats discovered and active skills for the system prompt.
func skillsPromptSection(cwd string) string {
	avail := discoverSkills(cwd, isProjectTrusted(cwd))
	if len(avail) == 0 && len(activeSkills) == 0 {
		return ""
	}
	var b strings.Builder
	if len(avail) > 0 {
		b.WriteString("Available skills (read the SKILL.md path when a task matches a skill):\n")
		for _, sk := range avail {
			if sk.description != "" {
				fmt.Fprintf(&b, "- %s (%s): %s\n", sk.name, sk.path, sk.description)
			} else {
				fmt.Fprintf(&b, "- %s (%s)\n", sk.name, sk.path)
			}
		}
	}
	for _, sk := range activeSkills {
		raw, err := os.ReadFile(sk.path)
		if err != nil {
			continue
		}
		_, _, body := parseSkillFrontmatter(string(raw))
		fmt.Fprintf(&b, "Active skill %s (from %s):\n%s\n", sk.name, sk.path, clip(strings.TrimSpace(body), 20000))
	}
	return b.String()
}
