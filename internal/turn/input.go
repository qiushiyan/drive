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
var leadingSGR = regexp.MustCompile(`^(?:\x1b\[[0-9;]*m)*`)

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
	if strings.Contains(leadingSGR.FindString(after), "\x1b[2m") {
		return InputSuggestion, plain
	}
	return InputTyped, plain
}
