package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

// sessInfo is the listing entry of one saved session.
type sessInfo struct {
	id, name string
	updated  time.Time
	messages int    // number of messages
	first    string // the first typed user message, as one line
}

// sessTurn is one typed user message and its index in the history.
type sessTurn struct {
	index int
	text  string
}

// sessFile is the on-disk format of one session.
type sessFile struct {
	ID       string           `json:"id"`
	Name     string           `json:"name"`
	Cwd      string           `json:"cwd"`
	Created  time.Time        `json:"created"`
	Updated  time.Time        `json:"updated"`
	Messages []map[string]any `json:"messages"`
}

// sessCurrent is the in-memory state of the current session.
type sessCurrent struct {
	id, name string
	created  time.Time
	updated  time.Time
	dir, cwd string
}

// sessActive is the current session; the zero value means there is none.
var sessActive sessCurrent

// sessClock keeps timestamps written by this process strictly increasing.
var sessClock time.Time

// sessNow returns the current time, after the previous timestamp given out.
func sessNow() time.Time {
	now := time.Now()
	if !now.After(sessClock) {
		now = sessClock.Add(time.Nanosecond)
	}
	sessClock = now
	return now
}

// sessCwd returns the working directory, or "" when it cannot be read.
func sessCwd() string {
	cwd, _ := os.Getwd()
	return cwd
}

// sessHash is the first 12 hex digits of sha256(cwd), naming this directory.
func sessHash() string {
	sum := sha256.Sum256([]byte(sessCwd()))
	return fmt.Sprintf("%x", sum)[:12]
}

// sessDir is the session directory of the working directory.
func sessDir() string {
	return filepath.Join(homeDir(), ".local", "share", "mini", "sessions", sessHash())
}

// sessionPath is the old single-file history location of this directory.
func sessionPath() string {
	return filepath.Join(homeDir(), ".local", "share", "mini", sessHash()+".json")
}

// sessPathIn is the path of one session file inside the session directory.
func sessPathIn(dir, id string) string {
	return filepath.Join(dir, id+".json")
}

// sessNewID makes a session id: local start time plus four random hex digits.
func sessNewID(now time.Time) string {
	b := make([]byte, 2)
	if _, err := rand.Read(b); err != nil {
		n := uint16(now.UnixNano())
		b[0], b[1] = byte(n>>8), byte(n)
	}
	return now.Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

// sessCheckDir clears the current session when the working directory changed.
func sessCheckDir(dir string) {
	if sessActive.id != "" && sessActive.dir != dir {
		sessActive = sessCurrent{}
	}
}

// sessStart makes a new current session with the given name.
func sessStart(dir, name string) {
	now := sessNow()
	id := sessNewID(now)
	for {
		if _, err := os.Stat(sessPathIn(dir, id)); os.IsNotExist(err) {
			break
		}
		id = sessNewID(sessNow())
	}
	sessActive = sessCurrent{
		id:      id,
		name:    name,
		created: now,
		updated: now,
		dir:     dir,
		cwd:     sessCwd(),
	}
}

// sessTimeText formats a session time; the zero time is empty text.
func sessTimeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339Nano)
}

// sessReadFile reads one session file, taking a missing id from its filename.
func sessReadFile(path, id string) (sessFile, error) {
	var file sessFile
	b, err := os.ReadFile(path)
	if err != nil {
		return file, err
	}
	err = json.Unmarshal(b, &file)
	if err == nil && file.ID == "" {
		file.ID = id
	}
	return file, err
}

// sessReadLegacy reads the old bare-array session file and its modification time.
func sessReadLegacy() ([]map[string]any, time.Time, error) {
	p := sessionPath()
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, time.Time{}, err
	}
	var history []map[string]any
	if err := json.Unmarshal(b, &history); err != nil {
		return nil, time.Time{}, err
	}
	mod := time.Time{}
	if fi, err := os.Stat(p); err == nil {
		mod = fi.ModTime()
	}
	return history, mod, nil
}

// sessInfoFor makes the listing entry of a session file.
func sessInfoFor(file sessFile, fallback time.Time) sessInfo {
	updated := file.Updated
	if updated.IsZero() {
		updated = fallback
	}
	first := ""
	if turns := sessUserTurns(file.Messages); len(turns) > 0 {
		first = turns[0].text
	}
	return sessInfo{id: file.ID, name: file.Name, updated: updated, messages: len(file.Messages), first: first}
}

