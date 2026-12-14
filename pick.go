package main

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// slashMenu is the list of slash commands (label "/model", note "Select a model") that readLine
// offers while the line is a slash command being typed. nil means no menu.
var slashMenu []pickItem

// slashArgs returns the possible arguments of a slash command, for Tab completion after
// "/model " and the like. nil means no argument completion.
var slashArgs func(command string) []string

// pickItem is one entry of a list the user picks from: the label on the left
// and a dim note after it.
type pickItem struct{ label, note string }

// pickRows is how many matching items pickOne shows at once.
const pickRows = 10

// pickCols is the display width of s in terminal columns.
func pickCols(s string) int {
	col := 0
	for _, r := range s {
		col += edWidth(r)
	}
	return col
}

// pickMatch returns the indexes of the items that match filter. The filter is
// split at spaces into terms; an item matches when every term is a
// case-insensitive substring of its label or its note. Items whose label
// matches every term come first, then items that needed the note, each in
// their original order. An empty filter matches every item.
func pickMatch(items []pickItem, filter string) []int {
	terms := strings.Fields(strings.ToLower(filter))
	labelMatches := make([]int, 0, len(items))
	noteMatches := make([]int, 0, len(items))
	for i, it := range items {
		label := strings.ToLower(it.label)
		note := strings.ToLower(it.note)
		ok, labelOK := true, true
		for _, t := range terms {
			if !strings.Contains(label, t) {
				labelOK = false
				if !strings.Contains(note, t) {
					ok = false
					break
				}
			}
		}
		if !ok {
			continue
		}
		if labelOK {
			labelMatches = append(labelMatches, i)
		} else {
			noteMatches = append(noteMatches, i)
		}
	}
	return append(labelMatches, noteMatches...)
}

// pickScroll returns the first visible row so that sel stays inside a window
// of rows lines over total matches, clamped to the list.
func pickScroll(top, sel, total, rows int) int {
	if rows < 1 {
		rows = 1
	}
	if sel < 0 {
		sel = 0
	}
	maxTop := total - rows
	if maxTop < 0 {
		maxTop = 0
	}
	if sel < top {
		top = sel
	}
	if sel >= top+rows {
		top = sel - rows + 1
	}
	if top > maxTop {
		top = maxTop
	}
	if top < 0 {
		top = 0
	}
	return top
}

// pickRow draws one picker row: the marker and label, then the note in dim
// text, cut to width columns.
func pickRow(label, note string, selected bool, width int) string {
	prefix := "  "
	if selected {
		prefix = "› "
	}
	head := prefix + label
	if note == "" || pickCols(head) >= width {
		return cutCols(head, width)
	}
	room := width - pickCols(head) - 1 // one space before the note
	if room < 1 {
		return head
	}
	return head + " " + dim(cutCols(note, room))
}

// pickState is what one picker frame shows: the filter text, its matching
// item indexes, the selected match, and the index of the first visible row.
type pickState struct {
	filter  string
	matches []int
	sel     int
	top     int
}

// pickFrame returns the lines of one picker frame, cut to width columns:
// the dim title, the filter prompt, the visible rows and the dim footer.
func pickFrame(title string, items []pickItem, st pickState, width int) []string {
	lines := []string{
		dim(cutCols(title, width)),
		cutCols("› "+st.filter, width),
	}
	top := st.top
	if top < 0 {
		top = 0
	}
	end := top + pickRows
	if end > len(st.matches) {
		end = len(st.matches)
	}
	for i := top; i < end; i++ {
		idx := st.matches[i]
		if idx < 0 || idx >= len(items) {
			continue
		}
		lines = append(lines, pickRow(items[idx].label, items[idx].note, i == st.sel, width))
	}
	pos := 0
	if len(st.matches) > 0 && st.sel >= 0 && st.sel < len(st.matches) {
		pos = st.sel + 1
	}
	foot := fmt.Sprintf("%d/%d · ↑↓ move · enter select · esc cancel", pos, len(st.matches))
	lines = append(lines, dim(cutCols(foot, width)))
	return lines
}

