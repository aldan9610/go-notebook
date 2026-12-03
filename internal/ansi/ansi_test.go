package ansi

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPlainTextIsEscaped(t *testing.T) {
	assert.Equal(t, "hola &lt;b&gt;mundo&lt;/b&gt; &amp; más", string(ToHTML("hola <b>mundo</b> & más")))
	assert.Equal(t, `&#34;x&#39;`, string(ToHTML(`"x'`)))
}

func TestEmpty(t *testing.T) {
	assert.Equal(t, "", string(ToHTML("")))
}

func TestBasicForeground(t *testing.T) {
	assert.Equal(t, `rojo <span class="sgr-fg1">texto</span> normal`, string(ToHTML("rojo \x1b[31mtexto\x1b[0m normal")))
}

func TestCombinedStyles(t *testing.T) {
	assert.Equal(t,
		`<span class="sgr-b sgr-u sgr-fg2 sgr-bg1">x</span>`,
		string(ToHTML("\x1b[1;4;32;41mx\x1b[0m")))
}

func TestBrightColors(t *testing.T) {
	assert.Equal(t, `<span class="sgr-fg9 sgr-bg12">x</span>`, string(ToHTML("\x1b[91;104mx\x1b[0m")))
}

func TestColor256(t *testing.T) {
	// index 196 is the brightest red of the cube
	assert.Equal(t, `<span style="color:#ff0000">x</span>`, string(ToHTML("\x1b[38;5;196mx\x1b[0m")))
	// greyscale ramp
	assert.Equal(t, `<span style="background-color:#080808">x</span>`, string(ToHTML("\x1b[48;5;232mx\x1b[0m")))
}

func TestTrueColor(t *testing.T) {
	assert.Equal(t, `<span style="color:#12abef">x</span>`, string(ToHTML("\x1b[38;2;18;171;239mx\x1b[0m")))
	// out of range components are clamped
	assert.Equal(t, `<span style="color:#ff0000">x</span>`, string(ToHTML("\x1b[38;2;300;-5;0mx\x1b[0m")))
}

func TestPartialResets(t *testing.T) {
	assert.Equal(t,
		`<span class="sgr-b sgr-i">x</span><span class="sgr-i">y</span>`,
		string(ToHTML("\x1b[1;3mx\x1b[22my")))
	assert.Equal(t, `<span class="sgr-b">xy</span>`, string(ToHTML("\x1b[1mx\x1b[39my")), "resetting an unset color is a no-op")
}

func TestStyleChangesSplitSpans(t *testing.T) {
	assert.Equal(t,
		`<span class="sgr-fg1">a</span><span class="sgr-fg2">b</span>c`,
		string(ToHTML("\x1b[31ma\x1b[32mb\x1b[0mc")))
}

func TestNonSGRSequencesAreRemoved(t *testing.T) {
	// clear screen, move cursor, hide cursor
	assert.Equal(t, "texto", string(ToHTML("\x1b[2J\x1b[1;1Htexto\x1b[?25l")))
	// OSC window title and hyperlink (the link label stays, the URL goes)
	assert.Equal(t, "enlacey", string(ToHTML("\x1b]0;título\x07enlace\x1b]8;;http://x\x1b\\y\x1b]8;;\x1b\\")))
	// charset selection (ESC ( B) and a lone escape
	assert.Equal(t, "abc", string(ToHTML("\x1b(Babc\x1b")))
	// truncated sequence at the end is dropped
	assert.Equal(t, "x", string(ToHTML("x\x1b[31")))
}

func TestCarriageReturnsKeepLastFrame(t *testing.T) {
	assert.Equal(t, "50%\nhecho", string(ToHTML("10%\r30%\r50%\nhecho")))
	assert.Equal(t, "a\nb", string(ToHTML("a\r\nb")), "CRLF line endings are normalized")
}

func TestControlCharactersRemoved(t *testing.T) {
	assert.Equal(t, "ab", string(ToHTML("a\x07b\x08")))
	assert.Equal(t, "a\tb\nc", string(ToHTML("a\tb\nc")))
}

func TestSpansAreBalanced(t *testing.T) {
	out := string(ToHTML("\x1b[31m\x1b[1m\x1b[0mx\x1b[32m\x1b[0m"))
	assert.Equal(t, 3, strings.Count(out, "<span"))
	assert.Equal(t, strings.Count(out, "<span"), strings.Count(out, "</span>"))
}

func TestPlainText(t *testing.T) {
	assert.Equal(t, "hola mundo", PlainText("\x1b[1;32mhola\x1b[0m mundo\x1b[2J"))
	assert.Equal(t, "x", PlainText("a\rx"))
}

func TestPalette256(t *testing.T) {
	r, g, b := palette256(231)
	assert.Equal(t, uint8(255), r)
	assert.Equal(t, uint8(255), g)
	assert.Equal(t, uint8(255), b)

	r, g, b = palette256(16)
	assert.Equal(t, uint8(0), r)
	assert.Equal(t, uint8(0), g)
	assert.Equal(t, uint8(0), b)

	r, g, b = palette256(21) // pure blue of the cube: index 5
	assert.Equal(t, uint8(0), r)
	assert.Equal(t, uint8(0), g)
	assert.Equal(t, uint8(255), b)

	r, _, _ = palette256(255)
	assert.Equal(t, uint8(238), r)
}
