package repl

import (
	"bytes"
	"unicode/utf8"

	"github.com/alecthomas/chroma/v2/formatters"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/mattn/go-runewidth"
)

// scanCSI returns the end offset (exclusive) of the CSI sequence starting at
// s[start] (the first parameter byte), or len(s) for a malformed sequence.
// It is the stateless byte-span helper used by visibleRunes on an in-memory
// highlighted line; stream sanitisation lives in internal/render.
func scanCSI(s string, start int) (end int) {
	i := start
	for i < len(s) && s[i] >= 0x30 && s[i] <= 0x3f { // parameter bytes
		i++
	}
	for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f { // intermediate bytes
		i++
	}
	if i >= len(s) || s[i] < 0x40 || s[i] > 0x7e {
		return len(s) // malformed: drop the rest
	}
	return i + 1
}

// HighlightPython colourises a Python source snippet with chroma using the
// terminal256 formatter, matching the PygmentsLexer(PythonLexer) used by
// upstream's prompt_toolkit session. On any failure the input is returned
// unchanged so editing never depends on a working lexer/style.
func HighlightPython(code string) string {
	lexer := lexers.Get("python")
	if lexer == nil {
		return code
	}
	iterator, err := lexer.Tokenise(nil, code)
	if err != nil {
		return code
	}
	style := styles.Get("native")
	if style == nil {
		style = styles.Fallback
	}
	formatter := formatters.Get("terminal256")
	if formatter == nil {
		return code
	}
	var out bytes.Buffer
	if err := formatter.Format(&out, style, iterator); err != nil {
		return code
	}
	return out.String()
}

// visibleRunes counts terminal columns occupied by printable runes, ignoring
// SGR/CSI escape sequences. East-Asian wide and combining runes are measured
// with go-runewidth so cursor positioning matches what the terminal renders.
func visibleRunes(s string) int {
	n := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			end := scanCSI(s, i+2)
			if end <= i {
				end = i + 2
			}
			i = end
			continue
		}
		if s[i] == 0x1b {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if size <= 0 {
			size = 1
		}
		i += size
		n += runewidth.RuneWidth(r)
	}
	return n
}
