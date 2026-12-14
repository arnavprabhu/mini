package main

import "strings"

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
type mdRender struct {
	buf       string
	state     int
	indented  bool // the current line started with indentation
	bold      bool
	code      bool
	fenceCyan bool // the cyan style of fence content is open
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
	out := m.run(true)
	if m.bold || m.code || m.fenceCyan {
		out += "\x1b[0m"
	}
	*m = mdRender{}
	return out
}

// run renders as much of the buffer as is unambiguous; eof means the input ends.
func (m *mdRender) run(eof bool) string {
	var b strings.Builder
	for {
		switch m.state {
		case mdStart:
			for len(m.buf) > 0 && (m.buf[0] == ' ' || m.buf[0] == '\t') {
				b.WriteByte(m.buf[0])
				m.buf = m.buf[1:]
				m.indented = true
			}
			if m.buf == "" {
				return b.String()
			}
			c := m.buf[0]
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
				if m.bold || m.code {
					b.WriteString("\x1b[0m")
					m.bold, m.code = false, false
				}
				b.WriteByte('\n')
				m.buf = m.buf[1:]
				m.state = mdStart
				m.indented = false
			case '*':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				if len(m.buf) >= 2 && m.buf[1] == '*' {
					m.buf = m.buf[2:]
					m.toggle(&b, &m.bold, "\x1b[1m")
				} else {
					b.WriteByte('*')
					m.buf = m.buf[1:]
				}
			case '`':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				m.buf = m.buf[1:]
				m.toggle(&b, &m.code, "\x1b[36m")
			default:
				b.WriteByte(m.buf[0])
				m.buf = m.buf[1:]
			}
		case mdHeading:
			if m.buf == "" {
				return b.String()
			}
			switch m.buf[0] {
			case '\n':
				if m.bold || m.code {
					b.WriteString("\x1b[0m")
					m.bold, m.code = false, false
				}
				b.WriteByte('\n')
				m.buf = m.buf[1:]
				m.state = mdStart
				m.indented = false
			case '`':
				if len(m.buf) < 2 && !eof {
					return b.String()
				}
				m.buf = m.buf[1:]
				m.toggle(&b, &m.code, "\x1b[36m")
			default:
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
		b.WriteString(seq)
		return
	}
	b.WriteString("\x1b[0m")
	if m.bold {
		b.WriteString("\x1b[1m")
	}
	if m.code {
		b.WriteString("\x1b[36m")
	}
}