// sessWrite writes the current session atomically through a temporary file.
func sessWrite(dir string, history []map[string]any) {
	if len(history) == 0 || sessActive.id == "" {
		return
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	now := sessNow()
	if !now.After(sessActive.updated) {
		now = sessActive.updated.Add(time.Nanosecond)
		sessClock = now
	}
	if sessActive.created.IsZero() {
		sessActive.created = now
	}
	if cwd := sessCwd(); cwd != "" {
		sessActive.cwd = cwd
	}
	file := sessFile{
		ID:       sessActive.id,
		Name:     sessActive.name,
		Cwd:      sessActive.cwd,
		Created:  sessActive.created,
		Updated:  now,
		Messages: history,
	}
	b, err := json.Marshal(file)
	if err != nil {
		return
	}
	f, err := os.CreateTemp(dir, sessActive.id+".tmp-*")
	if err != nil {
		return
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, sessPathIn(dir, sessActive.id)); err != nil {
		os.Remove(tmp)
		return
	}
	sessActive.updated = now
}

// saveSession writes the history to the current session, starting one if needed.
// An empty history is not written, so an existing session file stays as it is.
func saveSession(history []map[string]any) {
	if len(history) == 0 {
		return
	}
	dir := sessDir()
	sessCheckDir(dir)
	if sessActive.id == "" {
		sessStart(dir, "")
	}
	sessWrite(dir, history)
}

// loadSession loads the most recently updated session of this directory; nil when
// there is none. The loaded session becomes current.
func loadSession() []map[string]any {
	infos := sessList()
	if len(infos) == 0 {
		return nil
	}
	history, err := sessLoad(infos[0].id)
	if err != nil {
		return nil
	}
	return history
}

// sessNew forgets the current session; the next save starts a new one.
func sessNew() {
	sessActive = sessCurrent{}
}

// sessList lists this directory's sessions, newest update first. The old single
// file appears as "legacy" until a new-format legacy.json exists.
func sessList() []sessInfo {
	dir := sessDir()
	var infos []sessInfo
	legacyJSON := false
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			id := strings.TrimSuffix(entry.Name(), ".json")
			if id == "legacy" {
				legacyJSON = true
			}
			file, err := sessReadFile(filepath.Join(dir, entry.Name()), id)
			if err != nil {
				continue
			}
			var mod time.Time
			if fi, err := entry.Info(); err == nil {
				mod = fi.ModTime()
			}
			infos = append(infos, sessInfoFor(file, mod))
		}
	}
	if !legacyJSON {
		if history, mod, err := sessReadLegacy(); err == nil {
			info := sessInfo{id: "legacy", updated: mod, messages: len(history)}
			if turns := sessUserTurns(history); len(turns) > 0 {
				info.first = turns[0].text
			}
			infos = append(infos, info)
		}
	}
	sort.Slice(infos, func(i, j int) bool {
		if !infos[i].updated.Equal(infos[j].updated) {
			return infos[i].updated.After(infos[j].updated)
		}
		return infos[i].id > infos[j].id
	})
	return infos
}

// sessLoad loads one session by id and makes it current.
func sessLoad(id string) ([]map[string]any, error) {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return nil, fmt.Errorf("invalid session id %q", id)
	}
	dir := sessDir()
	if id == "legacy" {
		if _, err := os.Stat(sessPathIn(dir, id)); err != nil {
			history, mod, lerr := sessReadLegacy()
			if lerr != nil {
				return nil, fmt.Errorf("session %q: %w", id, lerr)
			}
			sessActive = sessCurrent{id: "legacy", created: mod, updated: mod, dir: dir, cwd: sessCwd()}
			return history, nil
		}
	}
	file, err := sessReadFile(sessPathIn(dir, id), id)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("session %q not found", id)
		}
		return nil, fmt.Errorf("session %q: %w", id, err)
	}
	created, updated := file.Created, file.Updated
	if created.IsZero() {
		created = updated
	}
	if updated.IsZero() {
		updated = created
	}
	cwd := file.Cwd
	if cwd == "" {
		cwd = sessCwd()
	}
	sessActive = sessCurrent{id: id, name: file.Name, created: created, updated: updated, dir: dir, cwd: cwd}
	return file.Messages, nil
}

// sessID returns the id of the current session, "" when there is none.
func sessID() string {
	sessCheckDir(sessDir())
	return sessActive.id
}

// sessName returns the name of the current session, "" when there is none.
func sessName() string {
	sessCheckDir(sessDir())
	return sessActive.name
}

// sessSetName sets the current session's name and saves the history.
func sessSetName(name string, history []map[string]any) {
	dir := sessDir()
	sessCheckDir(dir)
	if sessActive.id == "" {
		sessStart(dir, name)
	} else {
		sessActive.name = name
	}
	saveSession(history)
}

// sessClone saves the history as a new current session named after the old one.
func sessClone(history []map[string]any) {
	name := sessName()
	if name != "" {
		name += " (copy)"
	}
	dir := sessDir()
	sessNew()
	sessStart(dir, name)
	saveSession(history)
}

