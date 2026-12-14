package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// sessTestHome points HOME at a temp directory and chdirs into a new one,
// clearing the current session before and after the test.
func sessTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())
	sessNew()
	t.Cleanup(sessNew)
	return home
}

// sessTestJSON compares two histories by their JSON encoding, which ignores
// the difference between []map[string]any and []any after a reload.
func sessTestJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSessSaveLoad(t *testing.T) {
	sessTestHome(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	history := []map[string]any{
		{"role": "user", "content": "hello"},
		{"role": "assistant", "content": "hi", "tool_calls": []map[string]any{{
			"id": "c1", "type": "function",
			"function": map[string]any{"name": "bash", "arguments": `{"command":"ls"}`},
		}}},
		{"role": "tool", "tool_call_id": "c1", "content": "file.txt"},
	}
	saveSession(history)
	id := sessID()
	if id == "" {
		t.Fatal("saveSession did not start a current session")
	}
	if ok, _ := regexp.MatchString(`^\d{8}-\d{6}-[0-9a-f]{4}$`, id); !ok {
		t.Errorf("session id = %q, want YYYYMMDD-HHMMSS-4hex", id)
	}
	entries, err := os.ReadDir(sessDir())
	if err != nil || len(entries) != 1 || entries[0].Name() != id+".json" {
		t.Fatalf("session directory entries = %v, err %v, want only %s.json", entries, err, id)
	}
	if _, err := os.Stat(sessionPath()); !os.IsNotExist(err) {
		t.Errorf("new saves must not write the old session file: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(sessDir(), id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var file sessFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if file.ID != id || file.Name != "" || file.Cwd != cwd {
		t.Errorf("file header = %+v, want id %q, empty name, cwd %q", file, id, cwd)
	}
	if file.Created.IsZero() || file.Updated.IsZero() {
		t.Errorf("session times are zero: created %v, updated %v", file.Created, file.Updated)
	}
	if sessTestJSON(t, file.Messages) != sessTestJSON(t, history) {
		t.Errorf("stored messages = %s, want %s", sessTestJSON(t, file.Messages), sessTestJSON(t, history))
	}
	sessNew()
	got := loadSession()
	if sessTestJSON(t, got) != sessTestJSON(t, history) {
		t.Errorf("loaded = %s, want %s", sessTestJSON(t, got), sessTestJSON(t, history))
	}
	if sessID() != id {
		t.Errorf("current id after load = %q, want %q", sessID(), id)
	}
}

func TestSessListOrderAndFields(t *testing.T) {
	sessTestHome(t)
	h1 := []map[string]any{
		{"role": "user", "content": "first line\nsecond line"},
		{"role": "assistant", "content": "ok"},
	}
	saveSession(h1)
	id1 := sessID()
	sessSetName("alpha", h1)
	time.Sleep(2 * time.Millisecond)
	sessNew()
	h2 := []map[string]any{{"role": "user", "content": "second prompt"}}
	saveSession(h2)
	id2 := sessID()
	if id1 == id2 {
		t.Fatalf("two sessions got the same id %q", id1)
	}
	infos := sessList()
	if len(infos) != 2 {
		t.Fatalf("sessList has %d entries, want 2: %+v", len(infos), infos)
	}
	if infos[0].id != id2 || infos[0].name != "" || infos[0].messages != 1 || infos[0].first != "second prompt" {
		t.Errorf("newest info = %+v, want id %q, empty name, 1 message, first %q", infos[0], id2, "second prompt")
	}
	if infos[1].id != id1 || infos[1].name != "alpha" || infos[1].messages != 2 || infos[1].first != "first line second line" {
		t.Errorf("older info = %+v, want id %q, name alpha, 2 messages, first %q", infos[1], id1, "first line second line")
	}
	if infos[0].updated.IsZero() || infos[1].updated.IsZero() || !infos[0].updated.After(infos[1].updated) {
		t.Errorf("updated order wrong: %v then %v", infos[0].updated, infos[1].updated)
	}
}

func TestSessNewStartsSecondSession(t *testing.T) {
	sessTestHome(t)
	h1 := []map[string]any{{"role": "user", "content": "one"}}
	saveSession(h1)
	id1 := sessID()
	firstPath := filepath.Join(sessDir(), id1+".json")
	firstBytes, err := os.ReadFile(firstPath)
	if err != nil {
		t.Fatal(err)
	}
	sessNew()
	if got := sessID(); got != "" {
		t.Errorf("sessID after sessNew = %q, want empty", got)
	}
	h2 := []map[string]any{{"role": "user", "content": "two"}}
	saveSession(h2)
	id2 := sessID()
	if id2 == "" || id2 == id1 {
		t.Fatalf("second session id = %q, want a new id different from %q", id2, id1)
	}
	entries, err := os.ReadDir(sessDir())
	if err != nil || len(entries) != 2 {
		t.Fatalf("session directory entries = %v, err %v, want 2 files", entries, err)
	}
	if after, err := os.ReadFile(firstPath); err != nil || !bytes.Equal(after, firstBytes) {
		t.Errorf("first session changed after a new session: %v", err)
	}
}

func TestSessLoad(t *testing.T) {
	sessTestHome(t)
	h1 := []map[string]any{{"role": "user", "content": "first"}}
	saveSession(h1)
	id1 := sessID()
	sessSetName("one", h1)
	sessNew()
	h2 := []map[string]any{{"role": "user", "content": "second"}}
	saveSession(h2)
	id2 := sessID()
	if id2 == id1 {
		t.Fatal("sessions share an id")
	}
	got, err := sessLoad(id1)
	if err != nil {
		t.Fatalf("sessLoad(%q): %v", id1, err)
	}
	if sessTestJSON(t, got) != sessTestJSON(t, h1) {
		t.Errorf("loaded = %s, want %s", sessTestJSON(t, got), sessTestJSON(t, h1))
	}
	if sessID() != id1 || sessName() != "one" {
		t.Errorf("current = (%q, %q), want (%q, one)", sessID(), sessName(), id1)
	}
	if _, err := sessLoad("no-such-session"); err == nil {
		t.Error("loading an unknown id must return an error")
	} else if !strings.Contains(err.Error(), "no-such-session") {
		t.Errorf("error %q does not name the unknown id", err)
	}
	if sessID() != id1 {
		t.Errorf("a failed load changed the current session to %q", sessID())
	}
}

func TestSessLegacy(t *testing.T) {
	sessTestHome(t)
	legacy := sessionPath()
	history := []map[string]any{
		{"role": "user", "content": "old\nsession"},
		{"role": "assistant", "content": "old answer"},
	}
	raw, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, legacy, string(raw))
	oldTime := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(legacy, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	infos := sessList()
	if len(infos) != 1 {
		t.Fatalf("sessList with only a legacy file = %+v, want one entry", infos)
	}
	info := infos[0]
	if info.id != "legacy" || info.name != "" || info.messages != 2 || info.first != "old session" {
		t.Errorf("legacy info = %+v", info)
	}
	if info.updated.IsZero() {
		t.Error("legacy updated time is zero")
	}
	got := loadSession()
	if sessTestJSON(t, got) != sessTestJSON(t, history) {
		t.Errorf("loaded legacy = %s, want %s", sessTestJSON(t, got), sessTestJSON(t, history))
	}
	if sessID() != "legacy" {
		t.Errorf("current id after loading legacy = %q, want legacy", sessID())
	}
	if after, err := os.ReadFile(legacy); err != nil || !bytes.Equal(after, raw) {
		t.Errorf("loading changed the legacy file: %v", err)
	}
	// The legacy entry stays listed and loadable alongside new sessions.
	sessNew()
	newHistory := []map[string]any{{"role": "user", "content": "new session"}}
	saveSession(newHistory)
	newID := sessID()
	infos = sessList()
	if len(infos) != 2 || infos[0].id != newID || infos[1].id != "legacy" {
		t.Fatalf("sessList with legacy and new session = %+v, want new then legacy", infos)
	}
	got, err = sessLoad("legacy")
	if err != nil || sessTestJSON(t, got) != sessTestJSON(t, history) {
		t.Fatalf("sessLoad(legacy) with a new session = %s, %v", sessTestJSON(t, got), err)
	}
	// Saving the continued legacy session must still leave the old file alone.
	got = append(got, map[string]any{"role": "user", "content": "continued"})
	saveSession(got)
	if after, err := os.ReadFile(legacy); err != nil || !bytes.Equal(after, raw) {
		t.Errorf("saving after loading legacy changed the legacy file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sessDir(), "legacy.json")); err != nil {
		t.Errorf("continued legacy session was not saved in the new directory: %v", err)
	}
	if infos := sessList(); len(infos) != 2 || infos[0].id != "legacy" || infos[0].messages != 3 {
		t.Errorf("sessList after continuing legacy = %+v", infos)
	}
}

func TestSessSetName(t *testing.T) {
	sessTestHome(t)
	history := []map[string]any{{"role": "user", "content": "name me"}}
	sessSetName("fresh", nil)
	if sessID() == "" {
		t.Fatal("sessSetName on a fresh session did not start one")
	}
	if infos := sessList(); len(infos) != 0 {
		t.Fatalf("sessSetName with an empty history wrote sessions: %+v", infos)
	}
	saveSession(history)
	id := sessID()
	readFile := func() sessFile {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(sessDir(), id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var file sessFile
		if err := json.Unmarshal(raw, &file); err != nil {
			t.Fatal(err)
		}
		return file
	}
	if infos := sessList(); len(infos) != 1 || infos[0].name != "fresh" {
		t.Fatalf("sessList after the first save = %+v, want name fresh", infos)
	}
	before := readFile()
	sessSetName("my session", history)
	if got := sessName(); got != "my session" {
		t.Errorf("sessName = %q, want %q", got, "my session")
	}
	if got := sessID(); got != id {
		t.Errorf("sessSetName changed the id to %q", got)
	}
	after := readFile()
	if after.Name != "my session" || !after.Created.Equal(before.Created) || !after.Updated.After(before.Updated) {
		t.Errorf("file after rename = %+v, before = %+v", after, before)
	}
	if infos := sessList(); len(infos) != 1 || infos[0].name != "my session" {
		t.Errorf("sessList after rename = %+v", infos)
	}
	sessNew()
	loadSession()
	if sessName() != "my session" {
		t.Errorf("loaded name = %q, want %q", sessName(), "my session")
	}
}

func TestSessPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes are Unix-only")
	}
	sessTestHome(t)
	history := []map[string]any{{"role": "user", "content": "secret"}}
	saveSession(history)
	export, err := sessExport(history, "export.md")
	if err != nil {
		t.Fatal(err)
	}
	check := func(path string, want os.FileMode) {
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: mode %v, err %v, want %o", path, fi, err, want)
		}
	}
	check(filepath.Dir(sessDir()), 0700)
	check(sessDir(), 0700)
	check(filepath.Join(sessDir(), sessID()+".json"), 0600)
	check(export, 0600)
}

func TestSessClone(t *testing.T) {
	sessTestHome(t)
	history := []map[string]any{
		{"role": "user", "content": "clone me"},
		{"role": "assistant", "content": "copy"},
	}
	saveSession(history)
	id1 := sessID()
	sessSetName("work", history)
	oldPath := filepath.Join(sessDir(), id1+".json")
	oldBytes, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	sessClone(history)
	id2 := sessID()
	if id2 == "" || id2 == id1 {
		t.Fatalf("clone id = %q, want a new id different from %q", id2, id1)
	}
	if got := sessName(); got != "work (copy)" {
		t.Errorf("clone name = %q, want %q", got, "work (copy)")
	}
	if after, err := os.ReadFile(oldPath); err != nil || !bytes.Equal(after, oldBytes) {
		t.Errorf("clone changed the original session file: %v", err)
	}
	clonePath := filepath.Join(sessDir(), id2+".json")
	if _, err := os.Stat(clonePath); err != nil {
		t.Fatalf("clone file missing: %v", err)
	}
	infos := sessList()
	if len(infos) != 2 {
		t.Fatalf("sessList after clone = %+v, want 2 entries", infos)
	}
	if infos[0].id != id2 || infos[0].name != "work (copy)" || infos[0].messages != 2 || infos[0].first != "clone me" {
		t.Errorf("clone info = %+v", infos[0])
	}
	if infos[1].id != id1 || infos[1].name != "work" {
		t.Errorf("original info = %+v", infos[1])
	}
	if got := loadSession(); sessTestJSON(t, got) != sessTestJSON(t, history) {
		t.Errorf("loaded clone = %s, want %s", sessTestJSON(t, got), sessTestJSON(t, history))
	}
	// Cloning an unnamed session leaves the copy unnamed too.
	sessNew()
	plain := []map[string]any{{"role": "user", "content": "plain"}}
	saveSession(plain)
	id3 := sessID()
	sessClone(plain)
	if id4 := sessID(); id4 == "" || id4 == id3 || sessName() != "" {
		t.Errorf("clone of an unnamed session: id %q, old %q, name %q", id4, id3, sessName())
	}
}

func TestSessUserTurnsAndFork(t *testing.T) {
	sessTestHome(t)
	toolMsg := map[string]any{
		"role": "assistant", "content": "", "tool_calls": []map[string]any{{
			"id": "c1", "type": "function",
			"function": map[string]any{"name": "bash", "arguments": `{"command":"ls"}`},
		}},
	}
	history := []map[string]any{
		{"role": "user", "content": sessSummaryPrefix + "\nsummary of earlier work"},
		toolMsg,
		{"role": "tool", "tool_call_id": "c1", "content": "file1\nfile2"},
		{"role": "user", "content": "first\nquestion"},
		{"role": "user", "content": "I ran `ls`:\nfile1\nfile2\n"},
		{"role": "assistant", "content": "the answer"},
		{"role": "user", "content": "second"},
		{"role": "assistant", "content": ""},
		{"role": "user", "content": "I ran away"},
	}
	turns := sessUserTurns(history)
	wantTurns := []sessTurn{
		{index: 3, text: "first question"},
		{index: 6, text: "second"},
		{index: 8, text: "I ran away"},
	}
	if !slices.Equal(turns, wantTurns) {
		t.Errorf("sessUserTurns = %+v, want %+v", turns, wantTurns)
	}
	saveSession(history)
	oldID := sessID()
	oldPath := filepath.Join(sessDir(), oldID+".json")
	oldBytes, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range turns[:2] {
		sub := sessFork(history, turn.index)
		if len(sub) != turn.index {
			t.Errorf("fork at %d has %d messages, want %d", turn.index, len(sub), turn.index)
		}
		if got := sessID(); got == "" || got == oldID {
			t.Errorf("fork at %d did not start a new current session: id %q, old %q", turn.index, got, oldID)
		}
		if turn.index >= 3 && (len(sub) < 3 || sub[1]["role"] != "assistant" || sub[2]["role"] != "tool") {
			t.Errorf("fork at %d split or lost the tool call pair: %v", turn.index, sub)
		}
	}
	oldList := sessList()
	if len(oldList) != 3 {
		t.Errorf("sessList after two forks = %+v, want original and two forks", oldList)
	}
	if after, err := os.ReadFile(oldPath); err != nil || !bytes.Equal(after, oldBytes) {
		t.Errorf("fork changed the original session file: %v", err)
	}
	// A cut in the middle of a tool result batch moves before the assistant call.
	short := sessFork(history, 2)
	if len(short) != 1 || short[0]["role"] != "user" {
		t.Errorf("fork before a tool result = %v, want only the message before the tool call", short)
	}
}

func TestSessExport(t *testing.T) {
	sessTestHome(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	longResult := strings.Repeat("x", 3000)
	history := []map[string]any{
		{"role": "system", "content": "SECRET SYSTEM PROMPT"},
		{"role": "user", "content": "please list"},
		{"role": "assistant", "content": "", "tool_calls": []map[string]any{{
			"id": "call-1", "type": "function",
			"function": map[string]any{"name": "bash", "arguments": `{"command":"ls"}`},
		}}},
		{"role": "tool", "tool_call_id": "call-1", "content": longResult},
		{"role": "assistant", "content": "all done"},
	}
	saveSession(history)
	sessSetName("Demo Session", history)
	id := sessID()
	mdPath, err := sessExport(history, "export.md")
	if err != nil {
		t.Fatal(err)
	}
	if mdPath != "export.md" {
		t.Errorf("sessExport returned %q, want export.md", mdPath)
	}
	mdBytes, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatal(err)
	}
	md := string(mdBytes)
	for _, want := range []string{
		"# Demo Session",
		"- Working directory: " + cwd,
		"- Created: 20",
		"- Updated: 20",
		"## User",
		"please list",
		"## Assistant",
		"Tool call: bash",
		`{"command":"ls"}`,
		"## Tool: bash",
		"```text",
		"all done",
		"1000 characters cut",
		strings.Repeat("x", 2000),
	} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown export missing %q:\n%s", want, md)
		}
	}
	for _, unwanted := range []string{"SECRET SYSTEM PROMPT", strings.Repeat("x", 2001)} {
		if strings.Contains(md, unwanted) {
			t.Errorf("Markdown export must not contain %q", unwanted)
		}
	}
	jsonlPath, err := sessExport(history, "export.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	jsonlBytes, err := os.ReadFile(jsonlPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(jsonlBytes), "\n"), "\n")
	if len(lines) != len(history)+1 {
		t.Fatalf("JSONL export has %d lines, want %d", len(lines), len(history)+1)
	}
	var header map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &header); err != nil {
		t.Fatalf("JSONL header: %v", err)
	}
	if header["id"] != id || header["name"] != "Demo Session" || header["cwd"] != cwd {
		t.Errorf("JSONL header = %v", header)
	}
	for _, key := range []string{"created", "updated"} {
		text, _ := header[key].(string)
		if _, err := time.Parse(time.RFC3339, text); err != nil {
			t.Errorf("JSONL header %s = %q is not RFC 3339: %v", key, text, err)
		}
	}
	for i, m := range history {
		if lines[i+1] != sessTestJSON(t, m) {
			t.Errorf("JSONL message %d = %s, want %s", i, lines[i+1], sessTestJSON(t, m))
		}
	}
	// An empty path uses the session id.
	defaultPath, err := sessExport(history, "")
	if err != nil {
		t.Fatal(err)
	}
	wantDefault := "mini-session-" + id + ".md"
	if defaultPath != wantDefault {
		t.Errorf("default export path = %q, want %q", defaultPath, wantDefault)
	}
	if _, err := os.Stat(wantDefault); err != nil {
		t.Errorf("default export file missing: %v", err)
	}
	// Existing files must not be overwritten.
	before, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessExport(history, mdPath); err == nil {
		t.Error("sessExport overwrote an existing file")
	} else if !strings.Contains(err.Error(), mdPath) {
		t.Errorf("overwrite error %q does not name %q", err, mdPath)
	}
	if after, err := os.ReadFile(mdPath); err != nil || !bytes.Equal(after, before) {
		t.Errorf("existing export changed after refusal: %v", err)
	}
	writeFile(t, "keep.md", "keep")
	if _, err := sessExport(history, "keep.md"); err == nil || !strings.Contains(err.Error(), "keep.md") {
		t.Errorf("overwrite error for keep.md = %v", err)
	}
	if _, err := sessExport(history, ""); err == nil || !strings.Contains(err.Error(), wantDefault) {
		t.Errorf("overwrite error for default path = %v", err)
	}
}

