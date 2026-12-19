package turn

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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
	Type    string `json:"type"`
	Version string `json:"cli_version"`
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
	prompted bool   // a UserMessage opened it
	said     *Entry // its newest AgentMessage
	ended    bool   // a compaction answered it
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
		*t = codexTurn{id: p.TurnID, seq: seq, at: at}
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
			if t.prompted {
				return // compacted to go on with a prompt's turn: no turn of its own
			}
			// A typed /compact is a turn no UserMessage opened: the line it
			// was typed as, answered by the compaction, as Claude Code's is.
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
// continuations a rewind writes beside it, oldest first: each continuation
// keeps the first end_ordinal_exclusive rows of the history before it (its
// session_meta's history_base) and goes on from there, as Codex 0.177.4
// wrote one after a turn was edited (5378 rows of 5386 kept). A rewind to
// the first prompt keeps nothing, and Codex 0.179.0 writes it with no
// history_base. One path is one file read whole.
func ReadHistory(paths []string) (Frontier, error) {
	type segment struct {
		path  string
		lines int // -1 for all of it
	}
	var segs []segment
	for i, p := range paths {
		if i > 0 {
			keep, ok := historyBase(p)
			if !ok {
				return Frontier{}, fmt.Errorf("%s names no history it continues", p)
			}
			// Cut the history before it to the rows it keeps.
			var kept []segment
			for _, s := range segs {
				if keep == 0 {
					break
				}
				n := s.lines
				if n < 0 {
					c, err := countLines(s.path)
					if err != nil {
						return Frontier{}, err
					}
					n = c
				}
				if n >= keep {
					kept = append(kept, segment{s.path, keep})
					keep = 0
					break
				}
				kept = append(kept, segment{s.path, n})
				keep -= n
			}
			segs = kept
		}
		segs = append(segs, segment{p, -1})
	}
	var readers []io.Reader
	for _, s := range segs {
		f, err := os.Open(s.path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return Frontier{}, err
		}
		defer f.Close()
		if s.lines < 0 {
			readers = append(readers, f, strings.NewReader("\n"))
			continue
		}
		b, err := firstLines(f, s.lines)
		if err != nil {
			return Frontier{}, err
		}
		readers = append(readers, bytes.NewReader(b), strings.NewReader("\n"))
	}
	return Read(io.MultiReader(readers...))
}

// historyBase is how many rows of the history before it a continuation
// keeps, from its first row: none when its session_meta names no base.
func historyBase(path string) (int, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	line, err := bufio.NewReaderSize(f, 64<<10).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return 0, false
	}
	var row struct {
		Type    string `json:"type"`
		Payload struct {
			HistoryBase *struct {
				End *int `json:"end_ordinal_exclusive"`
			} `json:"history_base"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil || row.Type != "session_meta" {
		return 0, false
	}
	if row.Payload.HistoryBase == nil {
		return 0, true
	}
	if row.Payload.HistoryBase.End == nil {
		return 0, false
	}
	return *row.Payload.HistoryBase.End, true
}

func countLines(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n := 0
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		_, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			continue
		}
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		n++
	}
}

// firstLines is the first n lines of r, their line breaks included.
func firstLines(r io.Reader, n int) ([]byte, error) {
	var out bytes.Buffer
	br := bufio.NewReaderSize(r, 1<<20)
	for range n {
		line, err := br.ReadBytes('\n')
		out.Write(line)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return out.Bytes(), nil
}