// sessSummaryPrefix starts the content of a compaction summary message.
const sessSummaryPrefix = "Summary of the conversation so far:"

// sessContent returns the string content of a message (or text parts of a multimodal message).
func sessContent(m map[string]any) string {
	if text, ok := m["content"].(string); ok {
		return text
	}
	if parts, ok := m["content"].([]any); ok {
		var out []string
		for _, p := range parts {
			if pm, ok := p.(map[string]any); ok && str(pm, "type") == "text" {
				if t := str(pm, "text"); t != "" {
					out = append(out, t)
				}
			}
		}
		return strings.Join(out, "\n")
	}
	return ""
}

// sessIsBangContent reports whether content was written by a ! shell command.
func sessIsBangContent(content string) bool {
	const prefix = "I ran `"
	return strings.HasPrefix(content, prefix) && strings.Contains(content[len(prefix):], "`:\n")
}

// sessIsTypedUser reports whether a message is a user message the user typed, not
// a compaction summary or the output of a ! command.
func sessIsTypedUser(m map[string]any) bool {
	if role, _ := m["role"].(string); role != "user" {
		return false
	}
	content := sessContent(m)
	if content == "" {
		return false
	}
	return !strings.HasPrefix(content, sessSummaryPrefix) && !sessIsBangContent(content)
}

// sessUserTurns returns every typed user message with its history index.
func sessUserTurns(history []map[string]any) []sessTurn {
	var turns []sessTurn
	for i, m := range history {
		if sessIsTypedUser(m) {
			turns = append(turns, sessTurn{index: i, text: oneLine(sessContent(m))})
		}
	}
	return turns
}

// sessFork starts a new current session with the messages before index and
// returns that shorter history. A cut inside a tool result batch moves before
// the assistant call, so calls and their results stay together.
func sessFork(history []map[string]any, index int) []map[string]any {
	cut := max(0, min(index, len(history)))
	for cut > 0 && cut < len(history) {
		if role, _ := history[cut]["role"].(string); role != "tool" {
			break
		}
		cut--
	}
	sub := append([]map[string]any(nil), history[:cut]...)
	dir := sessDir()
	sessNew()
	sessStart(dir, "")
	saveSession(sub)
	return sub
}

// sessToolCall is one assistant tool call in the stored message format.
type sessToolCall struct {
	id, name, arguments string
}

// sessToolCalls extracts an assistant message's tool calls from either in-memory
// or JSON-decoded history.
func sessToolCalls(m map[string]any) []sessToolCall {
	var items []any
	switch v := m["tool_calls"].(type) {
	case []map[string]any:
		for _, item := range v {
			items = append(items, item)
		}
	case []any:
		items = v
	}
	calls := make([]sessToolCall, 0, len(items))
	for _, item := range items {
		cm, _ := item.(map[string]any)
		fn, _ := cm["function"].(map[string]any)
		c := sessToolCall{}
		c.id, _ = cm["id"].(string)
		c.name, _ = fn["name"].(string)
		if args, ok := fn["arguments"].(string); ok {
			c.arguments = args
		} else if fn["arguments"] != nil {
			c.arguments = fmt.Sprint(fn["arguments"])
		}
		calls = append(calls, c)
	}
	return calls
}

// sessToolNames maps tool call ids in the history to their tool names.
func sessToolNames(history []map[string]any) map[string]string {
	names := map[string]string{}
	for _, m := range history {
		if role, _ := m["role"].(string); role != "assistant" {
			continue
		}
		for _, c := range sessToolCalls(m) {
			if c.id != "" && c.name != "" {
				names[c.id] = c.name
			}
		}
	}
	return names
}

// sessFence puts body in a Markdown fenced code block with the given language.
func sessFence(lang, body string) string {
	body = strings.TrimRight(body, "\n")
	fence := "```"
	for strings.Contains(body, fence) {
		fence += "`"
	}
	return fence + lang + "\n" + body + "\n" + fence
}

// sessHeader is the first line of a JSONL export.
type sessHeader struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Cwd     string `json:"cwd"`
	Created string `json:"created"`
	Updated string `json:"updated"`
}

// sessCurrentHeader returns the export header of the current session.
func sessCurrentHeader() sessHeader {
	sessCheckDir(sessDir())
	cwd := sessActive.cwd
	if cwd == "" {
		cwd = sessCwd()
	}
	return sessHeader{
		ID:      sessActive.id,
		Name:    sessActive.name,
		Cwd:     cwd,
		Created: sessTimeText(sessActive.created),
		Updated: sessTimeText(sessActive.updated),
	}
}