func TestSessLastAnswer(t *testing.T) {
	history := []map[string]any{
		{"role": "user", "content": "question"},
		{"role": "assistant", "content": "first answer"},
		{"role": "assistant", "content": "", "tool_calls": []map[string]any{{
			"id": "c1", "type": "function",
			"function": map[string]any{"name": "bash", "arguments": "{}"},
		}}},
		{"role": "tool", "tool_call_id": "c1", "content": "result"},
		{"role": "assistant", "content": "second\nanswer"},
		{"role": "assistant", "content": ""},
		{"role": "assistant", "content": "   "},
	}
	if got := sessLastAnswer(history); got != "second\nanswer" {
		t.Errorf("sessLastAnswer = %q, want %q", got, "second\nanswer")
	}
	if got := sessLastAnswer(history[:4]); got != "first answer" {
		t.Errorf("sessLastAnswer = %q, want %q", got, "first answer")
	}
	if got := sessLastAnswer([]map[string]any{{"role": "user", "content": "hi"}}); got != "" {
		t.Errorf("sessLastAnswer without an answer = %q, want empty", got)
	}
}

func TestSessCopyCommands(t *testing.T) {
	cases := []struct {
		goos string
		want [][]string
	}{
		{"darwin", [][]string{{"pbcopy"}}},
		{"windows", [][]string{{"clip.exe"}}},
		{"linux", [][]string{
			{"wl-copy"},
			{"xclip", "-selection", "clipboard"},
			{"xsel", "--clipboard", "--input"},
		}},
	}
	for _, c := range cases {
		got := sessClipCommands(c.goos)
		if len(got) != len(c.want) {
			t.Errorf("%s: commands = %v, want %v", c.goos, got, c.want)
			continue
		}
		for i := range got {
			if !slices.Equal(got[i], c.want[i]) {
				t.Errorf("%s: command %d = %v, want %v", c.goos, i, got[i], c.want[i])
			}
		}
	}
	if err := sessCopy(""); err == nil {
		t.Error("sessCopy of empty text must return an error")
	}
}

