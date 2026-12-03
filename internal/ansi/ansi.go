// Package ansi converts terminal output that contains ANSI escape
// sequences into safe HTML, so colored command output (ls, grep, git,
// pytest, npm…) keeps its colors inside the notebook.
package ansi

import (
	"fmt"
	"html/template"
	"strconv"
	"strings"
)

const (
	esc  = 0x1b
	bell = 0x07
)

// colorKind classifies a terminal color.
type colorKind int

const (
	colorNone colorKind = iota
	colorBasic
	colorBright
	color256
	colorRGB
)

type color struct {
	kind colorKind
	n    int // palette index for basic/bright/256 colors
	r,
	g,
	b uint8
}

// style is the SGR state applied to a run of text.
type style struct {
	bold, faint, italic, underline, inverse, strike bool
	fg, bg                                          color
}

// render returns the span class list and the inline CSS of a style.
func (s style) render() (cls, css string) {
	var classes, decls []string
	add := func(name string, on bool) {
		if on {
			classes = append(classes, name)
		}
	}
	add("sgr-b", s.bold)
	add("sgr-d", s.faint)
	add("sgr-i", s.italic)
	add("sgr-u", s.underline)
	add("sgr-s", s.strike)
	add("sgr-r", s.inverse)
	if c := colorClass(s.fg, "fg"); c != "" {
		classes = append(classes, c)
	} else if s.fg.kind != colorNone {
		decls = append(decls, "color:"+colorHex(s.fg))
	}
	if c := colorClass(s.bg, "bg"); c != "" {
		classes = append(classes, c)
	} else if s.bg.kind != colorNone {
		decls = append(decls, "background-color:"+colorHex(s.bg))
	}
	return strings.Join(classes, " "), strings.Join(decls, ";")
}

// colorClass maps the 16 base colors to stylesheet classes.
func colorClass(c color, side string) string {
	switch c.kind {
	case colorBasic:
		return "sgr-" + side + strconv.Itoa(c.n)
	case colorBright:
		return "sgr-" + side + strconv.Itoa(c.n+8)
	}
	return ""
}

// colorHex maps 256-color and true-color values to CSS colors.
func colorHex(c color) string {
	if c.kind == colorRGB {
		return fmt.Sprintf("#%02x%02x%02x", c.r, c.g, c.b)
	}
	r, g, b := palette256(c.n)
	return fmt.Sprintf("#%02x%02x%02x", r, g, b)
}

// palette256 returns the RGB values of the xterm color cube and greyscale
// (indexes 16 to 255).
func palette256(n int) (r, g, b uint8) {
	switch {
	case n >= 16 && n < 232:
		n -= 16
		levels := [6]uint8{0, 95, 135, 175, 215, 255}
		return levels[n/36], levels[(n/6)%6], levels[n%6]
	case n >= 232 && n <= 255:
		v := 8 + (n-232)*10
		return uint8(v), uint8(v), uint8(v)
	case n >= 8:
		return 255, 255, 255
	}
	return 0, 0, 0
}

// ToHTML converts s into HTML: text is escaped, escape sequences are
// removed and SGR color/style sequences become <span> elements whose
// classes are styled by the notebook stylesheet.
func ToHTML(s string) template.HTML {
	s = collapseCarriageReturns(s)
	var b strings.Builder
	cur := style{}
	open := false
	// setStyle closes the previous span and opens one for next
	setStyle := func(next style) {
		if open {
			b.WriteString("</span>")
			open = false
		}
		cls, css := next.render()
		if cls == "" && css == "" {
			cur = next
			return
		}
		b.WriteString("<span")
		if cls != "" {
			b.WriteString(` class="`)
			b.WriteString(cls)
			b.WriteByte('"')
		}
		if css != "" {
			b.WriteString(` style="`)
			b.WriteString(css)
			b.WriteByte('"')
		}
		b.WriteByte('>')
		open = true
		cur = next
	}
	for i := 0; i < len(s); {
		if s[i] != esc {
			j := i
			for j < len(s) && s[j] != esc {
				j++
			}
			escapeText(&b, s[i:j])
			i = j
			continue
		}
		n, params, isSGR := parseSequence(s[i:])
		if isSGR {
			next := applySGR(cur, params)
			if next != cur {
				setStyle(next)
			}
		}
		i += n
	}
	setStyle(style{})
	return template.HTML(b.String())
}

// PlainText removes every escape sequence from s, keeping the visible
// text (used for sizes, searches and plain-text consumers).
func PlainText(s string) string {
	s = collapseCarriageReturns(s)
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != esc {
			j := i
			for j < len(s) && s[j] != esc {
				j++
			}
			b.WriteString(s[i:j])
			i = j
			continue
		}
		n, _, _ := parseSequence(s[i:])
		i += n
	}
	return b.String()
}

