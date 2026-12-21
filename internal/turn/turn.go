// Package turn reads where a coding-agent session's turn stands from its
// transcript (Claude Code's JSONL, Antigravity CLI's transcript_full.jsonl or
// a Codex rollout): the prompts it took, the newest still queued, its newest
// reply, an API error that ended the turn, and a tool call it waits on. It is
// pure: a path or bytes in, facts out.
package turn

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Prompt is one prompt the session received.
type Prompt struct {
	ID     string
	First  string // the id its first row had, when Claude Code wrote it twice, as it does a /compact; "" otherwise
	Seq    int    // 1-based sequence order in the transcript (0 when unset)
	At     time.Time
	Text   string
	Known  bool // false for a line Claude Code queued without its text: a slash command typed while busy, most often
	Queued bool // typed while the session worked and not taken yet
	// Skills are the skills Codex resolved the prompt's $-mentions to.
	Skills []string
}

// Entry is one assistant entry.
type Entry struct {
	ID   string
	Seq  int // 1-based sequence order in the transcript (0 when unset)
	At   time.Time
	Text string
	turn int // which turn wrote it, by the rows that start one
	// local says it is a local command's output with its markup gone, as
	// a Codex compaction's answer is written.
	local bool
}

// APIError is an API failure that ended the turn after the newest prompt.
type APIError struct {
	At   time.Time
	Kind string // "authentication_failed", "rate_limit", …
	Text string // what the session showed, such as "Login expired · Please run /login"
	// Limit is the account's usage limit, which takes no step from any
	// session of that account until it lifts, at Resets when the row says.
	Limit  bool
	Resets time.Time
}

// ToolCall is a tool call the session has made and not received a result for.
type ToolCall struct {
	ID    string
	Name  string
	Input string // the command for Bash, else the input as JSON
}

// Frontier is where the session's conversation stands.
type Frontier struct {
	Prompts     []Prompt  // taken, oldest first
	Queued      *Prompt   // the newest line typed while busy and not taken yet; more may wait before it
	Reply       *Entry    // newest assistant text
	Last        *Entry    // newest answer of any kind: assistant text, tool call, API error, a local command's output
	Error       *APIError // an API error after the newest prompt
	Pending     *ToolCall
	Interrupted bool // the newest prompt's turn was interrupted, a denied prompt included, and nothing followed
	// Branches are the git branches the session worked on, each once, the
	// one it was on most recently last: a session that built in a worktree
	// and went back to merge names its branch, then the trunk.
	Branches []string
	// Dir is the directory the transcript last records the session in: the
	// newest row's cwd, or the folder a relocated row names, which a /cd or a
	// resume writes. "" when no row says.
	Dir string
	// Version and LastRow are, for a Codex rollout, the Codex version that
	// wrote it and the last row read there, by type: what to compare
	// against when a later Codex writes what this reader does not read.
	Version, LastRow string
	turns            int // started so far
}

// Clone is f sharing nothing with f, so a reader may change what it holds.
func (f Frontier) Clone() Frontier {
	f.Prompts, f.Branches = slices.Clone(f.Prompts), slices.Clone(f.Branches)
	f.Queued, f.Reply, f.Last = copyOf(f.Queued), copyOf(f.Reply), copyOf(f.Last)
	f.Error, f.Pending = copyOf(f.Error), copyOf(f.Pending)
	return f
}