func TestSessCompactWith(t *testing.T) {
	sessTestHome(t)
	oldStats := sessionStats
	defer func() { sessionStats = oldStats }()
	var req map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req = nil
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("request body: %v", err)
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"kept summary\"}}]}\n\n"+
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":40,\"completion_tokens\":5}}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := config{baseURL: srv.URL, model: "m", effort: "low", key: "k"}
	history := []map[string]any{
		{"role": "user", "content": "do the thing"},
		{"role": "assistant", "content": "done"},
	}
	sessionStats.last = 123
	const instructions = "keep the API changes and the open questions"
	if err := compactWith(context.Background(), &history, cfg, instructions); err != nil {
		t.Fatal(err)
	}
	msgs, _ := req["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("request has %d messages, want 4", len(msgs))
	}
	last, _ := msgs[3].(map[string]any)
	content, _ := last["content"].(string)
	if !strings.Contains(content, summaryPrompt) {
		t.Errorf("compaction request misses the summary prompt: %q", content)
	}
	if !strings.Contains(content, instructions) {
		t.Errorf("compaction request misses the instructions: %q", content)
	}
	if len(history) != 1 || history[0]["content"] != sessSummaryPrefix+"\nkept summary" {
		t.Errorf("history after compactWith = %v", history)
	}
	if sessionStats.last != 0 {
		t.Errorf("context size after compactWith = %d, want 0", sessionStats.last)
	}
	// An empty history makes no request, even with instructions.
	var empty []map[string]any
	if err := compactWith(context.Background(), &empty, config{}, "ignored"); err != nil {
		t.Errorf("empty history with instructions: %v", err)
	}
}

