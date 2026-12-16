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

// Box says whether the screen shows an input box to type into: empty, a
// suggestion, or a draft.
func (k InputKind) Box() bool {
	return k == InputEmpty || k == InputSuggestion || k == InputTyped
}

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
	rows := strings.Split(vt, "\n")
	g, end := agySpan(rows)
	if g < 0 {
		return InputUnknown, ""
	}
	after := strings.SplitN(rows[g], glyph, 2)[1]
	after = strings.TrimRight(strings.TrimLeft(after, "\u00a0 "), "\r")
	plain := strings.TrimSpace(csi.ReplaceAllString(after, ""))
	if strings.Trim(plain, "─") == "" {
		plain = ""
	}
	var more []string
	for _, row := range rows[g+1 : end] {
		if line := strings.TrimSpace(csi.ReplaceAllString(row, "")); line != "" {
			more = append(more, line)
		}
	}
	switch {
	case plain == "" && len(more) == 0:
		return InputEmpty, ""
	case len(more) == 0 && dimmed(leadingSGR.FindString(after)):
		return InputSuggestion, plain
	}
	return InputTyped, strings.Join(append([]string{plain}, more...), "\n")
}

// BoxRows is the rows a harness's input box stands on, as drawn, blank rows
// and all: what a key that empties the box changes, "" for no box.
func BoxRows(vt, glyph string) string {
	rows := strings.Split(vt, "\n")
	g, end := boxSpan(rows, glyph)
	if g < 0 {
		return ""
	}
	return strings.Join(rows[g:end], "\n")
}

// boxSpan is where a harness's input box stands among a screen's rows: the
// row its glyph opens and the row after its last; g is -1 for no box.
func boxSpan(rows []string, glyph string) (g, end int) {
	switch glyph {
	case "", "❯":
		return claudeSpan(rows)
	case "›":
		g, bg := codexGlyph(rows)
		return g, codexEnd(rows, g, bg)
	}
	return agySpan(rows)
}

// agySpan is Antigravity CLI's box: the last row its > opens, a draft's
// further lines two columns in under it, down to the edge that closes it
// (seen live), or that row alone.
func agySpan(rows []string) (g, end int) {
	g = -1
	for i, row := range rows {
		plain := strings.TrimLeft(csi.ReplaceAllString(row, ""), " \t")
		if strings.HasPrefix(plain, ">") && (len(plain) == 1 || plain[1] == ' ' || plain[1] == '\r' || strings.Contains(row, "\x1b[1C")) {
			g = i
		}
	}
	if g < 0 {
		return -1, 0
	}
	for j := g + 1; j < len(rows); j++ {
		if edge(rows[j]) {
			return g, j
		}
	}
	return g, g + 1
}

// claudeBox reads Claude Code's input box: the row its ❯ opens, just below
// a rule (────), the box's top edge, and a draft's further lines, each on a
// row of its own two columns in, down to the rule that closes the box. A ❯
// anywhere else is no box: a dialog's chosen option (a folder's trust, a
// usage limit's choices), a prompt in the scrollback, a shell's prompt once
// Claude Code has ended. A box whose closing rule is off screen is read by
// its first row. Typing that loses a line's start leaves a line break in its
// place, so a draft's first row can be empty with the rest below it.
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
	g, end := claudeSpan(rows)
	if g < 0 {
		return InputUnknown, ""
	}
	// A box scrolled past its first lines opens on its edge, which says how
	// many it hides: what it shows is a draft, its first lines out of view.
	hidden := scrolled(rows[g])
	var drawn []string
	if hidden {
		drawn = append([]string{""}, rows[g+1:end]...)
	} else {
		_, first, _ := strings.Cut(rows[g], "❯")
		drawn = append([]string{strings.TrimLeft(first, "\u00a0 ")}, rows[g+1:end]...)
	}
	lines := make([]string, len(drawn))
	for i, row := range drawn {
		line := csi.ReplaceAllString(spaced(strings.TrimRight(row, "\r")), "")
		if i > 0 {
			line = strings.TrimPrefix(line, "  ")
		}
		lines[i] = strings.TrimRight(line, " ")
	}
	lines[0] = strings.TrimSpace(lines[0])
	if hidden {
		lines[0] = "…"
	}
	text := strings.Join(lines, "\n")
	switch {
	case hidden:
		return InputTyped, text
	case text == "":
		return InputEmpty, "" // a box of blank rows holds their line breaks
	case faint(strings.Join(drawn, "\n")) && !strings.HasPrefix(text, "/"):
		return InputSuggestion, text
	}
	return InputTyped, text
}

