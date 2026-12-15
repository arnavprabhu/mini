package main

import (
	"strings"
	"unicode/utf8"
)

// Markdown states of mdRender.
const (
	mdStart      = iota // outside a fence, at the start of a line
	mdLine              // outside a fence, in a line
	mdHeading           // in a heading line
	mdFenceOpen         // a fence line, printed dim
	mdFenceStart        // inside a fence, at the start of a line
	mdFenceBody         // inside a fence, in a content line
	mdFenceClose        // the closing fence line
	mdTable             // buffering consecutive | lines of a Markdown table
)

// mdRender is a streaming Markdown renderer for answer text on a terminal.
// With width 0 it does no wrapping; otherwise it wraps at word boundaries.
type mdRender struct {
	buf       string
	state     int
	indented  bool // the current line started with indentation
	bold      bool
	italic    bool
	strike    bool
	code      bool
	prevWord  bool // previous emitted byte was ASCII alphanumeric (for _ word boundaries)
	fenceChar byte // '`' or '~'
	fenceCyan bool // the cyan style of fence content is open

	width      int      // terminal width; 0 means no wrapping
	base       string   // optional base ANSI style kept across resets (e.g. dim for reasoning)
	baseOpen   bool     // whether base style is currently open on output
	col        int      // display column of the current output line
	lineIndent string   // leading whitespace of the current input line
	cont       string   // continuation indent of the current input line (may contain ANSI)
	contW      int      // visible display width of cont
	hold       string   // the current word, with its escape sequences
	holdW      int      // display width of hold
	spaces     string   // spaces held before the next word
	lineWords  int      // words written on the current output line
	minWords   int      // words needed on the line before a wrap is allowed
	noWrap     bool     // the current line is never wrapped (a table)
	tableLines []string // buffered lines while in mdTable
	tableNL    bool     // whether the last buffered table line ended with '\n'
}

// md renders the answer text while it streams, when stdout is a terminal.
var md mdRender

// mdReason renders streamed thinking/reasoning text in dim Markdown when stderr is a terminal.
var mdReason mdRender

// feed adds a chunk and returns the text that can be printed now.
func (m *mdRender) feed(chunk string) string {
	m.buf += chunk
	return m.run(false)
}

// flush ends the answer: it returns what is still held back and resets all styles.
func (m *mdRender) flush() string {
	var b strings.Builder
	b.WriteString(m.run(true))
	if m.width > 0 {
		m.endWord(&b)
		b.WriteString(m.spaces)
	}
	if m.bold || m.italic || m.strike || m.code || m.fenceCyan || m.baseOpen {
		b.WriteString("\x1b[0m")
	}
	*m = mdRender{}
	return b.String()
}

// textWidth is the display width of plain text.
func textWidth(s string) int {
	n := 0
	for _, r := range s {
		n += edWidth(r)
	}
	return n
}

// isWordByte reports whether b is an ASCII letter or digit.
func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// raw writes an escape sequence now, or holds it with the current word so the
// order of text and styles stays the same.
func (m *mdRender) raw(b *strings.Builder, s string) {
	if m.width > 0 && !m.noWrap && (m.hold != "" || m.spaces != "") {
		m.hold += s
		return
	}
	b.WriteString(s)
}

// text takes one visible rune: spaces wait for the next word, and a word is
// held until it ends so a wrap can be decided before it is written.
func (m *mdRender) text(b *strings.Builder, s string, r rune) {
	m.prevWord = len(s) == 1 && isWordByte(s[0])
	if m.width <= 0 || m.noWrap {
		b.WriteString(s)
		return
	}
	if r == ' ' || r == '\t' {
		m.endWord(b)
		m.spaces += s
		return
	}
	m.hold += s
	m.holdW += edWidth(r)
}

// writePlain feeds plain text string s through m.text rune by rune.
func (m *mdRender) writePlain(b *strings.Builder, s string) {
	for _, r := range s {
		m.text(b, string(r), r)
	}
}

