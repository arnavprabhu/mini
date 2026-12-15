package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// edWidth is the number of columns r takes: 0 for combining marks, joiners
// and variation selectors, 2 for East Asian wide characters and emoji,
// 1 otherwise.
func edWidth(r rune) int {
	switch {
	case unicode.Is(unicode.Mn, r), unicode.Is(unicode.Me, r), r == 0x200D, r >= 0xFE00 && r <= 0xFE0F:
		return 0
	case unicode.Is(unicode.Han, r), unicode.Is(unicode.Hangul, r),
		unicode.Is(unicode.Hiragana, r), unicode.Is(unicode.Katakana, r):
		return 2
	case r >= 0xFF00 && r <= 0xFF60, r >= 0xFFE0 && r <= 0xFFE6:
		return 2
	case r >= 0x1F300 && r <= 0x1FAFF:
		return 2
	}
	return 1
}

// edPrev is the position one step left of pos: over any zero-width runes and
// then one more rune. A zero-width rune at the very start of the buffer has
// nothing before it, so it is a rune of its own.
func edPrev(buf []rune, pos int) int {
	if pos > len(buf) {
		pos = len(buf)
	}
	for pos > 0 && edWidth(buf[pos-1]) == 0 {
		pos--
	}
	if pos > 0 {
		pos--
	}
	return pos
}

// edNext is the position one step right of pos: over one rune and then any
// zero-width runes that follow it.
func edNext(buf []rune, pos int) int {
	if pos < 0 {
		pos = 0
	}
	if pos < len(buf) {
		pos++
	}
	for pos < len(buf) && edWidth(buf[pos]) == 0 {
		pos++
	}
	return pos
}

// edSnap moves pos forward past zero-width runes that would sit directly
// after the cursor, so they stay with the rune before them. At the start of
// the buffer a zero-width rune is a rune of its own and pos 0 is kept.
func edSnap(buf []rune, pos int) int {
	for pos > 0 && pos < len(buf) && edWidth(buf[pos]) == 0 {
		pos++
	}
	return pos
}

// layout computes the cursor and end row/col of prompt (2 columns) + buf.
// rw gives the width of a rune in columns; a wide rune that does not fit in
// the last column wraps whole, and a rune reaching the last column wraps.
func layout(buf []rune, pos, width int, rw func(rune) int) (curRow, curCol, endRow, endCol int) {
	row, col := 0, 2 // the prompt counts as 2 columns
	for i, r := range buf {
		if i == pos {
			curRow, curCol = row, col
		}
		if r == '\n' {
			row++
			col = 0
			continue
		}
		w := rw(r)
		if w > 0 && col+w > width {
			row++
			col = 0
		}
		col += w
		if col >= width {
			row++
			col = 0
		}
	}
	endRow, endCol = row, col
	if pos == len(buf) {
		curRow, curCol = endRow, endCol
	}
	return
}

// nextByte waits up to 50 ms for the next byte from keys.
func nextByte(keys <-chan byte) (byte, bool) {
	select {
	case b, ok := <-keys:
		if !ok {
			return 0, false // channel closed
		}
		return b, true
	case <-time.After(50 * time.Millisecond):
		return 0, false
	}
}

// histMax is how many submitted lines the history file keeps.
const histMax = 1000

// histPath is the input history file.
func histPath() string {
	return filepath.Join(homeDir(), ".local", "share", "mini", "history")
}

// histEscape stores one entry on one line: backslash as \\ and newline as \n.
func histEscape(line string) string {
	var b strings.Builder
	for _, r := range line {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// histUnescape reverses histEscape.
func histUnescape(line string) string {
	var b strings.Builder
	for i := 0; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) {
			switch line[i+1] {
			case 'n':
				b.WriteByte('\n')
				i++
				continue
			case '\\':
				b.WriteByte('\\')
				i++
				continue
			}
		}
		b.WriteByte(line[i])
	}
	return b.String()
}

// histLoad reads the input history, oldest entry first.
func histLoad() []string {
	data, err := os.ReadFile(histPath())
	if err != nil {
		return nil
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		lines = append(lines, histUnescape(line))
	}
	if len(lines) > histMax {
		lines = lines[len(lines)-histMax:]
	}
	return lines
}