// pickFilterRunes turns pasted text into filter characters: line breaks and
// tabs become spaces, other control characters are dropped.
func pickFilterRunes(text string) []rune {
	text = pasteText([]byte(text))
	var out []rune
	for _, r := range text {
		switch {
		case r == '\n' || r == '\t':
			out = append(out, ' ')
		case r < 0x20 || r == 0x7f:
			// drop other control characters
		default:
			out = append(out, r)
		}
	}
	return out
}

// pickRune reads a UTF-8 rune whose first byte b was already taken from keys.
func pickRune(keys <-chan byte, b byte) rune {
	seq := []byte{b}
	for !utf8.FullRune(seq) {
		c, ok := nextByte(keys)
		if !ok {
			break
		}
		seq = append(seq, c)
	}
	r, _ := utf8.DecodeRune(seq)
	return r
}

// pickCSI reads the rest of an escape sequence after ESC [ up to its final
// byte and returns the bytes after "[". An incomplete sequence ends the read.
func pickCSI(keys <-chan byte) string {
	var seq []byte
	for {
		c, ok := nextByte(keys)
		if !ok {
			return string(seq)
		}
		seq = append(seq, c)
		if c >= 0x40 && c <= 0x7e {
			return string(seq)
		}
	}
}

// pickPaste reads a bracketed paste up to its end marker and returns its text
// with line ends normalized. ok is false when keys closes mid-paste.
func pickPaste(keys <-chan byte) (string, bool) {
	var paste []byte
	for {
		c, ok := <-keys
		if !ok {
			return "", false
		}
		paste = append(paste, c)
		if bytes.HasSuffix(paste, []byte("\x1b[201~")) {
			text := strings.TrimSuffix(string(paste), "\x1b[201~")
			return pasteText([]byte(text)), true
		}
	}
}

// pickOne shows a list the user filters by typing and moves through with the
// arrow keys. It returns the index in items of the chosen one, or false when
// the user cancelled.
func pickOne(keys <-chan byte, out io.Writer, title string, items []pickItem, current, width int) (int, bool) {
	var filter []rune
	st := pickState{matches: pickMatch(items, "")}
	if current >= 0 && current < len(items) {
		st.sel = current
	}
	rows := 0
	paint := func(first bool) {
		st.top = pickScroll(st.top, st.sel, len(st.matches), pickRows)
		lines := pickFrame(title, items, st, width)
		var b strings.Builder
		if first {
			b.WriteString("\r\n")
		} else {
			if rows > 1 {
				fmt.Fprintf(&b, "\x1b[%dA", rows-1)
			}
			b.WriteString("\r\x1b[J")
		}
		b.WriteString(strings.Join(lines, "\r\n"))
		out.Write([]byte(b.String()))
		rows = len(lines)
	}
	erase := func() {
		if rows == 0 {
			return
		}
		var b strings.Builder
		if rows > 1 {
			fmt.Fprintf(&b, "\x1b[%dA", rows-1)
		}
		b.WriteString("\r\x1b[J\x1b[1A\r")
		out.Write([]byte(b.String()))
		rows = 0
	}
	paint(true)
	for {
		b, ok := <-keys
		if !ok {
			erase()
			return 0, false // stdin closed
		}
		changed := false
		switch {
		case b == '\r' || b == '\n':
			if len(st.matches) > 0 {
				idx := st.matches[st.sel]
				erase()
				return idx, true
			}
		case b == 0x7f || b == 0x08: // Backspace: remove one character
			if len(filter) > 0 {
				filter = filter[:edPrev(filter, len(filter))]
				changed = true
			}
		case b == 0x15: // Ctrl-U: clear the filter
			if len(filter) > 0 {
				filter = filter[:0]
				changed = true
			}
		case b == 0x03 || b == 0x04: // Ctrl-C, Ctrl-D: cancel
			erase()
			return 0, false
		case b == 0x10: // Ctrl-P: up
			if st.sel > 0 {
				st.sel--
			}
		case b == 0x0e: // Ctrl-N: down
			if st.sel < len(st.matches)-1 {
				st.sel++
			}
		case b == 0x1b:
			b2, ok := nextByte(keys)
			if !ok {
				erase()
				return 0, false // lone Esc: cancel
			}
			if b2 != '[' {
				break
			}
			switch pickCSI(keys) {
			case "A": // Up
				if st.sel > 0 {
					st.sel--
				}
			case "B": // Down
				if st.sel < len(st.matches)-1 {
					st.sel++
				}
			case "5~": // PageUp
				st.sel -= pickRows
				if st.sel < 0 {
					st.sel = 0
				}
			case "6~": // PageDown
				st.sel += pickRows
				if st.sel >= len(st.matches) {
					st.sel = len(st.matches) - 1
				}
				if st.sel < 0 {
					st.sel = 0
				}
			case "200~": // bracketed paste adds to the filter
				text, ok := pickPaste(keys)
				if !ok {
					erase()
					return 0, false
				}
				filter = append(filter, pickFilterRunes(text)...)
				changed = true
			}
		default:
			if b < 0x20 {
				continue // other control bytes: ignore
			}
			filter = append(filter, pickRune(keys, b))
			changed = true
		}
		if changed {
			st.filter = string(filter)
			st.matches = pickMatch(items, st.filter)
			st.sel, st.top = 0, 0
		}
		paint(false)
	}
}