// endWord writes the held word, first wrapping to a new line when it does not fit.
func (m *mdRender) endWord(b *strings.Builder) {
	if m.hold == "" {
		return
	}
	w := textWidth(m.spaces)
	if m.lineWords >= m.minWords && m.col+w+m.holdW > m.width {
		m.spaces, w = "", 0
		b.WriteByte('\n')
		b.WriteString(m.cont)
		m.col = m.contW
		m.lineWords = 0
		m.minWords = 1 // a continuation line has no marker to keep together
	}
	b.WriteString(m.spaces)
	b.WriteString(m.hold)
	m.col += w + m.holdW
	m.spaces = ""
	m.hold, m.holdW = "", 0
	m.lineWords++
}

// lineEnd ends an input line: it writes the held word and spaces, closes the
// inline styles and writes the newline.
func (m *mdRender) lineEnd(b *strings.Builder) {
	if m.width > 0 {
		m.endWord(b)
		b.WriteString(m.spaces)
		m.spaces = ""
	}
	if m.bold || m.italic || m.strike || m.code {
		b.WriteString("\x1b[0m")
		if m.base != "" {
			b.WriteString(m.base)
			m.baseOpen = true
		}
		m.bold, m.italic, m.strike, m.code = false, false, false, false
	}
	b.WriteByte('\n')
	m.col, m.lineWords = 0, 0
	m.lineIndent, m.cont, m.contW = "", "", 0
	m.indented, m.noWrap, m.prevWord = false, false, false
}

// textRune takes one rune from the buffer as text. It reports false when the
// rune is not complete yet and must be held for the next chunk.
func (m *mdRender) textRune(b *strings.Builder, eof bool) bool {
	r, size := utf8.DecodeRuneInString(m.buf)
	if r == utf8.RuneError && size == 1 && !utf8.FullRuneInString(m.buf) && !eof {
		return false
	}
	if r == utf8.RuneError && size == 1 {
		m.text(b, m.buf[:1], rune(m.buf[0]))
	} else {
		m.text(b, m.buf[:size], r)
	}
	m.buf = m.buf[size:]
	return true
}

// isRuleLine checks whether s (a complete line without \n) is a horizontal rule of ch (3+ of ch, only ch/spaces).
func isRuleLine(s string, ch byte) bool {
	count := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ch:
			count++
		case ' ', '\t':
		default:
			return false
		}
	}
	return count >= 3
}

// onlyChars reports whether every byte in s is one of allowed.
func onlyChars(s, allowed string) bool {
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(allowed, s[i]) < 0 {
			return false
		}
	}
	return true
}

// isTableSepLine reports whether line is a Markdown table separator like |---|---|.
func isTableSepLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < 3 || !onlyChars(trimmed, "|-: \t") {
		return false
	}
	return strings.Contains(trimmed, "-") && strings.Contains(trimmed, "|")
}