func copyOf[T any](p *T) *T {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// Newest is the newest prompt the session received, queued or taken.
func (f Frontier) Newest() *Prompt {
	if f.Queued != nil {
		return f.Queued
	}
	if n := len(f.Prompts); n > 0 {
		return &f.Prompts[n-1]
	}
	return nil
}

// Answer is the newest answer as a reader is shown it: the newest reply, or
// a local command's output when that came after it, as /compact answers.
// Local says it is such an output.
func (f Frontier) Answer() (e *Entry, local bool) {
	if f.Last != nil && (f.Reply == nil || afterEntry(f.Last, f.Reply)) {
		if f.Last.local {
			return f.Last, true
		}
		if out, ok := localOutput(f.Last.Text); ok {
			return &Entry{ID: f.Last.ID, Seq: f.Last.Seq, At: f.Last.At, Text: out, turn: f.Last.turn}, true
		}
	}
	return f.Reply, false
}

func afterEntry(a, b *Entry) bool {
	if a.Seq > 0 && b.Seq > 0 {
		return a.Seq > b.Seq
	}
	return a.At.After(b.At)
}

// TurnAnswer is the answer the newest turn itself wrote, nil when the newest
// is an earlier turn's: one interrupted, stopped on a prompt or failed before
// it wrote a word leaves that earlier one newest.
func (f Frontier) TurnAnswer() (e *Entry, local bool) {
	e, local = f.Answer()
	if e == nil || e.turn != f.turns {
		return nil, false
	}
	return e, local
}

var localTags = regexp.MustCompile(`</?local-command-std(out|err)>|\x1b\[[0-9;]*m`)

func localOutput(text string) (string, bool) {
	t := strings.TrimSpace(text)
	if !strings.HasPrefix(t, "<local-command-stdout>") && !strings.HasPrefix(t, "<local-command-stderr>") {
		return "", false
	}
	return strings.TrimSpace(localTags.ReplaceAllString(t, "")), true
}

// Answered says whether the newest prompt's turn is over: an answer came
// after it, or it was interrupted. Sequence order wins over clock time when
// recorded, since harnesses with 1-second timestamps write a prompt and its
// first step in the same second.
func (f Frontier) Answered() bool {
	p := f.Newest()
	if p == nil {
		return true
	}
	if p.Queued {
		return false
	}
	if f.Interrupted {
		return true
	}
	if f.Last == nil {
		return false
	}
	if f.Last.Seq > 0 && p.Seq > 0 {
		return f.Last.Seq > p.Seq
	}
	return !f.Last.At.Before(p.At)
}

var (
	commandName = regexp.MustCompile(`<command-name>(/[^<]*)</command-name>`)
	commandArgs = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
)

// Prompts Claude Code writes under the user role that nobody typed.
var notTyped = []string{"<local-command-stdout>", "<local-command-stderr>", "<local-command-caveat>",
	"<task-notification>", "<system-reminder>"}

// commandOf is the slash command text records as markup, "" when it is none.
func commandOf(text string) string {
	if name := commandName.FindStringSubmatch(text); name != nil {
		return name[1]
	}
	return ""
}

// AsTyped gives a slash command recorded as markup back as it was typed.
func AsTyped(text string) string {
	name := commandName.FindStringSubmatch(text)
	if name == nil {
		return text
	}
	args := ""
	if a := commandArgs.FindStringSubmatch(text); a != nil {
		args = strings.TrimSpace(a[1])
	}
	return strings.TrimSpace(name[1] + " " + args)
}

// lenient takes JSON as a harness writes it: half a surrogate pair, or a name
// given twice, in what a tool printed costs no row.
var lenient = json.JoinOptions(jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true))

func decode(raw []byte, v any) error { return json.Unmarshal(raw, v, lenient) }

// decodeList decodes each element of a list. One whose fields have a type this
// reader does not know keeps what it read of it, and costs no other element.
func decodeList[T any](raw jsontext.Value) []T {
	var all []T
	if decode(raw, &all) == nil {
		return all
	}
	var each []jsontext.Value
	_ = decode(raw, &each)
	all = make([]T, len(each))
	for i, e := range each {
		_ = decode(e, &all[i])
	}
	return all
}

// row is a line of a Claude Code transcript or a Codex rollout. Its raw values
// hold until the next line is read.
type row struct {
	Type             string `json:"type"`
	Subtype          string `json:"subtype"`
	UUID             string `json:"uuid"`
	Timestamp        string `json:"timestamp"`
	IsMeta           bool   `json:"isMeta"`
	IsCompactSummary bool   `json:"isCompactSummary"`
	IsAPIError       bool   `json:"isApiErrorMessage"`
	Error            string `json:"error"`
	APIError         string `json:"apiError"` // "usage_limit_reached" for an account's limit
	APIErrorParams   *struct {
		RateLimitInfo struct {
			ResetsAt int64 `json:"resetsAt"` // Unix seconds
		} `json:"rate_limit_info"`
	} `json:"apiErrorParams"`
	Origin *struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	CommandRun *struct {
		Command string `json:"command"`
	} `json:"commandRun"` // on a local command's output: the command, without its slash
	Message    message        `json:"message"`
	Operation  string         `json:"operation"`
	Reason     string         `json:"reason"`
	Content    jsontext.Value `json:"content"`
	Attachment jsontext.Value `json:"attachment"`
	GitBranch  string         `json:"gitBranch"`
	Cwd        string         `json:"cwd"`
	Relocated  string         `json:"relocatedCwd"`
	Payload    jsontext.Value `json:"payload"` // a Codex row's whole content (codexPayload)
}

