package turn

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"os"
	"slices"
	"strings"
	"time"
)

// A Codex rollout row: {"timestamp", "type", "payload"}. Its turns are told
// by event_msg rows: task_started opens one, item_completed carries what it
// said (UserMessage, AgentMessage, ContextCompaction among them),
// task_complete and turn_aborted end it. The response_item rows repeat the
// model's own view of the same messages, injected context among them, and
// are not read.
type codexRow struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexPayload struct {
	Type        string `json:"type"`
	Version     string `json:"cli_version"`
	Cwd         string `json:"cwd"`
	TurnID      string `json:"turn_id"`
	Reason      string `json:"reason"`
	Message     string `json:"message"` // an error event's
	Last        string `json:"last_agent_message"`
	Attribution *struct {
		Trigger string `json:"turn_trigger"`
	} `json:"turn_attribution"`
	Git *struct {
		Branch string `json:"branch"`
	} `json:"git"`
	Item *struct {
		Type    string          `json:"type"`
		ID      string          `json:"id"`
		Content json.RawMessage `json:"content"`
	} `json:"item"`
}

func isCodexType(t string) bool {
	switch t {
	case "session_meta", "response_item", "event_msg", "turn_context", "world_state", "token_usage_record", "compacted", "inter_agent_communication_metadata":
		return true
	}
	return false
}

// codexTurn is what the turn being read has written so far.
type codexTurn struct {
	id         string
	seq        int
	at         time.Time
	attributed bool   // automatic compaction can precede the first UserMessage
	prompted   bool   // owns a prompt, possibly from before a restart
	said       *Entry // its newest AgentMessage
	ended      bool   // already answered
}