// splitTableRow splits a Markdown table row into trimmed cell strings, honoring escaped \|.
func splitTableRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	if strings.HasSuffix(s, "|") && !strings.HasSuffix(s, `\|`) {
		s = s[:len(s)-1]
	}
	var cells []string
	var cur strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && s[i+1] == '|' {
			cur.WriteByte('|')
			i++
			continue
		}
		if s[i] == '|' {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(s[i])
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

// tableAlign constants for column alignment.
const (
	alignLeft = iota
	alignCenter
	alignRight
)

// parseTableAligns reads left/center/right alignment per column from the separator row.
func parseTableAligns(sepLine string) []int {
	cells := splitTableRow(sepLine)
	aligns := make([]int, len(cells))
	for i, c := range cells {
		c = strings.TrimSpace(c)
		left := strings.HasPrefix(c, ":")
		right := strings.HasSuffix(c, ":")
		switch {
		case left && right:
			aligns[i] = alignCenter
		case right:
			aligns[i] = alignRight
		default:
			aligns[i] = alignLeft
		}
	}
	return aligns
}

// ansiDisplayWidth returns the visible terminal column width of s, skipping ANSI CSI sequences.
func ansiDisplayWidth(s string) int {
	w := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && !(s[j] >= 0x40 && s[j] <= 0x7e) {
				j++
			}
			if j < len(s) {
				i = j + 1
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		w += edWidth(r)
		i += size
	}
	return w
}

// renderInlineText renders a single line of inline Markdown without wrapping, preserving base style.
func renderInlineText(s, base string, bold bool) string {
	r := mdRender{state: mdLine, base: base}
	wrapBold := bold && !strings.Contains(s, "**") && !strings.Contains(s, "__")
	if wrapBold {
		r.bold = true
	}
	out := r.feed(s) + r.flush()
	if base != "" {
		out = strings.TrimSuffix(out, "\x1b[0m")
		if wrapBold {
			return "\x1b[1m" + out + "\x1b[0m" + base
		}
		return out + base
	}
	if wrapBold {
		return "\x1b[1m" + strings.TrimSuffix(out, "\x1b[0m") + "\x1b[0m"
	}
	return out
}

// padCell pads rendered cell text of visible width visW to colW according to align.
func padCell(rendered string, visW, colW, align int) string {
	pad := colW - visW
	if pad <= 0 {
		return rendered
	}
	switch align {
	case alignRight:
		return strings.Repeat(" ", pad) + rendered
	case alignCenter:
		left := pad / 2
		return strings.Repeat(" ", left) + rendered + strings.Repeat(" ", pad-left)
	default:
		return rendered + strings.Repeat(" ", pad)
	}
}

// renderTable renders a buffered Markdown table (header + separator + body rows) as a box-drawn table.
func renderTable(lines []string, base string) string {
	if len(lines) < 2 {
		return strings.Join(lines, "\n")
	}
	aligns := parseTableAligns(lines[1])
	rows := make([][]string, 0, len(lines)-1)
	rows = append(rows, splitTableRow(lines[0]))
	for _, l := range lines[2:] {
		rows = append(rows, splitTableRow(l))
	}
	cols := len(aligns)
	for _, row := range rows {
		if len(row) > cols {
			cols = len(row)
		}
	}
	for len(aligns) < cols {
		aligns = append(aligns, alignLeft)
	}
	rendered := make([][]string, len(rows))
	widths := make([][]int, len(rows))
	colW := make([]int, cols)
	for c := range colW {
		colW[c] = 1
	}
	for rIdx, row := range rows {
		rendered[rIdx] = make([]string, cols)
		widths[rIdx] = make([]int, cols)
		for c := 0; c < cols; c++ {
			raw := ""
			if c < len(row) {
				raw = row[c]
			}
			cell := ""
			if raw != "" {
				cell = renderInlineText(raw, base, rIdx == 0)
			}
			w := ansiDisplayWidth(cell)
			rendered[rIdx][c] = cell
			widths[rIdx][c] = w
			if w > colW[c] {
				colW[c] = w
			}
		}
	}

	border := func(left, mid, right string) string {
		var sb strings.Builder
		sb.WriteString("\x1b[2m")
		sb.WriteString(left)
		for c, w := range colW {
			if c > 0 {
				sb.WriteString(mid)
			}
			sb.WriteString(strings.Repeat("─", w+2))
		}
		sb.WriteString(right)
		sb.WriteString("\x1b[0m")
		if base != "" {
			sb.WriteString(base)
		}
		return sb.String()
	}
	bar := "\x1b[2m│\x1b[0m" + base

	var out []string
	out = append(out, border("┌", "┬", "┐"))
	for rIdx := range rows {
		var sb strings.Builder
		sb.WriteString(bar)
		for c := 0; c < cols; c++ {
			sb.WriteByte(' ')
			sb.WriteString(padCell(rendered[rIdx][c], widths[rIdx][c], colW[c], aligns[c]))
			sb.WriteByte(' ')
			sb.WriteString(bar)
		}
		out = append(out, sb.String())
		if rIdx == 0 {
			out = append(out, border("├", "┼", "┤"))
		}
	}
	out = append(out, border("└", "┴", "┘"))
	return strings.Join(out, "\n")
}

// tryLink tries to parse a Markdown link [label](url) at the start of m.buf.
// Returns (handled, needMore).
func (m *mdRender) tryLink(b *strings.Builder, eof bool) (bool, bool) {
	nl := strings.IndexByte(m.buf, '\n')
	limit := len(m.buf)
	if nl >= 0 {
		limit = nl
	}
	line := m.buf[:limit]
	closeBr := strings.IndexByte(line, ']')
	if closeBr < 0 {
		if nl < 0 && !eof && len(line) < 512 {
			return false, true
		}
		return false, false
	}
	if closeBr+1 >= len(line) {
		if nl < 0 && !eof {
			return false, true
		}
		return false, false
	}
	if line[closeBr+1] != '(' {
		return false, false
	}
	closePar := strings.IndexByte(line[closeBr+2:], ')')
	if closePar < 0 {
		if nl < 0 && !eof && len(line) < 512 {
			return false, true
		}
		return false, false
	}
	label := line[1:closeBr]
	href := line[closeBr+2 : closeBr+2+closePar]
	if label == "" || href == "" || strings.ContainsAny(href, " \t") {
		return false, false
	}
	m.raw(b, "\x1b[4m")
	m.writePlain(b, label)
	m.restyle(b)
	m.text(b, " ", ' ')
	m.raw(b, "\x1b[2m")
	m.writePlain(b, "("+href+")")
	m.restyle(b)
	m.buf = m.buf[closeBr+2+closePar+1:]
	return true, false
}

// run renders as much of the buffer as is unambiguous; eof means the input ends.
func (m *mdRender) run(eof bool) string {
	var b strings.Builder
	if m.base != "" && !m.baseOpen && m.buf != "" {
		b.WriteString(m.base)
		m.baseOpen = true
	}
	for {
		switch m.state {
		case mdStart:
			for len(m.buf) > 0 && (m.buf[0] == ' ' || m.buf[0] == '\t') {
				b.WriteByte(m.buf[0])
				m.lineIndent += string(m.buf[0])
				m.col += edWidth(rune(m.buf[0]))
				m.buf = m.buf[1:]
				m.indented = true
			}
			m.cont = m.lineIndent
			m.contW = textWidth(m.cont)
			m.minWords = 1
			if m.buf == "" {
				return b.String()
			}
			c := m.buf[0]
			if c == '|' {
				m.tableLines = nil
				m.tableNL = false
				m.state = mdTable
				continue
			}
			if m.width > 0 && c >= '0' && c <= '9' {
				// Hold a run of digits: it may be the marker of a numbered item.
				n := 0
				for n < len(m.buf) && m.buf[n] >= '0' && m.buf[n] <= '9' {
					n++
				}
				if n == len(m.buf) {
					if !eof {
						return b.String()
					}
				} else if m.buf[n] == '.' {
					if n+1 == len(m.buf) && !eof {
						return b.String()
					}
					if n+1 < len(m.buf) && m.buf[n+1] == ' ' {
						m.cont = m.lineIndent + strings.Repeat(" ", n+2)
						m.contW = textWidth(m.cont)
						m.minWords = 2 // the marker and the first word stay together
					}
				}
				m.state = mdLine
				continue
			}
			switch {
			case c == '#' && !m.indented:
				n := 0
				for n < len(m.buf) && m.buf[n] == '#' {
					n++
				}
				if n == len(m.buf) {
					if !eof {
						return b.String() // could still become a heading
					}
					m.state = mdLine
					continue
				}
				if n > 6 || m.buf[n] != ' ' {
					m.state = mdLine
					continue
				}
				m.bold = true
				b.WriteString("\x1b[1m")
				m.buf = m.buf[n+1:]
				m.state = mdHeading
			case c == '>':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				if len(m.buf) >= 2 && m.buf[1] == ' ' {
					b.WriteString("\x1b[2m│\x1b[0m" + m.base + " ")
					m.col += 2
					m.cont = m.lineIndent + "\x1b[2m│\x1b[0m" + m.base + " "
					m.contW = textWidth(m.lineIndent) + 2
					m.buf = m.buf[2:]
				} else if len(m.buf) >= 2 && m.buf[1] == '\n' {
					b.WriteString("\x1b[2m│\x1b[0m" + m.base)
					m.col++
					m.buf = m.buf[1:]
				}
				m.state = mdLine
			case c == '-' || c == '*' || c == '_' || c == '+':
				// Check for horizontal rule (---, ***, ___) before bullets/emphasis.
				if !m.indented && (c == '-' || c == '*' || c == '_') {
					nl := strings.IndexByte(m.buf, '\n')
					if nl < 0 && !eof && onlyChars(m.buf, string(c)+" \t") && len(m.buf) < 128 {
						return b.String()
					}
					lineEnd := len(m.buf)
					if nl >= 0 {
						lineEnd = nl
					}
					if isRuleLine(m.buf[:lineEnd], c) {
						rw := m.width
						if rw <= 0 {
							rw = 16
						} else if rw > 60 {
							rw = 60
						}
						b.WriteString("\x1b[2m" + strings.Repeat("─", rw) + "\x1b[0m" + m.base)
						if nl >= 0 {
							m.buf = m.buf[nl+1:]
							b.WriteByte('\n')
							m.col, m.lineWords = 0, 0
							m.lineIndent, m.cont, m.contW = "", "", 0
							m.indented, m.noWrap, m.prevWord = false, false, false
							continue
						}
						m.buf = ""
						return b.String()
					}
				}
				if c == '_' {
					m.state = mdLine
					continue
				}
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				if len(m.buf) >= 2 && m.buf[1] == ' ' {
					rest := m.buf[2:]
					if len(rest) < 4 && !eof && (strings.HasPrefix("[ ] ", rest) || strings.HasPrefix("[x] ", rest) || strings.HasPrefix("[X] ", rest)) {
						return b.String()
					}
					switch {
					case strings.HasPrefix(rest, "[ ] "):
						b.WriteString("☐ ")
						m.buf = m.buf[6:]
					case strings.HasPrefix(rest, "[x] ") || strings.HasPrefix(rest, "[X] "):
						b.WriteString("☑ ")
						m.buf = m.buf[6:]
					default:
						b.WriteString("• ")
						m.buf = m.buf[2:]
					}
					m.col += 2
					m.cont = m.lineIndent + "  "
					m.contW = textWidth(m.cont)
				}
				m.state = mdLine
			case (c == '`' || c == '~') && !m.indented:
				n := 0
				for n < len(m.buf) && m.buf[n] == c {
					n++
				}
				switch {
				case n >= 3:
					m.fenceChar = c
					m.state = mdFenceOpen
				case n == len(m.buf) && !eof:
					return b.String()
				default:
					m.state = mdLine
				}
			default:
				m.state = mdLine
			}
		case mdLine:
			if m.buf == "" {
				return b.String()
			}
			if m.code {
				switch m.buf[0] {
				case '\n':
					m.lineEnd(&b)
					m.buf = m.buf[1:]
					m.state = mdStart
				case '`':
					m.buf = m.buf[1:]
					m.toggle(&b, &m.code, "\x1b[36m")
				default:
					if !m.textRune(&b, eof) {
						return b.String()
					}
				}
				continue
			}
			switch m.buf[0] {
			case '\n':
				m.lineEnd(&b)
				m.buf = m.buf[1:]
				m.state = mdStart
			case '*':
				if len(m.buf) < 3 && !eof && onlyChars(m.buf, "*") {
					return b.String()
				}
				switch {
				case strings.HasPrefix(m.buf, "***"):
					m.buf = m.buf[3:]
					wasOff := !m.bold && !m.italic
					m.bold = !m.bold
					m.italic = !m.italic
					if wasOff {
						m.raw(&b, "\x1b[1m\x1b[3m")
					} else {
						m.restyle(&b)
					}
				case strings.HasPrefix(m.buf, "**"):
					m.buf = m.buf[2:]
					m.toggle(&b, &m.bold, "\x1b[1m")
				default:
					if m.italic {
						m.buf = m.buf[1:]
						m.toggle(&b, &m.italic, "\x1b[3m")
					} else if len(m.buf) >= 2 && m.buf[1] != ' ' && m.buf[1] != '\t' && m.buf[1] != '\n' {
						m.buf = m.buf[1:]
						m.toggle(&b, &m.italic, "\x1b[3m")
					} else {
						m.buf = m.buf[1:]
						m.text(&b, "*", '*')
					}
				}
			case '_':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				if strings.HasPrefix(m.buf, "__") {
					if m.prevWord && !m.bold {
						m.buf = m.buf[2:]
						m.writePlain(&b, "__")
					} else {
						m.buf = m.buf[2:]
						m.toggle(&b, &m.bold, "\x1b[1m")
					}
				} else if m.italic {
					if len(m.buf) < 2 && !eof {
						return b.String()
					}
					if len(m.buf) >= 2 && isWordByte(m.buf[1]) {
						m.buf = m.buf[1:]
						m.text(&b, "_", '_')
					} else {
						m.buf = m.buf[1:]
						m.toggle(&b, &m.italic, "\x1b[3m")
					}
				} else if !m.prevWord && len(m.buf) >= 2 && m.buf[1] != ' ' && m.buf[1] != '\t' && m.buf[1] != '\n' && m.buf[1] != '_' {
					m.buf = m.buf[1:]
					m.toggle(&b, &m.italic, "\x1b[3m")
				} else {
					m.buf = m.buf[1:]
					m.text(&b, "_", '_')
				}
			case '~':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				if strings.HasPrefix(m.buf, "~~") {
					m.buf = m.buf[2:]
					m.toggle(&b, &m.strike, "\x1b[9m")
				} else {
					m.buf = m.buf[1:]
					m.text(&b, "~", '~')
				}
			case '`':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				m.buf = m.buf[1:]
				m.toggle(&b, &m.code, "\x1b[36m")
			case '[':
				handled, needMore := m.tryLink(&b, eof)
				if needMore {
					return b.String()
				}
				if !handled {
					m.buf = m.buf[1:]
					m.text(&b, "[", '[')
				}
			default:
				if m.width > 0 && !m.noWrap {
					if !m.textRune(&b, eof) {
						return b.String()
					}
					break
				}
				ch := m.buf[0]
				m.prevWord = isWordByte(ch)
				b.WriteByte(ch)
				m.buf = m.buf[1:]
			}
		case mdHeading:
			if m.buf == "" {
				return b.String()
			}
			switch m.buf[0] {
			case '\n':
				m.lineEnd(&b)
				m.buf = m.buf[1:]
				m.state = mdStart
			case '`':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				m.buf = m.buf[1:]
				m.toggle(&b, &m.code, "\x1b[36m")
			default:
				if m.width > 0 {
					if !m.textRune(&b, eof) {
						return b.String()
					}
					break
				}
				b.WriteByte(m.buf[0])
				m.buf = m.buf[1:]
			}
		case mdFenceOpen, mdFenceClose:
			i := strings.IndexByte(m.buf, '\n')
			if i < 0 && !eof {
				return b.String()
			}
			line := m.buf
			if i >= 0 {
				line = m.buf[:i]
				m.buf = m.buf[i+1:]
			} else {
				m.buf = ""
			}
			b.WriteString("\x1b[2m" + line + "\x1b[0m" + m.base)
			if i >= 0 {
				b.WriteByte('\n')
			}
			if m.state == mdFenceOpen {
				m.state = mdFenceStart
			} else {
				m.state = mdStart
				m.indented = false
				m.fenceChar = 0
			}
		case mdFenceStart:
			if m.buf == "" {
				return b.String()
			}
			fc := m.fenceChar
			if fc == 0 {
				fc = '`'
			}
			fence := strings.Repeat(string(fc), 3)
			if len(m.buf) < 3 && strings.HasPrefix(fence, m.buf) && !eof {
				return b.String()
			}
			if strings.HasPrefix(m.buf, fence) {
				m.state = mdFenceClose
			} else {
				m.state = mdFenceBody
			}
		case mdFenceBody:
			if !m.fenceCyan {
				b.WriteString("\x1b[36m")
				m.fenceCyan = true
			}
			i := strings.IndexByte(m.buf, '\n')
			if i < 0 {
				b.WriteString(m.buf)
				m.buf = ""
				return b.String()
			}
			b.WriteString(m.buf[:i])
			b.WriteString("\x1b[0m" + m.base + "\n")
			m.fenceCyan = false
			m.buf = m.buf[i+1:]
			m.state = mdFenceStart
		case mdTable:
			flushTable := func() {
				if len(m.tableLines) >= 2 {
					b.WriteString(renderTable(m.tableLines, m.base))
				} else if len(m.tableLines) == 1 {
					b.WriteString(renderInlineText(m.tableLines[0], m.base, false))
				}
				if m.tableNL {
					b.WriteByte('\n')
				}
				m.tableLines = nil
				m.tableNL = false
				m.col, m.lineWords = 0, 0
				m.lineIndent, m.cont, m.contW = "", "", 0
				m.indented, m.noWrap, m.prevWord = false, false, false
				m.state = mdStart
			}
			if m.buf == "" {
				if eof {
					flushTable()
				}
				return b.String()
			}
			nl := strings.IndexByte(m.buf, '\n')
			if nl < 0 && !eof {
				return b.String()
			}
			line := m.buf
			hasNL := false
			if nl >= 0 {
				line = m.buf[:nl]
				hasNL = true
			}
			switch {
			case len(m.tableLines) == 0:
				m.tableLines = append(m.tableLines, line)
				m.tableNL = hasNL
				if hasNL {
					m.buf = m.buf[nl+1:]
				} else {
					m.buf = ""
				}
			case len(m.tableLines) == 1:
				if isTableSepLine(line) {
					m.tableLines = append(m.tableLines, line)
					m.tableNL = hasNL
					if hasNL {
						m.buf = m.buf[nl+1:]
					} else {
						m.buf = ""
					}
				} else {
					flushTable()
				}
			default:
				if strings.HasPrefix(strings.TrimSpace(line), "|") {
					m.tableLines = append(m.tableLines, line)
					m.tableNL = hasNL
					if hasNL {
						m.buf = m.buf[nl+1:]
					} else {
						m.buf = ""
					}
				} else {
					flushTable()
				}
			}
		}
	}
}

// restyle resets ANSI and re-emits every currently active inline style.
func (m *mdRender) restyle(b *strings.Builder) {
	m.raw(b, "\x1b[0m")
	if m.base != "" {
		m.raw(b, m.base)
	}
	if m.bold {
		m.raw(b, "\x1b[1m")
	}
	if m.italic {
		m.raw(b, "\x1b[3m")
	}
	if m.strike {
		m.raw(b, "\x1b[9m")
	}
	if m.code {
		m.raw(b, "\x1b[36m")
	}
}

// toggle flips one inline style and writes the escape sequence that is needed now.
func (m *mdRender) toggle(b *strings.Builder, on *bool, seq string) {
	*on = !*on
	if *on {
		m.raw(b, seq)
		return
	}
	m.restyle(b)
}