// collapseCarriageReturns keeps only the text after the last carriage
// return of each line, the way a terminal renders progress bars. A CR
// directly before the newline (Windows line endings) is just removed.
func collapseCarriageReturns(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		j := strings.LastIndexByte(line, '\r')
		switch {
		case j < 0:
		case j == len(line)-1:
			lines[i] = line[:j]
		default:
			lines[i] = line[j+1:]
		}
	}
	return strings.Join(lines, "\n")
}

func escapeText(b *strings.Builder, s string) {
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&#34;")
		case '\'':
			b.WriteString("&#39;")
		case '\n', '\t':
			b.WriteRune(r)
		default:
			// drop the remaining control characters
			if r >= 0x20 && r != 0x7f {
				b.WriteRune(r)
			}
		}
	}
}

// parseSequence consumes the escape sequence at the start of s. It
// returns the number of bytes consumed, the SGR parameters (when the
// sequence is a Select Graphic Rendition) and whether it is one.
func parseSequence(s string) (int, []int, bool) {
	if len(s) < 2 {
		return len(s), nil, false
	}
	switch s[1] {
	case '[': // CSI: parameter and intermediate bytes, then a final byte
		i := 2
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x3f {
			i++
		}
		if i >= len(s) {
			return len(s), nil, false // truncated sequence
		}
		if s[i] == 'm' {
			return i + 1, parseParams(s[2:i]), true
		}
		return i + 1, nil, false
	case ']', 'P', 'X', '^', '_': // OSC, DCS, SOS, PM, APC: until BEL or ST
		for i := 2; i < len(s); i++ {
			if s[i] == bell {
				return i + 1, nil, false
			}
			if s[i] == esc && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2, nil, false
			}
		}
		return len(s), nil, false
	default: // ESC + intermediates + one final byte
		i := 1
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
			i++
		}
		if i < len(s) {
			i++
		}
		return i, nil, false
	}
}

// parseParams splits SGR parameters ("1;31" -> [1 31]); empty and
// malformed parameters become 0.
func parseParams(s string) []int {
	if s == "" {
		return []int{0}
	}
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == ':' })
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			n = 0
		}
		out = append(out, n)
	}
	return out
}

// applySGR folds a Select Graphic Rendition sequence into a style.
func applySGR(cur style, params []int) style {
	if len(params) == 0 {
		params = []int{0}
	}
	for i := 0; i < len(params); i++ {
		n := params[i]
		switch {
		case n == 0:
			cur = style{}
		case n == 1:
			cur.bold = true
		case n == 2:
			cur.faint = true
		case n == 3:
			cur.italic = true
		case n == 4:
			cur.underline = true
		case n == 7:
			cur.inverse = true
		case n == 9:
			cur.strike = true
		case n == 21, n == 22:
			cur.bold, cur.faint = false, false
		case n == 23:
			cur.italic = false
		case n == 24:
			cur.underline = false
		case n == 27:
			cur.inverse = false
		case n == 29:
			cur.strike = false
		case n >= 30 && n <= 37:
			cur.fg = color{kind: colorBasic, n: n - 30}
		case n == 38, n == 48:
			target := &cur.fg
			if n == 48 {
				target = &cur.bg
			}
			c, used := parseExtendedColor(params[i+1:])
			*target = c
			i += used
		case n == 39:
			cur.fg = color{}
		case n >= 40 && n <= 47:
			cur.bg = color{kind: colorBasic, n: n - 40}
		case n == 49:
			cur.bg = color{}
		case n >= 90 && n <= 97:
			cur.fg = color{kind: colorBright, n: n - 90}
		case n >= 100 && n <= 107:
			cur.bg = color{kind: colorBright, n: n - 100}
		}
	}
	return cur
}

// parseExtendedColor parses the argument of 38/48: "5;n" (256 colors) or
// "2;r;g;b" (true color). It returns the color and how many parameters it
// consumed (0 leaves the color unset).
func parseExtendedColor(p []int) (color, int) {
	if len(p) == 0 {
		return color{}, 0
	}
	switch p[0] {
	case 5:
		if len(p) >= 2 && p[1] >= 0 && p[1] <= 255 {
			return color{kind: color256, n: p[1]}, 2
		}
	case 2:
		if len(p) >= 4 {
			return color{kind: colorRGB, r: clampByte(p[1]), g: clampByte(p[2]), b: clampByte(p[3])}, 4
		}
	}
	return color{}, 0
}

func clampByte(n int) uint8 {
	if n < 0 {
		return 0
	}
	if n > 255 {
		return 255
	}
	return uint8(n)
}
