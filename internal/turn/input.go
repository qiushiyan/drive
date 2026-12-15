package turn

import (
	"regexp"
	"strconv"
	"strings"
)

// InputKind is what a session's input box holds.
type InputKind string

const (
	InputEmpty      InputKind = "empty"
	InputSuggestion InputKind = "suggestion" // the CLI's example or guess at the next prompt, drawn faint; typing replaces it
	InputTyped      InputKind = "typed"      // text someone typed and did not send
	InputUnknown    InputKind = "unknown"    // no input box on screen
	InputPrompt     InputKind = "prompt"     // a prompt's options, such as "❯ 1. Yes", where the box would be
)

var sgr = regexp.MustCompile(`\x1b\[[0-9;]*m`)
var csi = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
var leadingSGR = regexp.MustCompile(`^(?:\x1b\[[0-9;]*m|[ \x{00a0}])*`)

// VimInsert says whether a screen's status line shows vim editor mode in
// INSERT mode. NORMAL mode shows nothing there.
func VimInsert(vt string) bool {
	return strings.Contains(sgr.ReplaceAllString(vt, ""), "-- INSERT --")
}

// InputBox reads Claude Code's input box from a VT screen capture.
func InputBox(vt string) (InputKind, string) {
	return InputBoxFor(vt, "❯")
}

// InputBoxFor reads a harness's input box from a VT screen capture, keyed by
// its prompt glyph ("❯" for Claude Code, ">" for Antigravity CLI).
func InputBoxFor(vt, glyph string) (InputKind, string) {
	switch glyph {
	case "", "❯":
		return claudeBox(vt)
	case "›":
		return codexBox(vt)
	}
	line := ""
	found := false
	for row := range strings.SplitSeq(vt, "\n") {
		plain := strings.TrimLeft(csi.ReplaceAllString(row, ""), " \t")
		if strings.HasPrefix(plain, ">") && (len(plain) == 1 || plain[1] == ' ' || plain[1] == '\r' || strings.Contains(row, "\x1b[1C")) {
			line, found = row, true
		}
	}
	if !found {
		return InputUnknown, ""
	}
	after := strings.SplitN(line, glyph, 2)[1]
	after = strings.TrimRight(strings.TrimLeft(after, "  "), "\r")
	plain := strings.TrimSpace(csi.ReplaceAllString(after, ""))
	if plain == "" || strings.Trim(plain, "─") == "" {
		return InputEmpty, ""
	}
	if dimmed(leadingSGR.FindString(after)) {
		return InputSuggestion, plain
	}
	return InputTyped, plain
}

// claudeBox reads Claude Code's input box: the row its ❯ opens, just below
// a rule (────), the box's top edge. A ❯ anywhere else is no box: a dialog's
// chosen option (a folder's trust, a usage limit's choices), a prompt in
// the scrollback, a shell's prompt once Claude Code has ended.
//
// What the box shows is a suggestion when Claude Code draws all of it faint:
// its example prompt in a new session ("Try …") and its guess at the next
// prompt after a turn, which typing replaces and ctrl+u leaves where it is.
// It drew both dim (SGR 2) until 2.1.347 and grey from 2.1.348
// (38;2;107;108;102 in the light theme). Text someone typed is drawn plain,
// but for words it lights up: a slash command blue ("/compact"),
// "ultrathink" a colour to a letter. So a suggestion is text drawn in one
// style throughout, dim or a colour, that is no slash command. Without
// colours (NO_COLOR) a suggestion is drawn plain and reads as typed.
func claudeBox(vt string) (InputKind, string) {
	rows := strings.Split(vt, "\n")
	line, found := "", false
	for i, row := range rows {
		if i > 0 && strings.Contains(row, "❯") && rule(rows[i-1]) {
			line, found = row, true
		}
	}
	if !found {
		return InputUnknown, ""
	}
	_, after, _ := strings.Cut(line, "❯")
	after = strings.TrimRight(strings.TrimLeft(after, "\u00a0 "), "\r")
	plain := strings.TrimSpace(csi.ReplaceAllString(spaced(after), ""))
	switch {
	case plain == "":
		return InputEmpty, ""
	case faint(after) && !strings.HasPrefix(plain, "/"):
		return InputSuggestion, plain
	}
	return InputTyped, plain
}