type message struct {
	Model   string         `json:"model"`
	Content jsontext.Value `json:"content"`
}

// reset clears a row for the next line and keeps the room of its raw values,
// which hold most of a transcript's bytes.
func (r *row) reset() {
	*r = row{Message: message{Content: r.Message.Content[:0]}, Content: r.Content[:0], Attachment: r.Attachment[:0], Payload: r.Payload[:0]}
}

type block struct {
	Type      string         `json:"type"`
	Text      string         `json:"text"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Input     jsontext.Value `json:"input"`
	ToolUseID string         `json:"tool_use_id"`
}

func (r row) at() time.Time {
	t, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
	return t
}

// text is a queue operation's or a system row's own content; ok is false
// when it has none.
func (r row) text() (s string, ok bool) {
	if len(r.Content) == 0 || string(r.Content) == "null" {
		return "", false
	}
	return s, decode(r.Content, &s) == nil
}

func (r row) human() bool { return r.Origin == nil || r.Origin.Kind == "" || r.Origin.Kind == "human" }

func (r row) blocks() []block {
	if len(r.Message.Content) == 0 {
		return nil
	}
	var s string
	if decode(r.Message.Content, &s) == nil {
		return []block{{Type: "text", Text: s}}
	}
	return decodeList[block](r.Message.Content)
}

func typed(text string) bool {
	t := strings.TrimLeft(text, " \t\n")
	for _, p := range notTyped {
		if strings.HasPrefix(t, p) {
			return false
		}
	}
	return text != ""
}

// ReadFile reads a transcript; a missing file is a session that has taken no prompt yet.
func ReadFile(path string) (Frontier, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return Frontier{}, nil
	}
	if err != nil {
		return Frontier{}, err
	}
	defer f.Close()
	return Read(f)
}

// Read reads a transcript stream.
func Read(r io.Reader) (Frontier, error) {
	var f Frontier
	var q queue
	pending := map[string]ToolCall{}
	var order []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	seq := 0
	var codex codexTurn
	var e row
	for sc.Scan() {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		e.reset()
		if decode(line, &e) != nil {
			continue
		}
		seq++
		if isAgyType(e.Type) {
			var ar agyRow
			if decode(line, &ar) == nil {
				f.applyAgy(ar, seq)
			}
			continue
		}
		if isCodexType(e.Type) {
			f.applyCodex(&codex, e, seq)
			continue
		}
		if e.Relocated != "" {
			f.Dir = e.Relocated
		} else if e.Cwd != "" {
			f.Dir = e.Cwd
		}
		if b := e.GitBranch; b != "" && b != "HEAD" && (len(f.Branches) == 0 || f.Branches[len(f.Branches)-1] != b) {
			f.Branches = append(slices.DeleteFunc(f.Branches, func(x string) bool { return x == b }), b)
		}
		switch e.Type {
		case "assistant":
			var texts []string
			for _, b := range e.blocks() {
				switch b.Type {
				case "text":
					if strings.TrimSpace(b.Text) != "" {
						texts = append(texts, b.Text)
					}
				case "tool_use":
					pending[b.ID] = ToolCall{ID: b.ID, Name: b.Name, Input: toolInput(b.Input)}
					order = append(order, b.ID)
				}
			}
			entry := &Entry{ID: e.UUID, Seq: seq, At: e.at(), Text: strings.Join(texts, "\n"), turn: f.turns}
			if e.Message.Model == "<synthetic>" && entry.Text == "No response requested." {
				// Claude Code writes this on resuming a session whose turn its
				// process ended mid-way, as a Rex restart ends it: the turn was
				// cut short, and nothing answered it (2.1.312).
				f.Interrupted = true
				continue
			}
			// Whatever ended the turn before, the session has moved on since.
			f.Last, f.Interrupted = entry, false
			if e.IsAPIError {
				kind := e.Error
				if kind == "" {
					kind = "api_error"
				}
				f.Error = &APIError{At: e.at(), Kind: kind, Text: entry.Text, Limit: e.APIError == "usage_limit_reached"}
				if p := e.APIErrorParams; f.Error.Limit && p != nil && p.RateLimitInfo.ResetsAt > 0 {
					f.Error.Resets = time.Unix(p.RateLimitInfo.ResetsAt, 0)
				}
				continue
			}
			f.Error = nil
			if len(texts) > 0 {
				f.Reply = entry
			}
		case "user":
			var texts []string
			for _, b := range e.blocks() {
				switch b.Type {
				case "tool_result":
					delete(pending, b.ToolUseID)
				case "text":
					texts = append(texts, b.Text)
				}
			}
			text := strings.Join(texts, "\n")
			if strings.HasPrefix(text, "[Request interrupted by user") {
				f.Interrupted = true
				continue
			}
			if strings.HasPrefix(strings.TrimLeft(text, " \t\n"), "<local-command-stdout>") {
				// A local command such as /compact answers with its output, not an assistant entry.
				f.Last = &Entry{ID: e.UUID, Seq: seq, At: e.at(), Text: text, turn: f.turns}
				continue
			}
			if e.human() && !e.IsMeta && !e.IsCompactSummary && typed(text) {
				f.turns++
				f.take(Prompt{ID: e.UUID, Seq: seq, At: e.at(), Text: AsTyped(text), Known: true}, &q)
			} else if !e.human() && text != "" || strings.HasPrefix(text, "<task-notification>") {
				// A task notification, which an older Claude Code records
				// without its origin, or another session's message.
				f.turns++
				if !e.human() && !e.IsMeta {
					q.started()
				}
			}
		case "system":
			text, _ := e.text()
			switch e.Subtype {
			case "local_command":
				// Some local commands record themselves and their output as
				// system rows: /clear's output, a refused /compact's, and /cd
				// or /wt whole. A /cd that moved the session is neither prompt
				// nor answer, whoever ran it: it starts no turn, and the
				// relocated row says where the session now stands. The worktree
				// mod runs one once a turn that made a worktree ends, and the
				// reply before it is still what the turn answered.
				switch {
				case strings.HasPrefix(strings.TrimLeft(text, " \t\n"), "<command-name>"):
					if commandOf(text) == "/cd" {
						q.started() // the mod's passes through the queue
						continue
					}
					f.turns++
					f.take(Prompt{ID: e.UUID, Seq: seq, At: e.at(), Text: AsTyped(text), Known: true}, &q)
				case e.CommandRun != nil && e.CommandRun.Command == "cd":
				default:
					f.Last = &Entry{ID: e.UUID, Seq: seq, At: e.at(), Text: text, turn: f.turns}
				}
			case "scheduled_task_fire":
				q.started() // a /loop or scheduled prompt starts a turn
				f.turns++
			case "informational":
				if n := releasedRow(text); n > 0 {
					q.release(n, e.at())
				}
			}
		case "queue-operation":
			content, _ := e.text()
			switch e.Operation {
			case "enqueue":
				q.enqueue(e)
			case "dequeue":
				q.dequeue()
			case "remove":
				q.remove(content, e.Reason == "absorbed_mid_turn")
			case "popAll":
				q.popAll()
			}
		case "attachment":
			// What a running turn absorbed from the queue: the turn goes on.
			var a struct {
				Type   string         `json:"type"`
				Prompt jsontext.Value `json:"prompt"`
				Origin *struct {
					Kind string `json:"kind"`
				} `json:"origin"`
			}
			if decode(e.Attachment, &a) != nil || a.Type != "queued_command" {
				continue
			}
			var text string
			_ = decode(a.Prompt, &text)
			if (a.Origin == nil || a.Origin.Kind == "" || a.Origin.Kind == "human") && typed(text) {
				f.take(Prompt{ID: e.UUID, Seq: seq, At: e.at(), Text: text, Known: true}, &q)
			} else {
				q.started() // a task notification or another session's message
			}
		}
	}
	f.Queued = q.newest()
	for _, o := range slices.Backward(order) {
		if c, ok := pending[o]; ok {
			f.Pending = &c
			break
		}
	}
	return f, sc.Err()
}

func (f *Frontier) take(p Prompt, q *queue) {
	// A typed /compact is recorded as text, then as markup once it ends: one prompt.
	if n := len(f.Prompts); n > 0 && f.Prompts[n-1].Text == p.Text && strings.HasPrefix(p.Text, "/") {
		p.First = cmp.Or(f.Prompts[n-1].First, f.Prompts[n-1].ID)
		f.Prompts[n-1] = p
	} else {
		f.Prompts = append(f.Prompts, p)
		q.taken()
	}
	f.Error, f.Interrupted = nil, false
}

func toolInput(raw jsontext.Value) string {
	var bash struct {
		Command string `json:"command"`
	}
	if decode(raw, &bash) == nil && bash.Command != "" {
		return bash.Command
	}
	_ = raw.Indent(jsontext.WithIndent(" "))
	return string(raw)
}