// CodexText is a message item's text: its content is strings, or parts with
// a text, of which only the text parts count (a skill or an image beside a
// prompt is no part of what was typed).
func CodexText(raw json.RawMessage) string {
	var strs []string
	if json.Unmarshal(raw, &strs) == nil {
		return strings.Join(strs, "\n")
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts)
	var texts []string
	for _, p := range parts {
		switch strings.ToLower(p.Type) {
		case "text", "input_text", "output_text":
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// codexSkills are the skills a prompt's parts say Codex resolved its
// $-mentions to.
func codexSkills(raw json.RawMessage) []string {
	var parts []struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	_ = json.Unmarshal(raw, &parts)
	var names []string
	for _, p := range parts {
		if p.Type == "skill" && p.Name != "" {
			names = append(names, p.Name)
		}
	}
	return names
}

func (f *Frontier) applyCodex(t *codexTurn, r codexRow, seq int) {
	var p codexPayload
	if json.Unmarshal(r.Payload, &p) != nil {
		return
	}
	at, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
	f.LastRow = strings.TrimSuffix(r.Type+"/"+p.Type, "/")
	switch r.Type {
	case "session_meta":
		if p.Cwd != "" {
			f.Dir = p.Cwd
		}
		if p.Version != "" {
			f.Version = p.Version
		}
		if p.Git != nil && p.Git.Branch != "" && p.Git.Branch != "HEAD" && !slices.Contains(f.Branches, p.Git.Branch) {
			f.Branches = append(f.Branches, p.Git.Branch)
		}
		return
	case "turn_context":
		if p.Cwd != "" {
			f.Dir = p.Cwd
		}
		return
	case "event_msg":
	default:
		return
	}
	switch p.Type {
	case "task_started":
		// A daemon restart aborts the old turn and continues its prompt
		// under a new id. Only the new turn's messages can answer it.
		recovering := p.Attribution != nil && p.Attribution.Trigger == "daemon_recovery" && t.prompted && !t.ended
		*t = codexTurn{id: p.TurnID, seq: seq, at: at, attributed: p.Attribution != nil, prompted: recovering}
		if recovering {
			f.Error, f.Interrupted = nil, false
		}
	case "item_completed":
		if p.Item == nil {
			return
		}
		switch p.Item.Type {
		case "UserMessage":
			text := strings.TrimSpace(CodexText(p.Item.Content))
			if text == "" {
				return
			}
			t.prompted = true
			f.turns++
			f.Prompts = append(f.Prompts, Prompt{ID: p.Item.ID, Seq: seq, At: at, Text: text, Known: true, Skills: codexSkills(p.Item.Content)})
			f.Error, f.Interrupted = nil, false
		case "AgentMessage":
			// What a turn says on its way is its reply so far; the turn is
			// answered only once it completes, which Codex writes.
			text := CodexText(p.Item.Content)
			if strings.TrimSpace(text) == "" {
				return
			}
			e := &Entry{ID: p.Item.ID, Seq: seq, At: at, Text: text, turn: f.turns}
			t.said, f.Reply = e, e
			f.Error, f.Interrupted = nil, false
		case "ContextCompaction":
			// Only a standalone /compact starts without attribution or a
			// prompt. A user turn can compact before its UserMessage.
			if t.attributed || t.prompted {
				return
			}
			t.prompted, t.ended = true, true
			f.turns++
			f.Prompts = append(f.Prompts, Prompt{ID: "turn:" + t.id, Seq: t.seq, At: t.at, Text: "/compact", Known: true})
			f.Last = &Entry{ID: p.Item.ID, Seq: seq, At: at, Text: "Context compacted", turn: f.turns, local: true}
			f.Error, f.Interrupted = nil, false
		}
	case "task_complete":
		// The turn is over: its answer is the last thing it said, or the
		// last message the event names, or nothing at all, which is this
		// turn's answer too: an earlier turn's reply is no word on its
		// prompt.
		if t.ended || !t.prompted {
			return
		}
		e := &Entry{ID: "turn:" + t.id, Seq: seq, At: at, Text: p.Last, turn: f.turns}
		if t.said != nil {
			e.ID, e.Text = t.said.ID, t.said.Text
		} else {
			f.Reply = e
		}
		f.Last = e
		t.ended = true
	case "turn_aborted":
		if len(f.Prompts) > 0 {
			f.Interrupted = true
		}
	case "error":
		f.Error = &APIError{At: at, Kind: "api_error", Text: strings.TrimSpace(p.Message)}
	}
}

// ReadHistory reads a Codex thread's history from its rollout and the
// continuations a rewind writes beside it, oldest first. Every row carries
// its place in the thread's history, its ordinal, numbered on without a gap
// within a file; a continuation goes on from its first row's place and
// replaces whatever the files before it hold from there on (a rewind to the
// first prompt starts at 0). A file whose first row names no place starts the
// history over, so a Codex that stops numbering its rows still reads as its
// newest file says; one with no whole first row yet says nothing.
func ReadHistory(paths []string) (Frontier, error) {
	cut := math.MaxInt // the place from which a later file replaces the history
	var kept [][]byte  // newest first
	for i := len(paths) - 1; i >= 0 && cut > 0; i-- {
		b, err := os.ReadFile(paths[i])
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return Frontier{}, err
		}
		start, ok := firstOrdinal(b)
		if !ok {
			continue
		}
		if cut > start {
			kept = append(kept, firstLines(b, cut-start))
		}
		cut = min(cut, start)
	}
	var readers []io.Reader
	for _, b := range slices.Backward(kept) {
		readers = append(readers, bytes.NewReader(b), strings.NewReader("\n"))
	}
	return Read(io.MultiReader(readers...))
}

// firstOrdinal is the place in the history b's first row holds: 0 when that
// row names none, false when b holds no whole first row.
func firstOrdinal(b []byte) (int, bool) {
	line, _, ok := bytes.Cut(b, []byte("\n"))
	var row struct {
		Ordinal int `json:"ordinal"`
	}
	if !ok || json.Unmarshal(line, &row) != nil {
		return 0, false
	}
	return row.Ordinal, true
}

// firstLines is the first n lines of b, their line breaks included.
func firstLines(b []byte, n int) []byte {
	end := 0
	for ; n > 0 && end < len(b); n-- {
		i := bytes.IndexByte(b[end:], '\n')
		if i < 0 {
			return b
		}
		end += i + 1
	}
	return b[:end]
}