// histAppend adds one submitted line, keeping the last histMax entries.
// Consecutive duplicates are stored once. Errors are ignored: the history
// is a convenience, not something that may stop the session.
func histAppend(line string) {
	lines := histLoad()
	if n := len(lines); n > 0 && lines[n-1] == line {
		return
	}
	lines = append(lines, line)
	if len(lines) > histMax {
		lines = lines[len(lines)-histMax:]
	}
	path := histPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(histEscape(l))
		b.WriteByte('\n')
	}
	os.WriteFile(path, []byte(b.String()), 0o644)
}

// edLineStart is the index of the first rune of the line containing pos.
func edLineStart(buf []rune, pos int) int {
	for pos > 0 && buf[pos-1] != '\n' {
		pos--
	}
	return pos
}

// edLineEnd is the index just past the last rune of the line containing pos.
func edLineEnd(buf []rune, pos int) int {
	for pos < len(buf) && buf[pos] != '\n' {
		pos++
	}
	return pos
}

// edCol is the display column of pos from the start of its line.
func edCol(buf []rune, pos int) int {
	col := 0
	for _, r := range buf[edLineStart(buf, pos):pos] {
		col += edWidth(r)
	}
	return col
}

// edPosAt is the closest index on the line starting at start to column col,
// never past it and never inside a wide rune.
func edPosAt(buf []rune, start, col int) int {
	end := edLineEnd(buf, start)
	c, i := 0, start
	for i < end {
		w := edWidth(buf[i])
		if c+w > col {
			break
		}
		c += w
		i++
	}
	return i
}

// edMoveUp moves pos one line up, keeping the column where possible.
// moved is false on the first line.
func edMoveUp(buf []rune, pos int) (int, bool) {
	start := edLineStart(buf, pos)
	if start == 0 {
		return pos, false
	}
	return edSnap(buf, edPosAt(buf, edLineStart(buf, start-1), edCol(buf, pos))), true
}

// edMoveDown moves pos one line down, keeping the column where possible.
// moved is false on the last line.
func edMoveDown(buf []rune, pos int) (int, bool) {
	end := edLineEnd(buf, pos)
	if end == len(buf) {
		return pos, false
	}
	return edSnap(buf, edPosAt(buf, end+1, edCol(buf, pos))), true
}

// edWordRune reports whether r is part of a word.
func edWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// edWordLeft moves to the start of the word before pos.
func edWordLeft(buf []rune, pos int) int {
	i := pos
	for i > 0 && !edWordRune(buf[i-1]) {
		i--
	}
	for i > 0 && edWordRune(buf[i-1]) {
		i--
	}
	return edSnap(buf, i)
}

// edWordRight moves to the end of the word after pos.
func edWordRight(buf []rune, pos int) int {
	i := pos
	for i < len(buf) && !edWordRune(buf[i]) {
		i++
	}
	for i < len(buf) && edWordRune(buf[i]) {
		i++
	}
	return edSnap(buf, i)
}

// edKillLine deletes from pos to the end of its line. At the end of a line
// it also deletes the newline, joining the next line.
func edKillLine(buf []rune, pos int) []rune {
	end := edLineEnd(buf, pos)
	if pos == end && end < len(buf) {
		end++
	}
	out := make([]rune, 0, len(buf)-(end-pos))
	out = append(out, buf[:pos]...)
	return append(out, buf[end:]...)
}

// edListDir lists the entries of dir, directories with a trailing slash.
func edListDir(dir string) []string {
	if dir == "" {
		dir = "."
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() {
			name += "/"
		}
		names = append(names, name)
	}
	return names
}

// edWordBounds is the start and end of the run of non-space runes around pos.
func edWordBounds(buf []rune, pos int) (start, end int) {
	start, end = pos, pos
	for start > 0 && !unicode.IsSpace(buf[start-1]) {
		start--
	}
	for end < len(buf) && !unicode.IsSpace(buf[end]) {
		end++
	}
	return start, end
}

