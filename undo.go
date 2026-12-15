package main

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// undoSnap holds the pre-turn state of one file modified by write or edit.
type undoSnap struct {
	path    string
	existed bool
	data    []byte
	mode    os.FileMode
}

// undoTurn holds the pre-turn snapshots of all files modified during one agent turn.
type undoTurn struct {
	files map[string]undoSnap
	order []string
}

const undoMaxTurns = 50

var (
	undoMu    sync.Mutex
	undoCur   *undoTurn
	undoStack []undoTurn
)

// undoBeginTurn starts recording file snapshots for a new turn.
func undoBeginTurn() {
	undoMu.Lock()
	defer undoMu.Unlock()
	undoCur = &undoTurn{files: map[string]undoSnap{}}
}

// undoRecord snapshots path before it is modified, if a turn is active and path was not yet recorded.
func undoRecord(path string) {
	undoMu.Lock()
	defer undoMu.Unlock()
	if undoCur == nil {
		return
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	if _, ok := undoCur.files[abs]; ok {
		return
	}
	snap := undoSnap{path: abs}
	if fi, err := os.Stat(abs); err == nil && !fi.IsDir() {
		if data, rerr := os.ReadFile(abs); rerr == nil {
			snap.existed = true
			snap.data = data
			snap.mode = fi.Mode().Perm()
		}
	}
	undoCur.files[abs] = snap
	undoCur.order = append(undoCur.order, abs)
}

// undoCommitTurn pushes the current turn onto undoStack if any files were modified.
func undoCommitTurn() {
	undoMu.Lock()
	defer undoMu.Unlock()
	if undoCur != nil && len(undoCur.files) > 0 {
		undoStack = append(undoStack, *undoCur)
		if len(undoStack) > undoMaxTurns {
			undoStack = undoStack[len(undoStack)-undoMaxTurns:]
		}
	}
	undoCur = nil
}

// undoPop reverts the most recent turn's file edits and returns restored and removed paths.
func undoPop() (restored, removed []string, err error) {
	undoMu.Lock()
	if len(undoStack) == 0 {
		undoMu.Unlock()
		return nil, nil, errors.New("nothing to undo")
	}
	turn := undoStack[len(undoStack)-1]
	undoStack = undoStack[:len(undoStack)-1]
	undoMu.Unlock()

	for i := len(turn.order) - 1; i >= 0; i-- {
		snap := turn.files[turn.order[i]]
		if snap.existed {
			mode := snap.mode
			if mode == 0 {
				mode = 0o644
			}
			if mkErr := os.MkdirAll(filepath.Dir(snap.path), 0o755); mkErr != nil {
				err = mkErr
				continue
			}
			if wErr := os.WriteFile(snap.path, snap.data, mode); wErr != nil {
				err = wErr
				continue
			}
			restored = append(restored, snap.path)
		} else {
			if rErr := os.Remove(snap.path); rErr != nil && !os.IsNotExist(rErr) {
				err = rErr
				continue
			}
			removed = append(removed, snap.path)
		}
	}
	return restored, removed, err
}

// undoClear discards all recorded undo turns.
func undoClear() {
	undoMu.Lock()
	defer undoMu.Unlock()
	undoCur = nil
	undoStack = nil
}
