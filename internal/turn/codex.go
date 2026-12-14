package turn

import (
	"encoding/json"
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
	Type    string `json:"type"`
	Cwd     string `json:"cwd"`
	TurnID  string `json:"turn_id"`
	Reason  string `json:"reason"`
	Message string `json:"message"` // an error event's
	Last    string `json:"last_agent_message"`
	Git     *struct {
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
	id       string
	seq      int
	at       time.Time
	prompted bool // a UserMessage opened it
	answered bool // an AgentMessage came in it
}

// codexText is a message item's text: its content is strings, or parts with
// a text, of which only the text parts count (a skill or an image beside a
// prompt is no part of what was typed).
func codexText(raw json.RawMessage) string {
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

func (f *Frontier) applyCodex(t *codexTurn, r codexRow, seq int) {
	var p codexPayload
	if json.Unmarshal(r.Payload, &p) != nil {
		return
	}
	at, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
	switch r.Type {
	case "session_meta":
		if p.Cwd != "" {
			f.Dir = p.Cwd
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
		*t = codexTurn{id: p.TurnID, seq: seq, at: at}
	case "item_completed":
		if p.Item == nil {
			return
		}
		switch p.Item.Type {
		case "UserMessage":
			text := strings.TrimSpace(codexText(p.Item.Content))
			if text == "" {
				return
			}
			t.prompted = true
			f.turns++
			f.Prompts = append(f.Prompts, Prompt{ID: p.Item.ID, Seq: seq, At: at, Text: text, Known: true})
			f.Error, f.Interrupted = nil, false
		case "AgentMessage":
			text := codexText(p.Item.Content)
			if strings.TrimSpace(text) == "" {
				return
			}
			t.answered = true
			e := &Entry{ID: p.Item.ID, Seq: seq, At: at, Text: text, turn: f.turns}
			f.Reply, f.Last = e, e
			f.Error, f.Interrupted = nil, false
		case "ContextCompaction":
			if t.prompted {
				return // compacted to go on with a prompt's turn: no turn of its own
			}
			// A typed /compact is a turn no UserMessage opened: the line it
			// was typed as, answered by the compaction, as Claude Code's is.
			t.prompted, t.answered = true, true
			f.turns++
			f.Prompts = append(f.Prompts, Prompt{ID: "turn:" + t.id, Seq: t.seq, At: t.at, Text: "/compact", Known: true})
			f.Last = &Entry{ID: p.Item.ID, Seq: seq, At: at, Text: "Context compacted", turn: f.turns, local: true}
			f.Error, f.Interrupted = nil, false
		}
	case "task_complete":
		// A turn that wrote no message of its own still ended: its last
		// message, when it names one, else an empty answer, so the turn
		// reads over.
		if t.answered || !t.prompted {
			return
		}
		e := &Entry{ID: "turn:" + t.id, Seq: seq, At: at, Text: p.Last, turn: f.turns}
		if strings.TrimSpace(p.Last) != "" {
			f.Reply = e
		}
		f.Last = e
	case "turn_aborted":
		if len(f.Prompts) > 0 {
			f.Interrupted = true
		}
	case "error":
		f.Error = &APIError{At: at, Kind: "api_error", Text: strings.TrimSpace(p.Message)}
	}
}
