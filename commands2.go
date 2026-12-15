package main

import (
	"fmt"
	"math/rand"
	"os"
	"time"
)

// cmdSessionPath returns the current session's file path, "" when there is none.
func cmdSessionPath() string {
	id := sessID()
	if id == "" {
		return ""
	}
	if id == "legacy" {
		if _, err := os.Stat(sessPathIn(sessDir(), id)); err != nil {
			return sessionPath()
		}
	}
	return sessPathIn(sessDir(), id)
}

// cmdAge formats how long ago t was, e.g. "5m ago" or "2d ago".
func cmdAge(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	d := time.Since(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// cmdNew starts a fresh session, keeping the old session file on disk.
func cmdNew(st *cmdState) {
	sessNew()
	*st.history = nil
	sessionStats = usage{}
	st.cfg.session = fmt.Sprintf("%016x", rand.Int63())
	skillClearActive()
	undoClear()
	resetSystemPrompt()
	fmt.Fprintln(os.Stderr, "new session")
}

// cmdResume shows the session picker and loads the chosen session into history.
func cmdResume(st *cmdState) {
	infos := sessList()
	if len(infos) == 0 {
		fmt.Fprintln(os.Stderr, "no saved sessions for this directory")
		return
	}
	items := make([]pickItem, len(infos))
	for i, info := range infos {
		label := info.name
		if label == "" {
			label = cutWidth(oneLine(info.first), 60)
		}
		if label == "" {
			label = info.id
		}
		word := "messages"
		if info.messages == 1 {
			word = "message"
		}
		items[i] = pickItem{label, fmt.Sprintf("%s · %d %s", cmdAge(info.updated), info.messages, word)}
	}
	idx, ok := pickOne(st.keys, os.Stdout, "resume a session", items, 0, termWidth())
	if !ok {
		return
	}
	h, err := sessLoad(infos[idx].id)
	if err != nil {
		cmdErr(err)
		return
	}
	*st.history = h
	sessionStats = usage{}
	fmt.Fprintf(os.Stderr, "resumed %d messages\n", len(h))
}

// cmdName sets the session name, or prints the current name.
func cmdName(st *cmdState, rest string) {
	if rest != "" {
		sessSetName(rest, *st.history)
		fmt.Fprintf(os.Stderr, "session name: %s\n", rest)
		return
	}
	if name := sessName(); name != "" {
		fmt.Fprintln(os.Stderr, name)
		return
	}
	fmt.Fprintln(os.Stderr, "this session has no name; use /name <name>")
}

// cmdFork forks before the chosen typed user message and returns its full text as initial.
func cmdFork(st *cmdState) {
	h := *st.history
	turns := sessUserTurns(h)
	if len(turns) == 0 {
		fmt.Fprintln(os.Stderr, "no messages to fork")
		return
	}
	items := make([]pickItem, len(turns))
	for i := range turns {
		items[i] = pickItem{turns[len(turns)-1-i].text, ""}
	}
	idx, ok := pickOne(st.keys, os.Stdout, "fork from a message", items, 0, termWidth())
	if !ok {
		return
	}
	turn := turns[len(turns)-1-idx]
	full := sessContent(h[turn.index])
	*st.history = sessFork(h, turn.index)
	st.initial = full
	fmt.Fprintln(os.Stderr, "forked; edit the message and press Enter to send it")
}

// cmdClone copies the history into a new session and prints its id.
func cmdClone(st *cmdState) {
	sessClone(*st.history)
	fmt.Fprintf(os.Stderr, "cloned to %s\n", sessID())
}