// pickSecretMax is how many bullets readSecret shows at once, so a long key
// never wraps onto a second terminal row.
const pickSecretMax = 16

// readSecret reads one line without showing it. false when the user cancelled.
func readSecret(keys <-chan byte, out io.Writer, prompt string) (string, bool) {
	fmt.Fprint(out, prompt)
	var buf []rune
	shown := 0
	finish := func(ok bool) (string, bool) {
		fmt.Fprint(out, "\n")
		if !ok {
			return "", false
		}
		return strings.TrimSpace(string(buf)), true
	}
	wantBullets := func() int {
		if len(buf) > pickSecretMax {
			return pickSecretMax
		}
		return len(buf)
	}
	add := func(rs []rune) {
		buf = append(buf, rs...)
		want := wantBullets()
		if want > shown {
			fmt.Fprint(out, strings.Repeat("•", want-shown))
			shown = want
		}
	}
	for {
		b, ok := <-keys
		if !ok {
			return finish(false) // stdin closed
		}
		switch {
		case b == '\r' || b == '\n': // Enter: done
			return finish(true)
		case b == 0x7f || b == 0x08: // Backspace
			if len(buf) > 0 {
				buf = buf[:edPrev(buf, len(buf))]
				want := wantBullets()
				for shown > want {
					fmt.Fprint(out, "\b \b")
					shown--
				}
			}
		case b == 0x15: // Ctrl-U: clear
			buf = buf[:0]
			shown = 0
			fmt.Fprint(out, "\r"+prompt+"\x1b[K")
		case b == 0x03 || b == 0x04: // Ctrl-C, Ctrl-D: cancel
			return finish(false)
		case b == 0x1b:
			b2, ok := nextByte(keys)
			if !ok {
				return finish(false) // lone Esc: cancel
			}
			if b2 != '[' {
				continue // Alt+key: ignore
			}
			switch pickCSI(keys) {
			case "200~": // bracketed paste
				text, ok := pickPaste(keys)
				if !ok {
					return finish(false)
				}
				if i := strings.IndexByte(text, '\n'); i >= 0 {
					add([]rune(text[:i]))
					return finish(true) // a newline in the paste ends the input
				}
				add([]rune(text))
			}
		default:
			if b < 0x20 {
				continue // other control bytes: ignore
			}
			add([]rune{pickRune(keys, b)})
		}
	}
}

// edMenuRows is the most rows of the slash command menu readLine shows.
const edMenuRows = 8