// edLCP is the longest common prefix of the strings, rune by rune.
func edLCP(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	prefix := []rune(ss[0])
	for _, s := range ss[1:] {
		r := []rune(s)
		n := len(prefix)
		if len(r) < n {
			n = len(r)
		}
		i := 0
		for i < n && prefix[i] == r[i] {
			i++
		}
		prefix = prefix[:i]
		if len(prefix) == 0 {
			return ""
		}
	}
	return string(prefix)
}

// edComplete completes the word at pos: arguments of a slash command when
// slashArgs knows the command, a slash command when the word starts a line
// with /, a file path otherwise. listDir lists a directory, with a trailing
// slash on directories. It returns the new buffer and cursor, and the
// candidates to show when several exist and nothing more could be added.
func edComplete(buf []rune, pos int, listDir func(string) []string) ([]rune, int, []string) {
	if slashArgs != nil {
		if cmd, ws, we, ok := edSlashArg(buf, pos); ok {
			if args := slashArgs(cmd); args != nil {
				prefix := string(buf[ws:pos])
				cands := edArgCands(args, prefix)
				if len(cands) == 0 {
					return buf, pos, nil
				}
				if len(cands) == 1 {
					repl := []rune(cands[0])
					out := make([]rune, 0, len(buf)-(we-ws)+len(repl))
					out = append(out, buf[:ws]...)
					out = append(out, repl...)
					out = append(out, buf[we:]...)
					return out, ws + len(repl), nil
				}
				repl := []rune(edArgLCP(cands))
				if len(repl) > len([]rune(prefix)) {
					out := make([]rune, 0, len(buf)-(we-ws)+len(repl))
					out = append(out, buf[:ws]...)
					out = append(out, repl...)
					out = append(out, buf[we:]...)
					return out, ws + len(repl), cands
				}
				return buf, pos, cands
			}
		}
	}
	start, end := edWordBounds(buf, pos)
	prefix := string(buf[start:pos])
	var cands []string
	if edLineStart(buf, pos) == start && strings.HasPrefix(prefix, "/") {
		for _, name := range slashNames {
			if strings.HasPrefix(name, prefix) {
				cands = append(cands, name)
			}
		}
	} else if strings.HasPrefix(prefix, "@") {
		raw := prefix[1:]
		dir, base := filepath.Split(raw)
		for _, name := range listDir(dir) {
			if strings.HasPrefix(name, base) {
				cands = append(cands, "@"+dir+name)
			}
		}
	} else {
		dir, base := filepath.Split(prefix)
		for _, name := range listDir(dir) {
			if strings.HasPrefix(name, base) {
				cands = append(cands, dir+name)
			}
		}
	}
	if len(cands) == 0 {
		return buf, pos, nil
	}
	lcp := edLCP(cands)
	if lcp == prefix {
		if len(cands) > 1 {
			return buf, pos, cands
		}
		return buf, pos, nil
	}
	repl := []rune(lcp)
	out := make([]rune, 0, len(buf)-(end-start)+len(repl))
	out = append(out, buf[:start]...)
	out = append(out, repl...)
	out = append(out, buf[end:]...)
	return out, start + len(repl), nil
}

