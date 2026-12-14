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
)

// mdRender is a streaming Markdown renderer for answer text on a terminal.
// With width 0 it does no wrapping; otherwise it wraps at word boundaries.
type mdRender struct {
	buf       string
	state     int
	indented  bool // the current line started with indentation
	bold      bool
	code      bool
	fenceCyan bool // the cyan style of fence content is open

	width      int    // terminal width; 0 means no wrapping
	col        int    // display column of the current output line
	lineIndent string // leading whitespace of the current input line
	cont       string // continuation indent of the current input line
	hold       string // the current word, with its escape sequences
	holdW      int    // display width of hold
	spaces     string // spaces held before the next word
	lineWords  int    // words written on the current output line
	minWords   int    // words needed on the line before a wrap is allowed
	noWrap     bool   // the current line is never wrapped (a table)
}

// md renders the answer text while it streams, when stdout is a terminal.
var md mdRender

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
	if m.bold || m.code || m.fenceCyan {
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

// raw writes an escape sequence now, or holds it with the current word so the
// order of text and styles stays the same.
func (m *mdRender) raw(b *strings.Builder, s string) {
	if m.width > 0 && (m.hold != "" || m.spaces != "") {
		m.hold += s
		return
	}
	b.WriteString(s)
}

// text takes one visible rune: spaces wait for the next word, and a word is
// held until it ends so a wrap can be decided before it is written.
func (m *mdRender) text(b *strings.Builder, s string, r rune) {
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
		m.col = textWidth(m.cont)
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
	if m.bold || m.code {
		b.WriteString("\x1b[0m")
		m.bold, m.code = false, false
	}
	b.WriteByte('\n')
	m.col, m.lineWords = 0, 0
	m.lineIndent, m.cont = "", ""
	m.indented, m.noWrap = false, false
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

// run renders as much of the buffer as is unambiguous; eof means the input ends.
func (m *mdRender) run(eof bool) string {
	var b strings.Builder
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
			m.minWords = 1
			if m.buf == "" {
				return b.String()
			}
			c := m.buf[0]
			if m.width > 0 && c == '|' {
				m.noWrap = true // a table line is never wrapped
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
			case c == '-' || c == '*':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				if len(m.buf) >= 2 && m.buf[1] == ' ' {
					b.WriteString("• ")
					m.col += 2
					m.cont = m.lineIndent + "  "
					m.buf = m.buf[2:]
				}
				m.state = mdLine
			case c == '`' && !m.indented:
				n := 0
				for n < len(m.buf) && m.buf[n] == '`' {
					n++
				}
				switch {
				case n >= 3:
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
			switch m.buf[0] {
			case '\n':
				m.lineEnd(&b)
				m.buf = m.buf[1:]
				m.state = mdStart
			case '*':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				if len(m.buf) >= 2 && m.buf[1] == '*' {
					m.buf = m.buf[2:]
					m.toggle(&b, &m.bold, "\x1b[1m")
				} else {
					m.buf = m.buf[1:]
					m.text(&b, "*", '*')
				}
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
			b.WriteString("\x1b[2m" + line + "\x1b[0m")
			if i >= 0 {
				b.WriteByte('\n')
			}
			if m.state == mdFenceOpen {
				m.state = mdFenceStart
			} else {
				m.state = mdStart
				m.indented = false
			}
		case mdFenceStart:
			if m.buf == "" {
				return b.String()
			}
			if len(m.buf) < 3 && strings.HasPrefix("```", m.buf) && !eof {
				return b.String()
			}
			if strings.HasPrefix(m.buf, "```") {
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
			b.WriteString("\x1b[0m\n")
			m.fenceCyan = false
			m.buf = m.buf[i+1:]
			m.state = mdFenceStart
		}
	}
}

// toggle flips one inline style and writes the escape sequence that is needed now.
func (m *mdRender) toggle(b *strings.Builder, on *bool, seq string) {
	*on = !*on
	if *on {
		m.raw(b, seq)
		return
	}
	m.raw(b, "\x1b[0m")
	if m.bold {
		m.raw(b, "\x1b[1m")
	}
	if m.code {
		m.raw(b, "\x1b[36m")
	}
}