// sessExportMarkdown renders the history as Markdown, leaving out system messages.
func sessExportMarkdown(history []map[string]any) string {
	header := sessCurrentHeader()
	title := header.Name
	if title == "" {
		title = header.ID
	}
	if title == "" {
		title = "session"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n- Working directory: %s\n- Created: %s\n- Updated: %s\n",
		title, header.Cwd, header.Created, header.Updated)
	names := sessToolNames(history)
	for _, m := range history {
		switch role, _ := m["role"].(string); role {
		case "user":
			fmt.Fprintf(&b, "\n## User\n\n%s\n", sessContent(m))
		case "assistant":
			fmt.Fprintf(&b, "\n## Assistant\n\n")
			if text := sessContent(m); strings.TrimSpace(text) != "" {
				fmt.Fprintf(&b, "%s\n", text)
			}
			for _, c := range sessToolCalls(m) {
				name := c.name
				if name == "" {
					name = "tool"
				}
				fmt.Fprintf(&b, "\nTool call: %s\n\n%s\n", name, sessFence("json", c.arguments))
			}
		case "tool":
			id, _ := m["tool_call_id"].(string)
			name := names[id]
			if name == "" {
				name = id
			}
			if name == "" {
				name = "tool"
			}
			content := []rune(sessContent(m))
			cut := 0
			if len(content) > 2000 {
				cut = len(content) - 2000
				content = content[:2000]
			}
			fmt.Fprintf(&b, "\n## Tool: %s\n\n%s\n", name, sessFence("text", string(content)))
			if cut > 0 {
				fmt.Fprintf(&b, "\n…[%d characters cut]…\n", cut)
			}
		}
	}
	return b.String()
}

// sessExportJSONL renders a header line, then one JSON line per stored message.
func sessExportJSONL(history []map[string]any) []byte {
	var buf bytes.Buffer
	if b, err := json.Marshal(sessCurrentHeader()); err == nil {
		buf.Write(b)
		buf.WriteByte('\n')
	}
	for _, m := range history {
		if b, err := json.Marshal(m); err == nil {
			buf.Write(b)
			buf.WriteByte('\n')
		}
	}
	return buf.Bytes()
}

// sessExport writes the session to path; "" means mini-session-<id>.md in the
// working directory. It refuses to overwrite an existing file.
func sessExport(history []map[string]any, path string) (string, error) {
	if path == "" {
		path = "mini-session-" + sessID() + ".md"
	}
	var data []byte
	if strings.EqualFold(filepath.Ext(path), ".jsonl") {
		data = sessExportJSONL(history)
	} else {
		data = []byte(sessExportMarkdown(history))
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("%s already exists", path)
		}
		return "", err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		os.Remove(path)
		return "", fmt.Errorf("%s: %w", path, werr)
	}
	if cerr != nil {
		os.Remove(path)
		return "", fmt.Errorf("%s: %w", path, cerr)
	}
	return path, nil
}

// sessLastAnswer returns the text of the last assistant message that has text.
func sessLastAnswer(history []map[string]any) string {
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i]
		if role, _ := m["role"].(string); role != "assistant" {
			continue
		}
		if text := sessContent(m); strings.TrimSpace(text) != "" {
			return text
		}
	}
	return ""
}

// sessClipCommands returns the clipboard programs to try, in order, for a GOOS.
func sessClipCommands(goos string) [][]string {
	switch goos {
	case "darwin":
		return [][]string{{"pbcopy"}}
	case "windows":
		return [][]string{{"clip.exe"}}
	default:
		return [][]string{
			{"wl-copy"},
			{"xclip", "-selection", "clipboard"},
			{"xsel", "--clipboard", "--input"},
		}
	}
}

// sessUTF16LE encodes text as UTF-16 little endian with a byte order mark.
func sessUTF16LE(text string) []byte {
	out := make([]byte, 0, 2+2*len(text))
	out = append(out, 0xFF, 0xFE)
	for _, u := range utf16.Encode([]rune(text)) {
		out = append(out, byte(u), byte(u>>8))
	}
	return out
}

// sessOSC52 is the terminal escape sequence that sets the system clipboard.
func sessOSC52(text string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
}

// sessCopy puts text on the system clipboard, falling back to OSC 52. It returns
// nil after the OSC 52 fallback even though it cannot know whether the terminal
// accepted it.
func sessCopy(text string) error {
	if text == "" {
		return errors.New("nothing to copy")
	}
	goos := runtime.GOOS
	input := []byte(text)
	if goos == "windows" {
		input = sessUTF16LE(text)
	}
	for _, argv := range sessClipCommands(goos) {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdin = bytes.NewReader(input)
		if cmd.Run() == nil {
			return nil
		}
	}
	fmt.Fprint(os.Stderr, sessOSC52(text))
	return nil
}