// readLine is the interactive line editor. It returns the submitted line;
// ok is false when the user quit (Ctrl-D or Ctrl-C on an empty line).
// initial is text already in the buffer when editing starts, cursor at its end.
func readLine(keys <-chan byte, out io.Writer, prompt, initial string, history []string, width int) (string, bool) {
	buf := []rune(initial)
	pos := len(buf)
	hidx := len(history)
	prevRow := 0
	menuClosed := false
	fromHist := false
	menuText := ""
	var menuCands []pickItem
	menuSel, menuTop, menuRows := 0, 0, 0
	menuActive := func() bool {
		return slashMenu != nil && !menuClosed && !fromHist && edSlashWord(buf)
	}
	redraw := func() {
		if len(buf) == 0 {
			menuClosed = false // an empty line starts over after Esc
		}
		var b strings.Builder
		if prevRow > 0 {
			fmt.Fprintf(&b, "\x1b[%dA", prevRow)
		}
		b.WriteString("\r\x1b[J\x1b[1m" + prompt + "\x1b[0m" + string(buf))
		curRow, curCol, endRow, endCol := layout(buf, pos, width, edWidth)
		if endCol == 0 && len(buf) > 0 && buf[len(buf)-1] != '\n' {
			b.WriteString("\n") // force the pending wrap
		}
		if menuActive() {
			text := string(buf)
			if text != menuText {
				menuText = text
				menuSel, menuTop = 0, 0
			}
			menuCands = edMenuFilter(slashMenu, text)
			if menuSel >= len(menuCands) {
				menuSel = len(menuCands) - 1
			}
			if menuSel < 0 {
				menuSel = 0
			}
			menuTop = pickScroll(menuTop, menuSel, len(menuCands), edMenuRows)
			menuRows = edMenuDraw(&b, menuCands, menuSel, menuTop, width, curRow, curCol, endRow)
		} else {
			if endRow > curRow {
				fmt.Fprintf(&b, "\x1b[%dA", endRow-curRow)
			}
			b.WriteString("\r")
			if curCol > 0 {
				fmt.Fprintf(&b, "\x1b[%dC", curCol)
			}
			menuCands = nil
			menuText = ""
			menuRows = 0
		}
		out.Write([]byte(b.String()))
		prevRow = curRow
	}
	clearMenu := func() {
		if menuRows == 0 {
			return
		}
		curRow, curCol, endRow, _ := layout(buf, pos, width, edWidth)
		edMenuClear(out, menuRows, curRow, curCol, endRow)
		menuRows = 0
	}
	redraw()
	for {
		b, ok := <-keys
		if !ok {
			clearMenu()
			return "", false // stdin closed
		}
		switch {
		case b == '\r' || b == '\n':
			line := string(buf)
			if menuActive() && len(menuCands) > 0 && !edHasCommand(slashMenu, line) {
				line = menuCands[menuSel].label
				clearMenu()
				buf = []rune(line)
				pos = len(buf)
				menuClosed = true
				redraw()
			}
			clearMenu()
			curRow, _, endRow, endCol := layout(buf, pos, width, edWidth)
			if endRow > curRow {
				fmt.Fprintf(out, "\x1b[%dB", endRow-curRow)
			}
			fmt.Fprint(out, "\r")
			if endCol > 0 {
				fmt.Fprintf(out, "\x1b[%dC", endCol)
			}
			fmt.Fprint(out, "\n")
			return line, true
		case b == 0x7f || b == 0x08:
			if pos > 0 {
				from := edPrev(buf, pos)
				buf = append(buf[:from], buf[pos:]...)
				pos = from
				fromHist = false
			}
		case b == 0x15 || (b == 0x03 && len(buf) > 0): // Ctrl-U, or Ctrl-C on a non-empty line
			buf, pos = buf[:0], 0
			fromHist = false
		case b == 0x03 || (b == 0x04 && len(buf) == 0): // Ctrl-C or Ctrl-D on an empty line: quit
			clearMenu()
			return "", false
		case b == 0x17: // Ctrl-W: delete the word before the cursor
			i := pos
			for i > 0 && buf[i-1] == ' ' {
				i--
			}
			for i > 0 && buf[i-1] != ' ' {
				i--
			}
			if i != pos {
				buf = append(buf[:i], buf[pos:]...)
				pos = i
				fromHist = false
			}
		case b == '\t': // Tab: complete the word under the cursor
			if menuActive() && len(menuCands) > 0 {
				buf = []rune(menuCands[menuSel].label + " ")
				pos = len(buf)
			} else {
				var cands []string
				buf, pos, cands = edComplete(buf, pos, edListDir)
				if len(cands) > 0 {
					// List the candidates above the prompt line.
					var l strings.Builder
					if prevRow > 0 {
						fmt.Fprintf(&l, "\x1b[%dA", prevRow)
					}
					l.WriteString("\r\x1b[J")
					for _, c := range cands {
						l.WriteString("\x1b[2m" + c + "\x1b[0m\n")
					}
					out.Write([]byte(l.String()))
					prevRow = 0
				}
			}
			fromHist = false
		case b == 0x0b: // Ctrl-K: delete to the end of the line
			nb := edKillLine(buf, pos)
			if len(nb) != len(buf) {
				buf = nb
				fromHist = false
			}
		case b == 0x0c: // Ctrl-L: clear the screen, then redraw the prompt
			fmt.Fprint(out, "\x1b[H\x1b[2J")
			prevRow = 0
		case b == 0x01: // Ctrl-A: cursor to the start of the line
			pos = 0
		case b == 0x05: // Ctrl-E: cursor to the end of the line
			pos = len(buf)
		case b == 0x1b:
			b2, ok := nextByte(keys)
			if !ok {
				if !menuActive() {
					continue // lone Esc: ignore
				}
				menuClosed = true // lone Esc closes the menu for this line
				break
			}
			switch b2 {
			case '\r', '\n': // Alt+Enter: insert a newline
				buf = append(buf[:pos], append([]rune{'\n'}, buf[pos:]...)...)
				pos++
				fromHist = false
			case 'b': // Alt-B: word left
				pos = edWordLeft(buf, pos)
			case 'f': // Alt-F: word right
				pos = edWordRight(buf, pos)
			case '[':
				var seq []byte
				for {
					c, ok := nextByte(keys)
					if !ok {
						break
					}
					seq = append(seq, c)
					if c >= 0x40 && c <= 0x7e {
						break
					}
				}
				switch string(seq) {
				case "D":
					pos = edPrev(buf, pos)
				case "C":
					pos = edNext(buf, pos)
				case "1;5D", "1;3D": // Ctrl-Left, Option-Left
					pos = edWordLeft(buf, pos)
				case "1;5C", "1;3C": // Ctrl-Right, Option-Right
					pos = edWordRight(buf, pos)
				case "A": // up: menu selection, the previous line, then the history from the first line
					if menuActive() {
						if menuSel > 0 {
							menuSel--
						}
						menuTop = pickScroll(menuTop, menuSel, len(menuCands), edMenuRows)
					} else if p, moved := edMoveUp(buf, pos); moved {
						pos = p
					} else if hidx > 0 {
						hidx--
						buf = []rune(history[hidx])
						pos = len(buf)
						fromHist = true
					}
				case "B": // down: menu selection, the next line, then the history from the last line
					if menuActive() {
						if menuSel < len(menuCands)-1 {
							menuSel++
						}
						menuTop = pickScroll(menuTop, menuSel, len(menuCands), edMenuRows)
					} else if p, moved := edMoveDown(buf, pos); moved {
						pos = p
					} else if hidx < len(history) {
						hidx++
						if hidx == len(history) {
							buf = buf[:0]
						} else {
							buf = []rune(history[hidx])
						}
						pos = len(buf)
						fromHist = true
					}
				case "H":
					pos = 0
				case "F":
					pos = len(buf)
				case "3~": // delete the rune under the cursor, with the zero-width runes after it
					if pos < len(buf) {
						to := edNext(buf, pos)
						buf = append(buf[:pos], buf[to:]...)
						fromHist = false
					}
				case "200~": // bracketed paste: blocking reads, no timeout
					var paste []byte
					for {
						c, ok := <-keys
						if !ok {
							clearMenu()
							return "", false // stdin closed mid-paste
						}
						paste = append(paste, c)
						if bytes.HasSuffix(paste, []byte("\x1b[201~")) {
							break
						}
					}
					text := strings.TrimSuffix(string(paste), "\x1b[201~")
					text = strings.ReplaceAll(text, "\r\n", "\n")
					text = strings.ReplaceAll(text, "\r", "\n")
					if pr := []rune(text); len(pr) > 0 {
						buf = append(buf[:pos], append(pr, buf[pos:]...)...)
						pos += len(pr)
						fromHist = false
					}
				}
			}
		default:
			if b < 0x20 {
				continue // other control bytes: ignore
			}
			seq := []byte{b} // part of a UTF-8 rune: collect until complete
			for !utf8.FullRune(seq) {
				c, ok := nextByte(keys)
				if !ok {
					break
				}
				seq = append(seq, c)
			}
			r, _ := utf8.DecodeRune(seq)
			buf = append(buf[:pos], append([]rune{r}, buf[pos:]...)...)
			pos++
			fromHist = false
		}
		redraw()
	}
}
