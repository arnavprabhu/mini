package main

import (
	"os"
	"strings"
	"testing"
)

func TestSessionCommands(t *testing.T) {
	t.Run("new keeps old file", func(t *testing.T) {
		st, _, e := cmdTestState(t, config{session: "old"}, []map[string]any{{"role": "user", "content": "old message"}})
		saveSession(*st.history)
		oldID, oldPath := sessID(), cmdSessionPath()
		sessionStats = usage{prompt: 99, last: 88}
		systemPromptCache = "cached"
		cmdExec(st, "/clear")
		cmdTestWait(t, e.err, "new session")
		if len(*st.history) != 0 || sessionStats != (usage{}) || st.cfg.session == "old" || systemPromptCache != "" || sessID() != "" {
			t.Errorf("after /clear: history=%v stats=%+v session=%q prompt=%q id=%q", *st.history, sessionStats, st.cfg.session, systemPromptCache, sessID())
		}
		if _, err := os.Stat(oldPath); err != nil {
			t.Errorf("old session file gone: %v", err)
		}
		*st.history = append(*st.history, map[string]any{"role": "user", "content": "new message"})
		saveSession(*st.history)
		if sessID() == oldID {
			t.Error("new save reused the old session id")
		}
		if got := loadSession(); len(got) != 1 || got[0]["content"] != "new message" {
			t.Errorf("after old+new saves, newest history = %v", got)
		}
	})
	t.Run("name", func(t *testing.T) {
		st, _, e := cmdTestState(t, config{}, []map[string]any{{"role": "user", "content": "hi"}})
		cmdExec(st, "/name")
		cmdTestWait(t, e.err, "this session has no name; use /name <name>")
		cmdExec(st, "/name my session")
		cmdTestWait(t, e.err, "session name: my session")
		cmdExec(st, "/name")
		cmdTestWait(t, e.err, "my session")
		if sessName() != "my session" {
			t.Errorf("sessName = %q", sessName())
		}
	})
	t.Run("resume", func(t *testing.T) {
		st, keys, e := cmdTestState(t, config{}, nil)
		cmdExec(st, "/resume")
		cmdTestWait(t, e.err, "no saved sessions for this directory")
		sessSave := func(h []map[string]any) string {
			sessNew()
			saveSession(h)
			return sessID()
		}
		id1 := sessSave([]map[string]any{{"role": "user", "content": "first task"}, {"role": "assistant", "content": "done"}})
		id2 := sessSave([]map[string]any{
			{"role": "user", "content": "second task"},
			{"role": "assistant", "content": "ok"},
			{"role": "user", "content": "more"},
		})
		*st.history = []map[string]any{{"role": "user", "content": "current"}}
		sessionStats = usage{prompt: 5}
		cmdTestSend(keys, "\x1b[B\r")
		cmdExec(st, "/resume")
		cmdTestWait(t, e.err, "resumed 2 messages")
		if len(*st.history) != 2 || sessID() != id1 || sessionStats != (usage{}) || id2 == id1 {
			t.Errorf("resume: history=%v id=%q want %q stats=%+v", *st.history, sessID(), id1, sessionStats)
		}
		if !cmdTestContains(t, e.out, "first task") || !cmdTestContains(t, e.out, "2 messages") {
			t.Errorf("resume picker output = %q", e.out.String())
		}
	})
	t.Run("fork", func(t *testing.T) {
		full := "first line\nsecond line"
		st, keys, e := cmdTestState(t, config{}, []map[string]any{
			{"role": "user", "content": full},
			{"role": "assistant", "content": "a1"},
			{"role": "user", "content": "newer"},
			{"role": "assistant", "content": "a2"},
		})
		cmdTestSend(keys, "\x1b[B\r")
		out := cmdExec(st, "/fork")
		cmdTestWait(t, e.err, "forked; edit the message and press Enter to send it")
		if out.initial != full {
			t.Errorf("fork initial = %q, want %q", out.initial, full)
		}
		if len(*st.history) != 0 {
			t.Errorf("fork history = %v, want empty", *st.history)
		}
		if !cmdTestContains(t, e.out, "newer") || !cmdTestContains(t, e.out, "first line second line") {
			t.Errorf("fork picker = %q", e.out.String())
		}
		st2, _, e2 := cmdTestState(t, config{}, nil)
		cmdExec(st2, "/fork")
		cmdTestWait(t, e2.err, "no messages to fork")
	})
	t.Run("clone", func(t *testing.T) {
		st, _, e := cmdTestState(t, config{}, []map[string]any{{"role": "user", "content": "copy me"}})
		saveSession(*st.history)
		oldID, oldPath := sessID(), cmdSessionPath()
		cmdExec(st, "/clone")
		newID := sessID()
		cmdTestWait(t, e.err, "cloned to "+newID)
		if newID == "" || newID == oldID {
			t.Errorf("clone id = %q, old %q", newID, oldID)
		}
		if _, err := os.Stat(oldPath); err != nil {
			t.Errorf("old session gone: %v", err)
		}
		if _, err := os.Stat(cmdSessionPath()); err != nil {
			t.Errorf("clone file missing: %v", err)
		}
	})
}

func TestSessionReportUnsaved(t *testing.T) {
	st, _, e := cmdTestState(t, config{provider: "opencode", model: "m", effort: "high"}, nil)
	cmdExec(st, "/session")
	cmdTestWait(t, e.err, "session: not saved yet")
	if strings.Contains(e.err.String(), "session id:") || strings.Contains(e.err.String(), "session file:") {
		t.Errorf("unsaved session printed detail lines: %q", e.err.String())
	}
}