func TestSessEmptyHistory(t *testing.T) {
	sessTestHome(t)
	saveSession(nil)
	saveSession([]map[string]any{})
	if got := sessID(); got != "" {
		t.Errorf("empty save started a session %q", got)
	}
	if infos := sessList(); len(infos) != 0 {
		t.Errorf("sessList after empty saves = %+v, want none", infos)
	}
	if got := loadSession(); got != nil {
		t.Errorf("loadSession after empty saves = %v, want nil", got)
	}
	if _, err := os.Stat(sessDir()); !os.IsNotExist(err) {
		t.Errorf("empty saves created the session directory: %v", err)
	}
	history := []map[string]any{{"role": "user", "content": "keep me"}}
	saveSession(history)
	id := sessID()
	path := filepath.Join(sessDir(), id+".json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	saveSession(nil)
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) {
		t.Error("an empty save changed an existing session file")
	}
	if sessID() != id || len(sessList()) != 1 {
		t.Errorf("empty save after a session changed current state: id %q, list %+v", sessID(), sessList())
	}
}

func TestSessDirectoriesIsolated(t *testing.T) {
	sessTestHome(t)
	dirA, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	historyA := []map[string]any{{"role": "user", "content": "from A"}}
	saveSession(historyA)
	idA := sessID()
	dirB := t.TempDir()
	t.Chdir(dirB)
	if got := sessID(); got != "" {
		t.Errorf("current id in a different directory = %q, want empty", got)
	}
	if infos := sessList(); len(infos) != 0 {
		t.Errorf("directory B sees sessions of directory A: %+v", infos)
	}
	if got := loadSession(); len(got) != 0 {
		t.Errorf("loadSession in directory B loaded %v", got)
	}
	historyB := []map[string]any{{"role": "user", "content": "from B"}}
	saveSession(historyB)
	idB := sessID()
	if idB == "" || idB == idA {
		t.Fatalf("session id in B = %q, want a new id different from %q", idB, idA)
	}
	if infos := sessList(); len(infos) != 1 || infos[0].first != "from B" {
		t.Errorf("directory B sessions = %+v, want only B", infos)
	}
	if got := loadSession(); sessTestJSON(t, got) != sessTestJSON(t, historyB) {
		t.Errorf("directory B load = %s, want %s", sessTestJSON(t, got), sessTestJSON(t, historyB))
	}
	t.Chdir(dirA)
	if infos := sessList(); len(infos) != 1 || infos[0].id != idA || infos[0].first != "from A" {
		t.Errorf("directory A sessions = %+v, want only A", infos)
	}
	if got := loadSession(); sessTestJSON(t, got) != sessTestJSON(t, historyA) {
		t.Errorf("directory A load = %s, want %s", sessTestJSON(t, got), sessTestJSON(t, historyA))
	}
}
