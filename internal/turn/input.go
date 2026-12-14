package turn

import (
	"regexp"
	"strings"
)

// InputKind is what a session's input box holds.
type InputKind string

const (
	InputEmpty      InputKind = "empty"
	InputSuggestion InputKind = "suggestion" // Claude Code's dimmed guess at the next prompt; typing replaces it
	InputTyped      InputKind = "typed"      // text someone typed and did not send
	InputUnknown    InputKind = "unknown"    // no prompt line on screen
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
	if glyph == "" {
		glyph = "❯"
	}
	line := ""
	found := false
	for row := range strings.SplitSeq(vt, "\n") {
		if glyph == ">" {
			plain := strings.TrimLeft(csi.ReplaceAllString(row, ""), " \t")
			if strings.HasPrefix(plain, ">") && (len(plain) == 1 || plain[1] == ' ' || plain[1] == '\r' || strings.Contains(row, "\x1b[1C")) {
				line, found = row, true
			}
			continue
		}
		if strings.Contains(row, glyph) {
			line, found = row, true
		}
	}
	if !found {
		return InputUnknown, ""
	}
	after := strings.SplitN(line, glyph, 2)[1]
	after = strings.TrimRight(strings.TrimLeft(after, "\u00a0 "), "\r")
	plain := strings.TrimSpace(csi.ReplaceAllString(after, ""))
	if plain == "" || strings.Trim(plain, "─") == "" {
		return InputEmpty, ""
	}
	if dimmed(leadingSGR.FindString(after)) {
		return InputSuggestion, plain
	}
	return InputTyped, plain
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
				if i+1 < len(params) && params[i+1] == "5" {
					i += 2
				} else if i+1 < len(params) && params[i+1] == "2" {
					i += 4
				}
			}
		}
	}
	return dim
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