var forward = regexp.MustCompile(`\x1b\[([0-9]*)C`)

// spaced writes a row's cursor moves forward as the spaces they skip, as
// Claude Code draws a typed line's spaces ("half\x1b[1Ca\x1b[1Cthought").
func spaced(row string) string {
	return forward.ReplaceAllStringFunc(row, func(seq string) string {
		n, err := strconv.Atoi(forward.FindStringSubmatch(seq)[1])
		if err != nil || n < 1 {
			n = 1
		}
		return strings.Repeat(" ", n)
	})
}

// faint says whether all the text on a row is drawn in one style that is
// dim or a foreground colour, as the SGR sequences before each stretch of
// it leave the graphics set. A cursor move draws nothing.
func faint(row string) bool {
	type style struct {
		dim    bool
		colour string
	}
	var now, first style
	seen := false
	for rest := row; rest != ""; {
		text, seq := rest, ""
		if loc := csi.FindStringIndex(rest); loc != nil {
			text, seq, rest = rest[:loc[0]], rest[loc[0]:loc[1]], rest[loc[1]:]
		} else {
			rest = ""
		}
		if strings.TrimSpace(text) != "" {
			if seen && now != first {
				return false
			}
			first, seen = now, true
		}
		if !strings.HasSuffix(seq, "m") {
			continue
		}
		params := strings.Split(strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b["), "m"), ";")
		for i := 0; i < len(params); i++ {
			switch p := params[i]; {
			case p == "" || p == "0":
				now = style{}
			case p == "2":
				now.dim = true
			case p == "22":
				now.dim = false
			case p == "39":
				now.colour = ""
			case p == "38":
				n := colourParams(params, i)
				now.colour = strings.Join(params[i:min(i+1+n, len(params))], ";")
				i += n
			case p == "48" || p == "58":
				i += colourParams(params, i)
			case len(p) == 2 && (p[0] == '3' || p[0] == '9') && p[1] >= '0' && p[1] <= '7':
				now.colour = p
			}
		}
	}
	return seen && (first.dim || first.colour != "")
}

// dimmed says whether the graphics a run of SGR sequences leaves set make
// the text after it dim (SGR 2): a reset clears it, 22 ends it, and a
// colour's own parameters (38;2;r;g;b, 48;5;n) are no dim, as Codex draws
// its placeholder dim over a background colour.
func dimmed(run string) bool {
	dim := false
	for _, seq := range sgr.FindAllString(run, -1) {
		params := strings.Split(strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b["), "m"), ";")
		for i := 0; i < len(params); i++ {
			switch params[i] {
			case "", "0":
				dim = false
			case "2":
				dim = true
			case "22":
				dim = false
			case "38", "48", "58":
				i += colourParams(params, i)
			}
		}
	}
	return dim
}

// codexBox reads Codex's composer (0.177.4): its › on the box's first line
// drawn bold, its draft on that line and the ones below it. Codex draws the
// box in one of two ways, by what the terminal tells it of its colours:
// rows painted in a background of the box's own, or plain rows between two
// rules (────). A prompt in the scrollback is drawn with its › dim, and a
// dialog's › that marks an option is in no such box: neither is the box. A
// draft whose first line is empty still holds the lines under it.
func codexBox(vt string) (InputKind, string) {
	rows := strings.Split(vt, "\n")
	g, bg := codexGlyph(rows)
	if g < 0 {
		return InputUnknown, ""
	}
	// The draft's further lines: the box's colour while it lasts, or the
	// rows up to the rule that closes a plain box.
	var below []string
	for i, row := range rows[g+1:] {
		if bg != "" && !strings.Contains(row, bg) {
			break
		}
		if bg == "" && rule(row) {
			below = rows[g+1 : g+1+i]
			break
		}
		if bg != "" {
			below = rows[g+1 : g+2+i]
		}
	}
	_, after, _ := strings.Cut(rows[g], "›")
	kind, first := InputEmpty, ""
	if plain := strings.TrimSpace(csi.ReplaceAllString(after, "")); plain != "" {
		first = plain
		kind = InputTyped
		if dimmed(leadingSGR.FindString(after)) {
			kind = InputSuggestion
		}
	}
	var lines []string
	if kind == InputTyped {
		lines = append(lines, first)
	}
	for _, row := range below {
		if plain := strings.TrimSpace(csi.ReplaceAllString(row, "")); plain != "" {
			lines = append(lines, plain)
		}
	}
	if kind != InputTyped && len(lines) > 0 {
		kind = InputTyped
	}
	if kind == InputTyped {
		return kind, strings.Join(lines, "\n")
	}
	return kind, first
}

// codexGlyph is the row of the › that opens Codex's box, and the box's
// background ("" for a plain box between rules); -1 when no box is drawn.
func codexGlyph(rows []string) (int, string) {
	g, bg := -1, ""
	for i, row := range rows {
		before, _, ok := strings.Cut(row, "›")
		if !ok {
			continue
		}
		if dim, back := graphics(before); !dim && (back != "" || i > 0 && rule(rows[i-1])) {
			g, bg = i, back
		}
	}
	return g, bg
}

// rule says whether a row is a horizontal rule (────), as frames Codex's
// box when it paints no colour of its own.
func rule(row string) bool {
	plain := strings.TrimSpace(csi.ReplaceAllString(row, ""))
	return plain != "" && strings.Trim(plain, "─") == ""
}

// graphics is whether text after a run of a row's sequences is dim, and the
// background it sets as the sequence that sets it, "" for none.
func graphics(row string) (dim bool, background string) {
	for _, seq := range sgr.FindAllString(row, -1) {
		params := strings.Split(strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b["), "m"), ";")
		for i := 0; i < len(params); i++ {
			switch params[i] {
			case "", "0":
				dim, background = false, ""
			case "2":
				dim = true
			case "22":
				dim = false
			case "49":
				background = ""
			case "38", "58":
				i += colourParams(params, i)
			case "48":
				n := colourParams(params, i)
				background = "\x1b[" + strings.Join(params[i:min(i+1+n, len(params))], ";") + "m"
				i += n
			}
		}
	}
	return dim, background
}

// colourParams is how many parameters after params[i] an extended colour
// takes: 5;n or 2;r;g;b.
func colourParams(params []string, i int) int {
	switch {
	case i+1 < len(params) && params[i+1] == "5":
		return 2
	case i+1 < len(params) && params[i+1] == "2":
		return 4
	}
	return 0
}

var codexTerminals = regexp.MustCompile(`^(?:•[^·]*·\s*)?(\d+) background terminals? running · /ps to view`)

// CodexBackground is how many background terminals Codex says the TUI's
// thread runs (0.177.4): commands an interrupt or a finished turn left
// running in its daemon, which only this status line counts, just above
// the box ("1 background terminal running · /ps to view · /stop to close",
// after a working line when a turn runs). The line is read there alone, as
// a reply may quote it; ok is false when no box is drawn to find it by, as
// under a dialog, which says nothing of the count.
func CodexBackground(vt string) (n int, ok bool) {
	rows := strings.Split(vt, "\n")
	g, _ := codexGlyph(rows)
	if g < 0 {
		return 0, false
	}
	seen := 0
	for i := g - 1; i >= 0 && seen < 3; i-- {
		plain := strings.TrimSpace(csi.ReplaceAllString(rows[i], ""))
		if plain == "" || rule(rows[i]) {
			continue
		}
		seen++
		if m := codexTerminals.FindStringSubmatch(plain); m != nil {
			n, _ = strconv.Atoi(m[1])
			return n, true
		}
	}
	return 0, true
}

// CodexMode is the vim mode Codex's composer footer shows: "NORMAL",
// "INSERT", or "" with vim mode off. The footer is the screen's last line
// that says anything; Codex moves the cursor right to place the mode there,
// so a sequence reads as a gap.
func CodexMode(vt string) string {
	rows := strings.Split(strings.TrimRight(csi.ReplaceAllString(vt, " "), "\r\n \t"), "\n")
	for i := len(rows) - 1; i >= 0 && i >= len(rows)-3; i-- {
		for _, w := range strings.FieldsFunc(rows[i], func(r rune) bool { return r == ' ' || r == '·' || r == '\r' }) {
			if w == "NORMAL" || w == "INSERT" {
				return w
			}
		}
	}
	return ""
}