// claudeSpan is Claude Code's box: the last ❯ row just under an edge, down
// to the edge that closes it, or that row alone when it is off screen. A
// draft too long for the box scrolls in it: the ❯ row goes out of view and
// the top edge says how many lines are above ("─── ↑ 6 more ───", 2.1.348),
// and the box opens on that edge.
func claudeSpan(rows []string) (g, end int) {
	g = -1
	for i, row := range rows {
		switch {
		case scrolled(row) && strings.Contains(row, "↑"):
			g = i
		case i > 0 && strings.Contains(row, "❯") && edge(rows[i-1]):
			g = i
		}
	}
	if g < 0 {
		return -1, 0
	}
	for j := g + 1; j < len(rows); j++ {
		if edge(rows[j]) || scrolled(rows[j]) {
			return g, j
		}
	}
	return g, g + 1
}

var scrolledEdge = regexp.MustCompile(`^─+ [↑↓] \d+ more ─+$`)

// scrolled says whether a row is the edge of a box scrolled past some of its
// lines, saying how many: ↑ above, ↓ below.
func scrolled(row string) bool {
	return scrolledEdge.MatchString(strings.TrimSpace(csi.ReplaceAllString(row, "")))
}

// edge says whether a row is the edge of a box: a rule from the screen's
// first column. A draft's own line of ──── stands indented, as the further
// lines of Claude Code's, Antigravity CLI's and Codex's drafts do.
func edge(row string) bool {
	return rule(row) && !strings.HasPrefix(sgr.ReplaceAllString(spaced(row), ""), " ")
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
// dim or a foreground colour, as the graphics stand at each stretch of it. A
// cursor move draws nothing.
func faint(row string) bool {
	var now, first rendition
	seen := false
	for rest := row; rest != ""; {
		text, seq := rest, ""
		if loc := csi.FindStringIndex(rest); loc != nil {
			text, seq, rest = rest[:loc[0]], rest[loc[0]:loc[1]], rest[loc[1]:]
		} else {
			rest = ""
		}
		if strings.TrimSpace(text) != "" {
			if seen && (now.dim != first.dim || now.fg != first.fg) {
				return false
			}
			first, seen = now, true
		}
		if strings.HasSuffix(seq, "m") {
			now.apply(seq)
		}
	}
	return seen && (first.dim || first.fg != "")
}

// rendition is the graphics a run of SGR sequences leaves set: dim, and the
// foreground and background colours, each "" for the terminal's own. A
// background is kept as the sequence that sets it, which Codex's box rows
// carry.
type rendition struct {
	dim    bool
	fg, bg string
}

// apply sets the graphics one SGR sequence names: a reset clears them, 22
// ends dim, 39 and 49 the colours, and a colour's own parameters (5;n or
// 2;r;g;b after 38, 48 or 58) are no codes of their own.
func (r *rendition) apply(seq string) {
	params := strings.Split(strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b["), "m"), ";")
	for i := 0; i < len(params); i++ {
		switch p := params[i]; {
		case p == "" || p == "0":
			*r = rendition{}
		case p == "2":
			r.dim = true
		case p == "22":
			r.dim = false
		case p == "39":
			r.fg = ""
		case p == "49":
			r.bg = ""
		case p == "38":
			n := colourParams(params, i)
			r.fg = strings.Join(params[i:min(i+1+n, len(params))], ";")
			i += n
		case p == "48":
			n := colourParams(params, i)
			r.bg = "\x1b[" + strings.Join(params[i:min(i+1+n, len(params))], ";") + "m"
			i += n
		case p == "58":
			i += colourParams(params, i)
		case len(p) == 2 && (p[0] == '3' || p[0] == '9') && p[1] >= '0' && p[1] <= '7':
			r.fg = p
		}
	}
}

// renditionOf is the graphics a run of a row's SGR sequences leaves set.
func renditionOf(run string) rendition {
	var r rendition
	for _, seq := range sgr.FindAllString(run, -1) {
		r.apply(seq)
	}
	return r
}

// dimmed says whether the graphics a run of SGR sequences leaves set make
// the text after it dim, as Codex draws its placeholder dim over a
// background colour.
func dimmed(run string) bool { return renditionOf(run).dim }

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
	below := rows[g+1 : codexEnd(rows, g, bg)]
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

// codexEnd is the row after Codex's box, which opens at row g: the draft's
// further lines run while the box's colour lasts, or up to the rule that
// closes a plain box; with no such rule on screen, the box is its first row.
func codexEnd(rows []string, g int, bg string) int {
	if g < 0 {
		return 0
	}
	end := g + 1
	for j := g + 1; j < len(rows); j++ {
		switch {
		case bg != "" && !strings.Contains(rows[j], bg):
			return end
		case bg != "":
			end = j + 1
		case edge(rows[j]):
			return j
		}
	}
	if bg == "" {
		return g + 1
	}
	return end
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
	r := renditionOf(row)
	return r.dim, r.bg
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
