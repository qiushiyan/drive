package turn

import (
	"fmt"
	"strings"
	"time"
)

type agyRow struct {
	StepIndex *int   `json:"step_index"`
	Source    string `json:"source"`
	Type      string `json:"type"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at"`
	Content   string `json:"content"`
}

func isAgyType(t string) bool {
	switch t {
	case "USER_INPUT", "PLANNER_RESPONSE", "GENERIC", "SYSTEM_MESSAGE", "ERROR_MESSAGE", "CHECKPOINT":
		return true
	}
	return false
}

// stripAgyUserRequest extracts the user's actual prompt text from agy's
// <USER_REQUEST>...</USER_REQUEST> wrapper (dropping trailing
// <ADDITIONAL_METADATA>...</ADDITIONAL_METADATA>).
func stripAgyUserRequest(raw string) string {
	s := raw
	if _, after, ok := strings.Cut(s, "<USER_REQUEST>"); ok {
		s = after
		if before, _, ok := strings.Cut(s, "</USER_REQUEST>"); ok {
			s = before
		}
	}
	return strings.TrimSpace(s)
}

func (f *Frontier) applyAgy(r agyRow, fallbackSeq int) {
	at, _ := time.Parse(time.RFC3339Nano, r.CreatedAt)
	seq := fallbackSeq
	id := fmt.Sprintf("line:%d", fallbackSeq)
	if r.StepIndex != nil && *r.StepIndex >= 0 {
		seq = *r.StepIndex + 1
		id = fmt.Sprintf("step:%d", *r.StepIndex)
	}
	switch r.Type {
	case "USER_INPUT":
		text := stripAgyUserRequest(r.Content)
		if text == "" {
			return
		}
		f.turns++
		f.Prompts = append(f.Prompts, Prompt{
			ID:    id,
			Seq:   seq,
			At:    at,
			Text:  text,
			Known: true,
		})
		f.Error, f.Interrupted = nil, false
	case "PLANNER_RESPONSE":
		if r.Status == "ERROR" {
			f.Error = &APIError{At: at, Kind: "api_error", Text: strings.TrimSpace(r.Content)}
			return
		}
		// Tool-calling steps have empty content; only a step carrying visible
		// assistant text marks the turn answered so an Esc-interrupted tool
		// turn leaves Answered() false and reads as Interrupted.
		if strings.TrimSpace(r.Content) == "" {
			return
		}
		entry := &Entry{ID: id, Seq: seq, At: at, Text: r.Content, turn: f.turns}
		f.Reply = entry
		f.Last = entry
		f.Error, f.Interrupted = nil, false
	case "ERROR_MESSAGE":
		f.Error = &APIError{At: at, Kind: "api_error", Text: strings.TrimSpace(r.Content)}
	}
}