// edSlashWord reports whether buf is a single word that starts with slash.
func edSlashWord(buf []rune) bool {
	if len(buf) == 0 || buf[0] != '/' {
		return false
	}
	for _, r := range buf {
		if r == '\n' || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// edMenuFilter returns the commands whose label starts with text.
func edMenuFilter(menu []pickItem, text string) []pickItem {
	var out []pickItem
	for _, it := range menu {
		if strings.HasPrefix(it.label, text) {
			out = append(out, it)
		}
	}
	return out
}

// edHasCommand reports whether label is one of the menu's command names.
func edHasCommand(menu []pickItem, label string) bool {
	for _, it := range menu {
		if it.label == label {
			return true
		}
	}
	return false
}

// edMenuDraw writes the slash menu rows below the input's last row and moves
// the cursor back to curRow/curCol. It returns the number of rows drawn.
func edMenuDraw(b *strings.Builder, cands []pickItem, sel, top, width, curRow, curCol, endRow int) int {
	if top < 0 {
		top = 0
	}
	end := top + edMenuRows
	if end > len(cands) {
		end = len(cands)
	}
	var lines []string
	for i := top; i < end; i++ {
		lines = append(lines, pickRow(cands[i].label, cands[i].note, i == sel, width))
	}
	if len(lines) > 0 {
		b.WriteString("\r\n")
		b.WriteString(strings.Join(lines, "\r\n"))
	}
	if d := endRow + len(lines) - curRow; d > 0 {
		fmt.Fprintf(b, "\x1b[%dA", d)
	}
	b.WriteString("\r")
	if curCol > 0 {
		fmt.Fprintf(b, "\x1b[%dC", curCol)
	}
	return len(lines)
}

// edMenuClear erases the menu rows drawn below the input and puts the cursor
// back at curRow/curCol.
func edMenuClear(out io.Writer, rows, curRow, curCol, endRow int) {
	if rows == 0 {
		return
	}
	d := endRow + 1 - curRow
	var b strings.Builder
	if d > 0 {
		fmt.Fprintf(&b, "\x1b[%dB", d)
	}
	b.WriteString("\r\x1b[J")
	if d > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", d)
	}
	b.WriteString("\r")
	if curCol > 0 {
		fmt.Fprintf(&b, "\x1b[%dC", curCol)
	}
	out.Write([]byte(b.String()))
}

// edSlashArg finds a slash command at the start of the cursor's line followed
// by a space and a partial argument word around pos. It returns the command
// and the bounds of the argument word.
func edSlashArg(buf []rune, pos int) (cmd string, start, end int, ok bool) {
	line := edLineStart(buf, pos)
	start, end = edWordBounds(buf, pos)
	prefix := string(buf[line:start])
	if !strings.HasPrefix(prefix, "/") || !strings.HasSuffix(prefix, " ") {
		return "", 0, 0, false
	}
	cmd = strings.TrimRight(prefix, " ")
	if cmd == "/" || strings.ContainsAny(cmd, " \t\n") {
		return "", 0, 0, false
	}
	return cmd, start, end, true
}

// edArgCands returns the argument candidates that match prefix: those with a
// case-insensitive prefix first, or else those that contain it.
func edArgCands(args []string, prefix string) []string {
	needle := strings.ToLower(prefix)
	var pref, sub []string
	for _, a := range args {
		low := strings.ToLower(a)
		if strings.HasPrefix(low, needle) {
			pref = append(pref, a)
		} else if strings.Contains(low, needle) {
			sub = append(sub, a)
		}
	}
	if len(pref) > 0 {
		return pref
	}
	return sub
}

// edArgLCP is the longest common prefix of cands, ignoring case, in the
// casing of the first candidate.
func edArgLCP(cands []string) string {
	if len(cands) == 0 {
		return ""
	}
	first := []rune(cands[0])
	n := len(first)
	for _, s := range cands[1:] {
		r := []rune(s)
		if len(r) < n {
			n = len(r)
		}
		i := 0
		for i < n && unicode.ToLower(first[i]) == unicode.ToLower(r[i]) {
			i++
		}
		n = i
		if n == 0 {
			return ""
		}
	}
	return string(first[:n])
}
