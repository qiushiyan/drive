// Package testkit is a fake world for drive's tests: blocks in a fake Rex
// whose Claude Code sessions write real transcript files in a temporary
// directory and keep a registry status, and behave as the real ones were
// seen to. The registry moves the moment the session does; Rex moves only
// when a hook would fire, so it lags a permission prompt by seconds, reads
// blocked through an approved command until its PostToolUse, reads done
// through a queued turn, hears nothing of a /compact, a deny or an
// interrupt, and can be told of a held message the session does not show.
// Its server can be down, when every call fails and none starts it, and can
// restart, ending every block and Rex session; a session resumed after its
// turn was cut short there finds "No response requested." in its place.
// A slash command typed while busy is queued without its text, one behind
// spaces is words, an expired login answers with an API error and no Stop,
// typing can lose a line's head, which comes back as a line break, a
// prompt draws its options behind the ❯ the input box uses, and a session
// a file tells to run a skill that starts only when typed cannot start it.
package testkit

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/rex"
	"github.com/qiushiyan/drive/internal/session"
)

// World is the fake Rex and the fake machine under it.
type World struct {
	T    testing.TB
	Root string

	Clock *Clock

	mu      sync.Mutex
	blocks  map[string]*Claude
	order   []string
	nextPID int
	seq     int
	// OnOpen configures a session as Rex opens it.
	OnOpen func(c *Claude)
	// OnCapture runs once, the next time a screen is captured: another
	// driver acting between a driver's read and its action.
	OnCapture func()
	// NoStart names the labels whose launch leaves a shell where Claude Code
	// should run, as a launcher that fails does: the block opens, and no
	// session ever registers in it.
	NoStart map[string]bool
	// StatusFails and KeyFails make the next reads of Rex's records, or key
	// presses, fail, as a busy Rex server sometimes does.
	StatusFails int
	KeyFails    int
	// CaptureFails makes the next screen captures fail, as while Rex is busy;
	// TypeFails, the next typing.
	CaptureFails int
	TypeFails    int
	// BlocksFail makes the next listings of Rex's blocks fail, as they do
	// while the Rex server is down.
	BlocksFail int
	// Down counts the next calls to Rex that find its server not running, as
	// while it restarts: each fails, and none starts it.
	Down int
	// Listings counts the listings of Rex's blocks asked for: each is a rex
	// command per Rex session and more.
	Listings int
	sessions map[string]int  // Rex sessions by label, how many have it: Rex lets two share one
	cut      map[string]bool // sessions whose turn a restart cut short, by id
	closed   []*Claude       // sessions whose blocks were closed: their transcripts remain
	// Primary is the name the owner's shell gives the primary account's
	// launcher: x-<Primary> starts a session under ~/.claude, which its
	// session reports as account "primary".
	Primary string

	entries atomic.Int64 // transcript entries written: uuid's counter
}

// New makes a world under a temporary directory.
func New(t testing.TB) *World {
	return &World{T: t, Root: t.TempDir(), Clock: NewClock(), blocks: map[string]*Claude{}, nextPID: 1000}
}

func (w *World) now() time.Time { return w.Clock.Now() }

// Claude is one fake Claude Code session in a block.
type Claude struct {
	w       *World
	Block   string
	Label   string
	Harness string // "" / "claude", "agy" or "codex"
	PID     int
	SID     string
	Config  string
	Cwd     string
	State   string
	Kind    string
	Msg     string
	Updated time.Time
	Running bool
	Rex     string // the Rex session its block is in
	Tab     string // the name its tab has
	Model   string // the model its launch line named; "" is the owner's default
	Effort  string // the effort level its launch line named; "" is the owner's settings
	Front   string // the program in front of the block's shell, when Claude Code is not
	// What Claude Code's own registry says: idle, busy or waiting. It moves
	// the moment the session does; Rex moves only when a hook fires.
	Activity   string
	WaitingFor string
	ActivityAt time.Time
	ProcStart  string // as ps prints lstart in UTC

	Input      string // typed into the box, not sent
	folded     string // the long text Input shows as foldedMark
	Suggestion string // Claude Code's example or guess at the next prompt, drawn grey
	// Vim is the account's vim editor mode, as VimMode sets it. Escape on an
	// idle box puts it in NORMAL mode, where typed letters are commands up
	// to the first that inserts; i returns to INSERT, the status line says
	// which, and ctrl+u deletes only what stands before the cursor (as seen
	// live, 2.1.312).
	Vim, Normal bool
	// HideMode leaves INSERT off the status line while the box is in INSERT
	// mode: a step arrived as "iGo with option C" three times in one session
	// (2026-11-15), the i typed to leave a NORMAL mode the box was not in.
	HideMode bool
	// Smear is text the screen shows on the box's line that the box does not
	// hold: cells a redraw skipped, such as the end of a line sent earlier or
	// a terminal sequence's tail ("?2026l"). No key removes it; Claude Code's
	// redraw (ctrl+l) does (2026-11-14, three sessions).
	Smear   string
	AtStart bool // the cursor stands at the start of the box's line
	// Screen, when set, is what the block shows in place of the input box,
	// such as a full-screen view drawn over it: no ❯ line.
	Screen    string
	DropHead  int  // characters the next typing loses
	LoseEnter bool // Enter does not reach the session: the line stays in the box
	// WriteLag is how long a prompt it takes needs to reach the transcript,
	// and its turn to start answering: the registry reads busy at once, and
	// the row lands about 0.13 s later (2.1.357).
	WriteLag time.Duration
	// RedrawLag is how long the box takes to show what was typed into it:
	// until then the screen draws the box as it was (Claude Code redraws a
	// moment after a key).
	RedrawLag time.Duration
	drawn     struct {
		input, suggestion string
		until             time.Time
	}
	// TypeGate, when set, holds every Type until it is closed: a send caught mid-delivery.
	TypeGate chan struct{}
	Shells   []session.Shell // background jobs it left running

	tool   string   // the tool call a permission prompt asks about
	stale  bool     // the turn ended without a hook firing, so Rex's record is old
	queue  []string // prompts typed while busy, oldest first; "" for a slash command
	turnID string   // the Codex turn running or last run
	// firstPrompt is a Codex thread's first prompt, which binds it, and
	// firstAt when it came.
	firstPrompt string
	firstAt     time.Time
	// CompactBeforePrompt makes Codex compact before recording its next UserMessage.
	CompactBeforePrompt bool
	// Untellable makes a Codex TUI's thread one timing cannot tell from
	// another TUI's, as two started together in one directory are.
	Untellable bool
	// Notice is a line Codex shows above its composer, such as its word on a
	// command it does not have.
	Notice string
	// Tinted draws a Codex composer in a background colour of its own,
	// which Codex does when the terminal tells it its colours.
	Tinted bool
	// FooterSays, when set, is the vim mode a Codex footer shows whatever
	// mode its composer is in: a footer drawn mid-change.
	FooterSays string
	// Terminals is how many background terminals a Codex TUI's thread
	// runs, which its status line counts: an interrupted command runs on
	// as one until it ends (0.177.4).
	Terminals int
	// SlowTool keeps an approved tool call running until ToolDone: Rex
	// hears nothing until its PostToolUse, so it reads blocked meanwhile.
	SlowTool bool
	running  bool // an approved slow tool call runs
	// SlowCompact leaves a typed /compact running until Compacted.
	SlowCompact bool
	crashed     bool      // the process is gone; Rex was never told
	started     time.Time // when a codex TUI started, which its thread's id says
	drawsAt     time.Time // when a codex TUI draws its composer: Rex reads it idle a moment before

	// Reply decides what a taken prompt does. The default answers "ok" and
	// ends the turn, or says it cannot start a skill that starts only when
	// typed, when a file tells it to (Skill).
	Reply func(c *Claude, prompt string)

	Typed     []string
	Keys      []string
	limitMenu bool            // the menu a usage limit shows, which Enter or Escape stops
	typedOnly map[string]bool // its project's skills that start only when typed
}

// Skill checks a skill into the session's project, <cwd>/.claude/skills. One
// that starts only when typed sets disable-model-invocation: its line typed
// starts it, and the model cannot, so a session a file tells to run it says
// so and runs nothing (seen live: /strategic-review, planlab's
// /pl-loopy-handoff-distill).
func (c *Claude) Skill(name string, typedOnly bool) {
	front := "---\nname: " + name + "\n"
	if typedOnly {
		front += "disable-model-invocation: true\n"
	}
	dir := filepath.Join(c.Cwd, ".claude", "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		c.w.T.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(front+"---\nbody\n"), 0o644); err != nil {
		c.w.T.Fatal(err)
	}
	c.Edit(func(c *Claude) {
		if c.typedOnly == nil {
			c.typedOnly = map[string]bool{}
		}
		c.typedOnly[name] = typedOnly
	})
}

// A prompt that is one file: its @-mention, which attaches it, or the line
// that asks for it to be read.
var filePrompt = regexp.MustCompile(`^(?:@(/\S+)|Read (/.+) and do what it asks\.)$`)

// reply does with a taken prompt what Reply says, when it is set.
func (c *Claude) reply(prompt string) {
	c.w.mu.Lock()
	reply := c.Reply
	c.w.mu.Unlock()
	if reply != nil {
		reply(c, prompt)
	} else {
		c.answer(prompt)
	}
}

// answer is what a session does with a prompt no Reply decides: it answers
// "ok", unless the prompt is a file that tells it to run a skill that starts
// only when typed, which it cannot start.
func (c *Claude) answer(prompt string) {
	if name := c.toldToRun(prompt); name != "" {
		c.Done("I can't start /" + name + " myself: it runs only when you type it.")
		return
	}
	c.Done("ok")
}

// toldToRun is the typed-only skill a file prompt tells the session to run,
// "" when it tells it none.
func (c *Claude) toldToRun(prompt string) string {
	m := filePrompt.FindStringSubmatch(strings.TrimSpace(prompt))
	if m == nil {
		return ""
	}
	body, err := os.ReadFile(m[1] + m[2])
	if err != nil {
		return ""
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	for line := range strings.SplitSeq(string(body), "\n") {
		if command, ok := strings.CutPrefix(strings.TrimSpace(line), "/"); ok {
			if name, _, _ := strings.Cut(command, " "); c.typedOnly[name] {
				return name
			}
		}
	}
	return ""
}

// Add puts a running session in a new block.
func (w *World) Add(label string) *Claude {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.add(label, filepath.Join(w.Root, "work"), "acct@example.com")
}

// add starts a session on an account. Accounts share one projects
// directory, as the owner's do, so a session resumed on another account
// carries on in the same transcript.
func (w *World) add(label, cwd, account string) *Claude {
	w.seq++
	w.nextPID++
	id := fmt.Sprintf("block:00000000-0000-0000-0000-%012x", 0xa00000+w.seq)
	config := filepath.Join(w.Root, "accounts", account)
	if w.Primary != "" && account == w.Primary {
		config = filepath.Join(w.Root, ".claude")
	}
	c := &Claude{w: w, Block: id, Label: label, PID: w.nextPID, SID: fmt.Sprintf("sid-%d", w.seq),
		Config: config, Cwd: cwd, Rex: "work",
		State: "idle", Updated: w.now(), Running: true,
		Activity: "idle", ActivityAt: w.now(), ProcStart: w.now().UTC().Format("Mon Jan _2 15:04:05 2006")}
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(filepath.Join(c.Config, "sessions"), 0o755)
	_ = os.MkdirAll(filepath.Join(w.Root, "projects", "proj"), 0o755)
	_ = os.Symlink(filepath.Join(w.Root, "projects"), filepath.Join(c.Config, "projects"))
	_ = os.WriteFile(filepath.Join(c.Config, "sessions", fmt.Sprint(c.PID)+".json"),
		[]byte(fmt.Sprintf(`{"sessionId":%q}`, c.SID)), 0o644)
	if w.OnOpen != nil {
		w.OnOpen(c)
	}
	w.blocks[id] = c
	w.order = append(w.order, id)
	return c
}

// AddAgy puts a running Antigravity CLI (neon) session in a new block.
// Like real agy, it starts idle with no conversation id until its first prompt.
func (w *World) AddAgy(label string) *Claude {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.addAgy(label, filepath.Join(w.Root, "work"))
}

func (w *World) addAgy(label, cwd string) *Claude {
	w.seq++
	w.nextPID++
	id := fmt.Sprintf("block:00000000-0000-0000-0000-%012x", 0xa00000+w.seq)
	cfg := filepath.Join(w.Root, "agy")
	c := &Claude{w: w, Block: id, Label: label, Harness: harness.Agy, PID: w.nextPID,
		Config: cfg, Cwd: cwd, Rex: "work",
		State: "idle", Updated: w.now(), Running: true,
		ProcStart: w.now().UTC().Format("Mon Jan _2 15:04:05 2006")}
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(cfg, 0o755)
	if w.OnOpen != nil {
		w.OnOpen(c)
	}
	w.blocks[id] = c
	w.order = append(w.order, id)
	return c
}

// AddCodex puts a running Codex TUI in a new block. Like real Codex
// (0.177.4), its thread is created as it starts, but its rollout, and with
// it the id drive finds, appears only once its first prompt lands; its
// composer runs vim mode, in INSERT.
func (w *World) AddCodex(label string) *Claude {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.addCodex(label, filepath.Join(w.Root, "work"))
}

func (w *World) addCodex(label, cwd string) *Claude {
	w.seq++
	w.nextPID++
	id := fmt.Sprintf("block:00000000-0000-0000-0000-%012x", 0xa00000+w.seq)
	home := filepath.Join(w.Root, "codex")
	c := &Claude{w: w, Block: id, Label: label, Harness: harness.Codex, PID: w.nextPID,
		Config: home, Cwd: cwd, Rex: "work",
		State: "idle", Updated: w.now(), Running: true, Vim: true,
		ProcStart: w.now().UTC().Format("Mon Jan _2 15:04:05 2006"), started: w.now()}
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(home, 0o755)
	if w.OnOpen != nil {
		w.OnOpen(c)
	}
	w.blocks[id] = c
	w.order = append(w.order, id)
	return c
}

// codexID is a Codex thread id as Codex makes one: a UUIDv7, whose first 48
// bits are when the thread was created, as the TUI started.
func (w *World) codexID(at time.Time) string {
	ms := at.UnixMilli()
	return fmt.Sprintf("%08x-%04x-7000-8000-%012x", ms>>16, ms&0xffff, w.entries.Add(1))
}

// Session finds the fake session in a block.
func (w *World) Session(block string) *Claude {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.blocks[block]
}

// Transcript is the session's transcript path.
func (c *Claude) Transcript() string {
	if c.Harness == harness.Codex {
		if c.SID == "" {
			return ""
		}
		at, _ := session.CodexCreated(c.SID)
		return filepath.Join(c.Config, "sessions", at.Local().Format("2006/01/02"), "rollout-"+at.Local().Format("2006-01-02T15-04-05")+"-"+c.SID+".jsonl")
	}
	if c.Harness == harness.Agy {
		if c.SID == "" {
			return ""
		}
		return filepath.Join(c.Config, "brain", c.SID, ".system_generated", "logs", "transcript_full.jsonl")
	}
	return filepath.Join(c.Config, "projects", "proj", c.SID+".jsonl")
}

// Relocate is the session's /cd as the worktree mod runs it once a turn that
// made a worktree ends, and the process stands in dir. The transcript records
// it as Claude Code 2.1.322 does: the command passes through the queue
// without its text, the move is a relocated row, the command and its output
// are system rows, and the model is told in a meta row the mod's origin marks.
func (c *Claude) Relocate(dir string) {
	c.Write(
		map[string]any{"type": "queue-operation", "operation": "enqueue"},
		map[string]any{"type": "queue-operation", "operation": "dequeue"},
		map[string]any{"type": "relocated", "relocatedCwd": dir},
		map[string]any{"type": "system", "subtype": "local_command", "uuid": c.w.uuid(), "level": "info", "isMeta": false,
			"content": "<command-name>/cd</command-name>\n            <command-message>cd</command-message>\n            <command-args>" + dir + "</command-args>"},
		map[string]any{"type": "system", "subtype": "local_command", "uuid": c.w.uuid(), "level": "info", "isMeta": false,
			"content":    "<local-command-stdout>Moved to \x1b[1m" + dir + "\x1b[22m</local-command-stdout>",
			"commandRun": map[string]any{"command": "cd", "args": dir}},
		map[string]any{"type": "user", "uuid": c.w.uuid(), "isMeta": true, "origin": map[string]any{"kind": "plugin", "name": "worktree"},
			"message": map[string]any{"role": "user", "content": "<system-reminder>\nThe session's working directory has changed to " + dir + " (via /cd).\n</system-reminder>"}},
	)
	c.Cwd = dir
}

// Write appends rows to the transcript as the CLI would.
func (c *Claude) Write(rows ...map[string]any) {
	path := c.Transcript()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		c.w.T.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		c.w.T.Fatal(err)
	}
	defer f.Close()
	for _, r := range rows {
		if c.Harness == harness.Agy {
			if _, ok := r["created_at"]; !ok {
				r["created_at"] = c.w.now().UTC().Format("2006-01-02T15:04:05Z")
			}
			if _, ok := r["step_index"]; !ok {
				r["step_index"] = int(c.w.entries.Add(1)) - 1
			}
		} else if _, ok := r["timestamp"]; !ok {
			r["timestamp"] = c.w.now().Format(time.RFC3339Nano)
		}
		b, _ := json.Marshal(r, json.Deterministic(true))
		_, _ = f.Write(append(b, '\n'))
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// uuid names a transcript entry. Each world counts its own, so a view's
// hash, and the output that prints it, is the same however many worlds
// ran before.
func (w *World) uuid() string { return fmt.Sprintf("u-%06d", w.entries.Add(1)) }

// command says whether Claude Code runs a typed line as a slash command:
// only one typed at the line's start. Behind spaces it is words.
func command(text string) bool { return strings.HasPrefix(text, "/") }

// Prompt records a typed prompt; a slash command as Claude Code marks it up,
// or USER_INPUT wrapped in <USER_REQUEST> for agy.
func (c *Claude) Prompt(text string) {
	if c.Harness == harness.Codex {
		c.codexTurn("user")
		if c.CompactBeforePrompt {
			c.CompactBeforePrompt = false
			c.codexCompaction()
		}
		if c.firstPrompt == "" {
			c.firstPrompt, c.firstAt = text, c.w.now()
		}
		content := []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}}
		if name, ok := strings.CutPrefix(strings.Fields(text + " ")[0], "$"); ok {
			// Codex resolves a $-mention of a skill it finds, in its
			// directory or one above it in the world, to the skill.
		find:
			for dir := c.Cwd; strings.HasPrefix(dir, c.w.Root); dir = filepath.Dir(dir) {
				for _, kind := range []string{".claude", ".agents"} {
					if path := filepath.Join(dir, kind, "skills", name, "SKILL.md"); fileExists(path) {
						content = append(content, map[string]any{"type": "skill", "name": name, "path": path})
						break find
					}
				}
			}
		}
		c.Write(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "item_completed", "turn_id": c.turnID,
			"item": map[string]any{"type": "UserMessage", "id": c.w.codexID(c.w.now()), "content": content}}})
		return
	}
	if c.Harness == harness.Agy {
		if c.SID == "" {
			c.SID = "agy-" + c.w.uuid()
		}
		c.Write(map[string]any{"type": "USER_INPUT", "status": "DONE",
			"content": "<USER_REQUEST>\n" + text + "\n</USER_REQUEST>"})
		return
	}
	content := text
	if command(text) {
		name, args, _ := strings.Cut(text, " ")
		content = fmt.Sprintf("<command-message>%s</command-message>\n<command-name>%s</command-name>\n<command-args>%s</command-args>",
			strings.TrimPrefix(name, "/"), name, args)
	}
	c.Write(map[string]any{"type": "user", "uuid": c.w.uuid(), "message": map[string]any{"role": "user", "content": content}})
}

// Say records an assistant reply.
func (c *Claude) Say(text string) {
	if c.Harness == harness.Codex {
		c.Write(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "item_completed", "turn_id": c.turnID,
			"item": map[string]any{"type": "AgentMessage", "id": "msg_" + c.w.uuid(), "content": []map[string]any{{"type": "Text", "text": text}}, "phase": "final_answer"}}},
			map[string]any{"type": "event_msg", "payload": map[string]any{"type": "task_complete", "turn_id": c.turnID, "last_agent_message": text}})
		return
	}
	if c.Harness == harness.Agy {
		c.Write(map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "content": text})
		return
	}
	c.Write(map[string]any{"type": "assistant", "uuid": c.w.uuid(), "message": map[string]any{"role": "assistant",
		"content": []map[string]any{{"type": "text", "text": text}}}})
}

// codexTurn starts a Codex turn, writing the rollout's first row with the
// first: the rollout appears once a turn begins, as its id does to drive.
func (c *Claude) codexTurn(trigger string) {
	if c.SID == "" {
		c.SID = c.w.codexID(c.started)
		c.Write(map[string]any{"type": "session_meta", "payload": map[string]any{"id": c.SID, "cwd": c.Cwd, "source": "vscode", "thread_source": "user", "cli_version": "0.177.4"}})
	}
	c.turnID = c.w.codexID(c.w.now())
	start := map[string]any{"type": "task_started", "turn_id": c.turnID}
	if trigger != "" {
		start["turn_attribution"] = map[string]any{"turn_trigger": trigger}
	}
	c.Write(map[string]any{"type": "event_msg", "payload": start})
}

// RecoverCodex restarts a running turn without repeating the user's prompt.
func (c *Claude) RecoverCodex() {
	c.Write(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "turn_aborted", "turn_id": c.turnID, "reason": "interrupted"}})
	c.codexTurn("daemon_recovery")
}

func (c *Claude) codexCompaction() {
	c.Write(map[string]any{"type": "compacted", "payload": map[string]any{}},
		map[string]any{"type": "event_msg", "payload": map[string]any{"type": "item_completed", "turn_id": c.turnID, "item": map[string]any{"type": "ContextCompaction", "id": c.w.codexID(c.w.now())}}})
}

// A typed /compact has no turn attribution.
func (c *Claude) codexCompact() {
	c.codexTurn("")
	c.codexCompaction()
	c.Write(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "task_complete", "turn_id": c.turnID, "last_agent_message": nil}})
}

// Ask records a tool call and puts the session on its permission prompt.
func (c *Claude) Ask(command string) {
	id := "toolu_" + c.w.uuid()
	c.Write(map[string]any{"type": "assistant", "uuid": c.w.uuid(), "message": map[string]any{"role": "assistant",
		"content": []map[string]any{{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": command}}}}})
	c.w.mu.Lock()
	c.tool = id
	c.w.mu.Unlock()
	c.Set("blocked", "permission", "Claude needs your permission to use Bash")
}

// AskQuietly opens the permission prompt as Claude Code does: its registry
// reads waiting at once, and Rex hears of it only from the Notification
// hook some six seconds later, reading working until then.
func (c *Claude) AskQuietly(command string) {
	id := "toolu_" + c.w.uuid()
	c.Write(map[string]any{"type": "assistant", "uuid": c.w.uuid(), "message": map[string]any{"role": "assistant",
		"content": []map[string]any{{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": command}}}}})
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	c.tool = id
	c.activity("waiting", "permission prompt")
}

// ToolDone ends an approved slow tool call: its result lands and its
// PostToolUse tells Rex the session works again.
func (c *Claude) ToolDone() {
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	if !c.running {
		return
	}
	c.running = false
	c.Write(map[string]any{"type": "user", "uuid": c.w.uuid(), "message": map[string]any{"role": "user",
		"content": []map[string]any{{"type": "tool_result", "tool_use_id": c.tool, "content": "done"}}}})
	c.set("working", "", "")
}

// HoldMessage is a message from another session waiting for approval: Rex
// is told the session is blocked on a permission prompt, while the session
// itself sits idle at its input box.
func (c *Claude) HoldMessage() {
	c.RexOnly("blocked", "permission", "A message from another session needs your approval")
}

// Fail records an API error ending the turn, as an expired login does: no
// Stop follows, so Rex keeps whatever it last heard unless told otherwise;
// the session itself is idle again.
func (c *Claude) Fail(kind, text string) {
	c.Write(map[string]any{"type": "assistant", "uuid": c.w.uuid(), "isApiErrorMessage": true, "error": kind,
		"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": text}}}})
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	c.activity("idle", "")
}

// Limit answers with the account's usage limit, as Claude Code 2.1.316
// does: a rate_limit row that names when the limit lifts, then a menu of
// what to do meanwhile (stop, wait and continue, use credits), which reads
// as a question.
func (c *Claude) Limit(resets time.Time) {
	text := "You've hit your weekly limit · resets " + resets.Format("Jan 2 at 3pm") + " (Europe/London)"
	c.Write(map[string]any{"type": "assistant", "uuid": c.w.uuid(), "isApiErrorMessage": true, "error": "rate_limit", "apiErrorStatus": 429,
		"apiError": "usage_limit_reached", "apiErrorParams": map[string]any{"rate_limit_info": map[string]any{"status": "rejected", "resetsAt": resets.Unix(), "rateLimitType": "seven_day"}},
		"message": map[string]any{"role": "assistant", "model": "<synthetic>", "content": []map[string]any{{"type": "text", "text": text}}}})
	c.Set("blocked", "question", text)
	c.w.mu.Lock()
	c.limitMenu = true
	c.w.mu.Unlock()
}

// Set changes what the session publishes to Rex, and its own registry with
// it, as when a hook reports a change the session made.
func (c *Claude) Set(state, kind, msg string) {
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	c.set(state, kind, msg)
	switch {
	case state == "working":
		c.activity("busy", "")
	case state == "blocked" && kind == "permission":
		c.activity("waiting", "permission prompt")
	case state == "blocked" && kind == "question":
		c.activity("waiting", "question")
	default:
		c.activity("idle", "")
	}
}

// RexOnly changes what Rex reads and nothing else: a hook told Rex of
// something the session itself does not show.
func (c *Claude) RexOnly(state, kind, msg string) {
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	c.set(state, kind, msg)
}

func (c *Claude) set(state, kind, msg string) {
	c.State, c.Kind, c.Msg, c.Updated, c.stale = state, kind, msg, c.w.now(), false
}

func (c *Claude) activity(a, waitingFor string) {
	c.Activity, c.WaitingFor, c.ActivityAt = a, waitingFor, c.w.now()
}

// Busy puts the session mid-turn on a prompt.
func (c *Claude) Busy(prompt string) {
	c.Prompt(prompt)
	c.Set("working", "", "")
}

// Absorb has the running turn take in a message typed while it works, as
// Claude Code does between tool calls: the turn goes on.
func (c *Claude) Absorb(text string) {
	c.Write(map[string]any{"type": "queue-operation", "operation": "enqueue", "content": text},
		map[string]any{"type": "queue-operation", "operation": "remove", "content": text, "reason": "absorbed_mid_turn"},
		map[string]any{"type": "attachment", "uuid": c.w.uuid(), "attachment": map[string]any{"type": "queued_command", "prompt": text,
			"commandMode": "prompt", "origin": map[string]any{"kind": "human"}}})
}

// Done ends the turn with a reply. A prompt typed while it ran is taken
// next: its prompt hook fired when it was queued, so Rex keeps reading the
// done this turn's Stop reported while the session works on it.
func (c *Claude) Done(reply string) {
	c.Say(reply)
	c.Set("done", "", "")
	c.takeQueued()
}

func (c *Claude) takeQueued() {
	c.w.mu.Lock()
	if len(c.queue) == 0 {
		c.w.mu.Unlock()
		return
	}
	text := c.queue[0]
	c.queue = c.queue[1:]
	c.activity("busy", "")
	reply := c.Reply
	c.w.mu.Unlock()
	c.Write(map[string]any{"type": "queue-operation", "operation": "dequeue"})
	c.Prompt(text)
	if reply != nil {
		reply(c, text)
	} else {
		c.answer(text)
	}
}

// Compacted ends a /compact: the summary and the command's output land,
// and the session is idle. No hook tells Rex any of it.
func (c *Claude) Compacted() {
	c.Write(map[string]any{"type": "system", "subtype": "compact_boundary", "uuid": c.w.uuid()},
		map[string]any{"type": "user", "uuid": c.w.uuid(), "isCompactSummary": true, "message": map[string]any{"role": "user",
			"content": "This session is being continued from a previous conversation."}})
	c.Prompt("/compact")
	c.Write(map[string]any{"type": "user", "uuid": c.w.uuid(), "message": map[string]any{"role": "user",
		"content": "<local-command-stdout>Compacted </local-command-stdout>"}})
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	c.activity("idle", "")
}

// Edit changes the session's fields under the world's lock.
func (c *Claude) Edit(fn func(c *Claude)) {
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	fn(c)
}

// Seen returns what was typed and pressed so far.
func (c *Claude) Seen() (typed, keys []string) {
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	return append([]string{}, c.Typed...), append([]string{}, c.Keys...)
}

// --- rex.Terminal ---

// rexError is a rex call that failed as the CLI's does: its message, and
// the kind drive tells apart.
type rexError struct {
	msg  string
	kind error
}

func (e *rexError) Error() string { return e.msg }
func (e *rexError) Unwrap() error { return e.kind }

// down is a call with no server to answer it, the error rex prints.
func down(cmd string) error {
	return &rexError{"rex " + cmd + ": Error: rex server is not running", rex.ErrNoServer}
}

// isDown says whether a call finds no server, counting it; the world's lock is held.
func (w *World) isDown() bool {
	if w.Down > 0 {
		w.Down--
		return true
	}
	return false
}

// rexSessions is the Rex sessions that run, "work" until a restart.
func (w *World) rexSessions() map[string]int {
	if w.sessions == nil {
		w.sessions = map[string]int{"work": 1}
	}
	return w.sessions
}

func noBlock(cmd, block string) error {
	return &rexError{fmt.Sprintf("rex %s: Error: block target %q not found", cmd, block), rex.ErrNoBlock}
}

func (w *World) noSession(cmd, label string) error {
	if label == "" || w.rexSessions()[label] > 0 {
		return nil
	}
	return &rexError{fmt.Sprintf("rex %s: Error: session target %q not found", cmd, label), rex.ErrNoSession}
}

// oneSession refuses a call whose session Rex finds more than one of, as
// Rex does: a label two sessions share, or no label while more than one
// session runs, since Rex then has no default to take.
func (w *World) oneSession(cmd, label string) error {
	n, target := w.rexSessions()[label], fmt.Sprintf("%q", label)
	if label == "" {
		n, target = 0, "default"
		for _, k := range w.rexSessions() {
			n += k
		}
	}
	if n <= 1 {
		return nil
	}
	return &rexError{fmt.Sprintf("rex %s: Error: session target %s is ambiguous: multiple sessions are available", cmd, target), nil}
}

// Restart is Rex's server restarting: every block ends with the Claude
// Code in it, its transcript left on disk, and every Rex session with it. A
// session that was mid-turn is cut short.
func (w *World) Restart() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cut == nil {
		w.cut = map[string]bool{}
	}
	for _, id := range w.order {
		if c, ok := w.blocks[id]; ok {
			if c.Activity == "busy" {
				w.cut[c.SID] = true
			}
			w.closed = append(w.closed, c)
			delete(w.blocks, id)
		}
	}
	w.sessions = map[string]int{}
}

// Restore is a restart of a Rex server that saves its sessions: every Rex
// session, block id and label comes back, but a block holds a plain shell
// where its program ran, and Rex keeps no record of what that program
// reported. Each conversation's transcript stands.
func (w *World) Restore() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cut == nil {
		w.cut = map[string]bool{}
	}
	for _, id := range w.order {
		if c, ok := w.blocks[id]; ok {
			if c.Activity == "busy" {
				w.cut[c.SID] = true
			}
			c.Running, c.Input = false, ""
		}
	}
}

// BackInBlock is Claude Code coming back in a restored block: its shell's
// launcher resuming the conversation, as rex-resume enters it.
func (w *World) BackInBlock(block string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.resumeIn(w.blocks[block], w.blocks[block].SID)
}

// resumeIn runs the conversation SID in c's block.
func (w *World) resumeIn(c *Claude, sid string) {
	c.SID, c.Running, c.Input = sid, true, ""
	c.State, c.Activity, c.Kind, c.Msg = "idle", "idle", "", ""
	_ = os.WriteFile(filepath.Join(c.Config, "sessions", fmt.Sprint(c.PID)+".json"),
		[]byte(fmt.Sprintf(`{"sessionId":%q}`, c.SID)), 0o644)
	if w.cut[c.SID] {
		delete(w.cut, c.SID)
		c.Write(map[string]any{"type": "assistant", "uuid": w.uuid(), "message": map[string]any{"role": "assistant",
			"model": "<synthetic>", "stop_reason": "stop_sequence", "content": []map[string]any{{"type": "text", "text": "No response requested."}}}})
	}
}

// Foreground names the program in front in a block: a shell where Claude Code
// no longer runs, unless c.Front says another program is.
func (w *World) Foreground(block string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isDown() {
		return "", down("block")
	}
	c, ok := w.blocks[block]
	if !ok {
		return "", noBlock("block", block)
	}
	switch {
	case c.Front != "":
		return c.Front, nil
	case c.Running:
		return "2.1.312", nil
	}
	return "zsh", nil
}

func (w *World) Status(block string) (*rex.Status, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isDown() {
		return nil, down("block")
	}
	c, ok := w.blocks[block]
	if !ok {
		return nil, noBlock("block", block)
	}
	if w.StatusFails > 0 {
		w.StatusFails--
		return nil, fmt.Errorf("rex block call: connection refused")
	}
	if !c.Running {
		return nil, nil
	}
	app := "claude"
	switch c.Harness {
	case harness.Agy:
		app = "antigravity"
	case harness.Codex:
		app = "codex"
	}
	return &rex.Status{App: app, State: c.State, Kind: c.Kind, Msg: c.Msg, UpdatedAt: c.Updated, PID: c.PID}, nil
}

func (w *World) Blocks(session string) ([]rex.Block, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Listings++
	if w.isDown() {
		return nil, down("block")
	}
	if err := w.noSession("block", session); err != nil {
		return nil, err
	}
	if err := w.oneSession("block", session); session != "" && err != nil {
		return nil, err
	}
	if w.BlocksFail > 0 {
		w.BlocksFail--
		return nil, fmt.Errorf("rex block list: connection refused")
	}
	var out []rex.Block
	for i, id := range w.order {
		if c, ok := w.blocks[id]; ok {
			out = append(out, rex.Block{ID: id, Label: c.Label, Window: fmt.Sprint(i + 1), Tab: c.Tab, Session: c.Rex})
		}
	}
	return out, nil
}

func (w *World) Capture(block string, vt bool) (string, error) {
	w.mu.Lock()
	hook := w.OnCapture
	w.OnCapture = nil
	w.mu.Unlock()
	if hook != nil {
		hook()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isDown() {
		return "", down("capture")
	}
	if w.CaptureFails > 0 {
		w.CaptureFails--
		return "", fmt.Errorf("rex capture: connection refused")
	}
	c, ok := w.blocks[block]
	if !ok {
		return "", noBlock("capture", block)
	}
	switch {
	case c.Screen != "":
		return c.Screen + "\r\n", nil
	case c.Activity == "waiting":
		// A prompt draws its options where the input box was, the chosen
		// one behind the ❯ the box uses, as seen live.
		return "Do you want to proceed?\r\n❯ 1. Yes\r\n  2. No, and tell Claude what to do differently (esc)\r\n", nil
	}
	if c.Harness == harness.Codex && c.w.now().Before(c.drawsAt) {
		return ">_ OpenAI Codex (v0.177.4)\r\n   ~/work\r\n", nil
	}
	if c.Harness == harness.Codex {
		// The composer as 0.177.4 draws it: a box tinted in a colour of its
		// own, or plain between two rules when the terminal tells it no
		// colours (as drive's own launches showed), the › bold on its first
		// line, a draft's further lines below it, the placeholder dim; then
		// the footer, the vim mode placed with a cursor move.
		bg, top, bottom := "", "\x1b[0m\x1b[38;2;128;128;128m────────────\x1b[0m\r\n", "\x1b[0m\x1b[38;2;128;128;128m────────────\x1b[0m\r\n"
		if c.Tinted {
			bg = "\x1b[48;2;231;230;223m"
			top = "\x1b[0m" + bg + "      \x1b[0m\r\n"
			bottom = top
		}
		pad := top
		first, rest, _ := strings.Cut(c.Input, "\n")
		box := "\x1b[2m" + bg + "Ask Codex to do anything"
		if c.Input != "" {
			box = bg + first
		}
		var draft strings.Builder
		for line := range strings.SplitSeq(rest, "\n") {
			if rest != "" {
				draft.WriteString("\x1b[0m" + bg + "   " + line + "\x1b[0m\r\n")
			}
		}
		mode := "INSERT"
		if c.Normal {
			mode = "NORMAL"
		}
		if c.FooterSays != "" {
			mode = c.FooterSays
		}
		working, terminals := "", ""
		if c.Terminals > 0 {
			terminals = fmt.Sprintf(" · %d background terminal running · /ps to view · /stop to close", c.Terminals)
		}
		switch {
		case c.State == "working":
			working = "• Working (6s • esc to interrupt)" + terminals + "\r\n"
		case terminals != "":
			working = " " + terminals[3:] + "\r\n"
		}
		if c.Notice != "" {
			working = c.Notice + "\r\n" + working
		}
		return working + pad + "\x1b[0m\x1b[1m" + bg + "›\x1b[0m" + bg + " \x1b[0m" + box + "\x1b[0m\r\n" + draft.String() + bottom +
			"\x1b[2C\x1b[0mmain · Context 1% used · No changes\r\n" +
			"\x1b[2C\x1b[0m← for agents · ? for shortcuts\x1b[121C\x1b[0m\x1b[38;5;2m" + mode + "\x1b[0m · f2 to view", nil
	}
	if c.Harness == harness.Agy {
		switch {
		case c.Input != "":
			// A draft's further lines stand two columns in (seen live).
			return "───\r\n\x1b[0m\x1b[38;5;12m>\x1b[1C\x1b[0m" + strings.ReplaceAll(c.Input, "\n", "\r\n\x1b[2C") + "\r\n───\r\n-- INSERT --\r\n", nil
		default:
			return "───\r\n\x1b[0m\x1b[38;5;12m>\x1b[1C\x1b[0m\r\n───\r\n-- INSERT --\r\n", nil
		}
	}
	status := ""
	if c.Vim && !c.Normal && !c.HideMode {
		status = "  -- INSERT -- ⏵⏵ auto mode on\r\n"
	}
	// The box as 2.1.348 draws it: its ❯ row between two rules, a
	// draft's further lines on rows of their own two columns in, a
	// suggestion grey.
	rule, indent := "────────────\r\n", "  "
	if vt {
		rule, indent = "\x1b[0m\x1b[38;2;169;169;160m────────────\x1b[0m\r\n", "\x1b[2C"
	}
	input, suggestion := c.Input, c.Suggestion
	if c.w.now().Before(c.drawn.until) {
		input, suggestion = c.drawn.input, c.drawn.suggestion
	}
	switch {
	case input != "" || c.Smear != "":
		lines := strings.Split(input+c.Smear, "\n")
		if len(lines) > shownLines {
			// A draft too long for the box scrolls in it: its first lines,
			// the ❯ row's among them, go out of view, and the top edge says
			// how many (2.1.348).
			top := fmt.Sprintf("─── ↑ %d more ───\r\n", len(lines)-shownLines)
			if vt {
				top = fmt.Sprintf("\x1b[0m\x1b[38;2;169;169;160m───\x1b[0m \x1b[0m\x1b[38;2;107;108;102m↑ %d more\x1b[0m \x1b[0m\x1b[38;2;169;169;160m────────\x1b[0m\r\n", len(lines)-shownLines)
			}
			return top + indent + strings.Join(lines[len(lines)-shownLines:], "\r\n"+indent) + "\r\n" + rule + status, nil
		}
		box := "❯\u00a0" + lines[0] + "\r\n"
		if len(lines) > 1 {
			box += indent + strings.Join(lines[1:], "\r\n"+indent) + "\r\n"
		}
		return rule + box + rule + status, nil
	case suggestion != "" && vt:
		return rule + "❯\u00a0\x1b[0m\x1b[38;2;107;108;102m" + suggestion + "\x1b[0m\r\n" + rule + status, nil
	default:
		return rule + "❯\u00a0\r\n" + rule + status, nil
	}
}

// shownLines is how many lines of a draft Claude Code's box shows before it
// scrolls, as a 25-row terminal showed it.
const shownLines = 7

// VimMode turns on the account's vim editor mode, as its settings say.
func (c *Claude) VimMode() {
	_ = os.WriteFile(filepath.Join(c.Config, "settings.json"), []byte(`{"editorMode":"vim"}`), 0o644)
	c.Edit(func(c *Claude) { c.Vim = true })
}

// foldedMark stands in Claude Code's box for one write of over 800 characters
// or of three or more newlines, with or without paste markers. Sent, it is
// the whole text marked as pasted, and a slash command in it never runs
// (2.1.353, as seen live).
const foldedMark = "[Pasted text #1]"

func folds(text string) bool {
	return utf8.RuneCountInString(text) > 800 || strings.Count(text, "\n") >= 3
}

func (w *World) Type(block, text string) error {
	w.mu.Lock()
	c, ok := w.blocks[block]
	gate := (*Claude)(nil)
	if ok && c.TypeGate != nil {
		gate = c
	}
	w.mu.Unlock()
	if gate != nil {
		<-gate.TypeGate
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isDown() {
		return down("send")
	}
	if !ok {
		return fmt.Errorf("no block")
	}
	if w.TypeFails > 0 {
		w.TypeFails--
		return fmt.Errorf("rex send: connection refused")
	}
	c.Typed = append(c.Typed, text)
	if c.RedrawLag > 0 {
		c.drawn.input, c.drawn.suggestion, c.drawn.until = c.Input, c.Suggestion, w.now().Add(c.RedrawLag)
	}
	if c.Normal {
		// Letters are commands until one inserts; what follows it is text.
		i := strings.IndexAny(text, "iaoIAOsSC")
		if i < 0 {
			return nil
		}
		c.Normal, text = false, text[i+1:]
	}
	if c.AtStart {
		c.Input = text + c.Input
		return nil
	}
	if c.DropHead > 0 && len(text) > c.DropHead {
		// A real lost head comes back as a line break in its place:
		// "\nopy-handoff-distill merged and deployed".
		text = "\n" + text[c.DropHead:]
		c.DropHead = 0
	}
	if c.Running && (c.Harness == "" || c.Harness == harness.Claude) && folds(text) {
		c.folded, text = text, foldedMark
	}
	c.Input += text
	return nil
}

func (w *World) Key(block string, keys ...string) error {
	w.mu.Lock()
	if w.isDown() {
		w.mu.Unlock()
		return down("send-key")
	}
	c, ok := w.blocks[block]
	if !ok {
		w.mu.Unlock()
		return fmt.Errorf("no block")
	}
	if w.KeyFails > 0 {
		w.KeyFails--
		w.mu.Unlock()
		return fmt.Errorf("rex send-key: connection refused")
	}
	if !c.Running {
		// A shell: enter runs the line typed at it.
		c.Keys = append(c.Keys, keys...)
		if slices.Contains(keys, "enter") && c.Front == "" {
			if sid := launchFlag(c.Input, "--resume"); sid != "" {
				// The line is the whole launch: a model or effort it does not name is the owner's.
				c.Model, c.Effort = launchFlag(c.Input, "--model"), launchFlag(c.Input, "--effort")
				w.resumeIn(c, sid)
			}
			c.Input = ""
		}
		w.mu.Unlock()
		return nil
	}
	var taken []string
	compact, interrupted := false, false
	for _, k := range keys {
		c.Keys = append(c.Keys, k)
		switch k {
		case "enter":
			if c.LoseEnter {
				continue
			}
			if c.limitMenu {
				// Its first option, Stop and wait for limit to reset, ends
				// the turn and writes nothing (2.1.316): no hook fires either.
				c.limitMenu = false
				c.activity("idle", "")
				continue
			}
			if c.Activity == "waiting" {
				// Enter approves; whatever was typed into the prompt is gone.
				c.Input = ""
				c.activity("busy", "")
				if c.SlowTool {
					c.running = true // Rex reads blocked until the tool's PostToolUse
					continue
				}
				c.Write(map[string]any{"type": "user", "uuid": c.w.uuid(), "message": map[string]any{"role": "user",
					"content": []map[string]any{{"type": "tool_result", "tool_use_id": c.tool, "content": "approved"}}}})
				c.set("working", "", "") // PostToolUse, once the command ran
				continue
			}
			text := c.Input
			if f := strings.Fields(text); len(f) > 0 && strings.HasPrefix(f[len(f)-1], "@") && !strings.HasSuffix(text, " ") {
				// A line ending in an @-mention holds Claude Code's file
				// completion open: Enter takes it, a space after the path,
				// and sends nothing (2.1.312, as seen live).
				c.Input += " "
				continue
			}
			c.Input, c.Suggestion = "", ""
			if text == "" {
				continue
			}
			text = strings.Replace(text, foldedMark, "\n\n<pasted_content id=\"d61f\">\n"+c.folded+"\n</pasted_content id=\"d61f\">\n", 1)
			if c.Activity == "busy" {
				// Queued: a slash command without its text. Its prompt hook fires now.
				op := map[string]any{"type": "queue-operation", "operation": "enqueue"}
				if !command(text) {
					op["content"] = text
				}
				c.Write(op)
				c.queue = append(c.queue, text)
				c.set("working", "", "")
				continue
			}
			if c.Harness == harness.Codex && strings.HasPrefix(text, "/") && !harness.CodexCommand(strings.TrimPrefix(strings.Fields(text)[0], "/")) {
				// Codex keeps a line it has no command for, and says so (0.177.4).
				c.Input, c.Notice = text, "• Unrecognized command '"+strings.Fields(text)[0]+"'. Type \"/\" for a list of supported commands."
				continue
			}
			if c.Harness == harness.Codex && text == "/compact" {
				c.codexCompact()
				c.set("done", "", "")
				continue
			}
			if text == "/compact" || strings.HasPrefix(text, "/compact ") {
				// No prompt hook and no Stop: Rex keeps what it last heard. The
				// line is recorded as typed at once, the rest once it ends.
				c.Write(map[string]any{"type": "user", "uuid": c.w.uuid(), "message": map[string]any{"role": "user", "content": text}})
				c.activity("busy", "")
				compact = true
				continue
			}
			// Claude Code records the prompt without the space after its end.
			text = strings.TrimRight(text, " ")
			if c.WriteLag > 0 {
				c.activity("busy", "")
				c.set("working", "", "")
				w.Clock.At(w.now().Add(c.WriteLag), func() {
					c.Prompt(text)
					c.reply(text)
				})
				continue
			}
			c.Prompt(text)
			c.activity("busy", "")
			c.set("working", "", "")
			taken = append(taken, text)
		// No hook fires when a turn is interrupted, a denied prompt included:
		// the transcript records it and Rex keeps what it last heard. The
		// session itself is idle at once.
		case "escape":
			if c.Harness == harness.Codex {
				// Vim mode takes an Esc to leave INSERT; in NORMAL, one stops
				// a working turn, which reads idle to Rex (0.177.4).
				switch {
				case !c.Normal:
					c.Normal = true
				case c.State == "working":
					c.Write(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "turn_aborted", "turn_id": c.turnID, "reason": "interrupted"}})
					c.set("idle", "", "")
					c.activity("idle", "")
				}
				continue
			}
			if c.Harness == harness.Agy && c.State == "working" {
				c.set("idle", "", "")
				c.activity("idle", "")
				continue
			}
			if c.limitMenu {
				c.limitMenu = false
				c.activity("idle", "")
				continue
			}
			if c.Activity == "waiting" || c.running {
				c.Write(map[string]any{"type": "user", "uuid": c.w.uuid(), "message": map[string]any{"role": "user",
					"content": []map[string]any{{"type": "tool_result", "tool_use_id": c.tool, "is_error": true,
						"content": "The user doesn't want to proceed with this tool use."}}}},
					map[string]any{"type": "user", "uuid": c.w.uuid(), "message": map[string]any{"role": "user",
						"content": []map[string]any{{"type": "text", "text": "[Request interrupted by user for tool use]"}}}})
				c.activity("idle", "")
				c.running, c.stale = false, true
			} else if c.Vim && c.Activity == "idle" {
				c.Normal = true // the box leaves INSERT mode
			}
		case "ctrl+c":
			if c.Activity == "busy" {
				c.Write(map[string]any{"type": "user", "uuid": c.w.uuid(), "message": map[string]any{"role": "user", "content": "[Request interrupted by user]"}})
				c.activity("idle", "")
				c.running, c.stale = false, true
				interrupted = true
			}
		case "ctrl+u":
			// It deletes what stands before the cursor on the cursor's
			// line, and on an empty line the line break before it (seen
			// live, 2.1.348): a draft of several lines goes a line at a
			// time.
			switch i := strings.LastIndex(c.Input, "\n"); {
			case c.Normal && c.Input != "":
				c.Input = c.Input[len(c.Input)-1:]
			case c.AtStart || c.Input == "":
			case i == len(c.Input)-1:
				c.Input = c.Input[:i]
			case i >= 0:
				c.Input = c.Input[:i+1]
			default:
				c.Input = ""
			}
		case "ctrl+l":
			c.Smear = "" // the redraw paints every cell again
		case "backspace":
			if c.Input != "" && !c.AtStart {
				c.Input = c.Input[:len(c.Input)-1]
			}
		case "home":
			c.AtStart = true
		case "end":
			c.AtStart = false
		}
	}
	slow := c.SlowCompact
	w.mu.Unlock()
	for _, text := range taken {
		c.reply(text)
	}
	if compact && !slow {
		c.Compacted()
	}
	if interrupted {
		c.takeQueued() // an interrupt takes the prompt queued behind it
	}
	return nil
}

// Run opens a block running Claude Code. A --resume carries on the session
// it names, in the same transcript, as accounts share one projects
// directory; one whose turn a restart cut short reads "No response
// requested." there, as Claude Code 2.1.312 writes on resuming it.
func (w *World) Run(o rex.Open) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isDown() {
		return "", down("run")
	}
	if err := w.noSession("run", o.Session); err != nil {
		return "", err
	}
	if err := w.oneSession("run", o.Session); err != nil {
		return "", err
	}
	return w.open(o), nil
}

// New starts a Rex session with the block as its first. Like Rex, it
// starts one under a label another session has.
func (w *World) New(o rex.Open) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isDown() {
		return "", down("new")
	}
	w.rexSessions()[o.Session]++
	return w.open(o), nil
}

func (w *World) open(o rex.Open) string {
	line := strings.Join(o.Command, " ")
	isAgy := false
	for f := range strings.FieldsSeq(line) {
		tok := strings.TrimSuffix(f, ";")
		if tok == "neon" || tok == "agy" {
			isAgy = true
			break
		}
	}
	isCodex := false
	for f := range strings.FieldsSeq(line) {
		if tok := strings.TrimSuffix(f, ";"); tok == "astra" || tok == "cx" || strings.HasPrefix(tok, "cx-") {
			isCodex = true
			break
		}
	}
	var c *Claude
	switch {
	case isCodex:
		c = w.addCodex(o.Label, o.Dir)
		c.drawsAt = w.now().Add(time.Second) // a TUI drive launched draws its box a moment after Rex hears it
		c.Model = launchFlag(line, "--model")
		if _, after, ok := strings.Cut(line, "model_reasoning_effort="); ok {
			c.Effort = strings.Trim(strings.Fields(after)[0], "';")
		}
		if o.Session != "" {
			c.Rex = o.Session
		}
		if w.NoStart[o.Label] {
			c.Running = false
			return c.Block
		}
		if _, after, ok := strings.Cut(line, " resume "); ok {
			c.SID = strings.Trim(strings.TrimSuffix(strings.Fields(after)[0], ";"), "'")
		}
		return c.Block
	case isAgy:
		c = w.addAgy(o.Label, o.Dir)
	default:
		account := "acct@example.com"
		for f := range strings.FieldsSeq(line) {
			if after, ok := strings.CutPrefix(f, "x-"); ok {
				account = strings.TrimSuffix(after, ";")
			}
		}
		c = w.add(o.Label, o.Dir, account)
	}
	c.Model, c.Effort = launchFlag(line, "--model"), launchFlag(line, "--effort")
	if o.Session != "" {
		c.Rex = o.Session
	}
	if w.NoStart[o.Label] {
		c.Running = false
		return c.Block
	}
	if strings.Contains(line, "--resume ") {
		id := strings.Fields(strings.SplitN(line, "--resume ", 2)[1])[0]
		c.SID = strings.Trim(strings.TrimSuffix(id, ";"), "'")
		if !isAgy {
			_ = os.WriteFile(filepath.Join(c.Config, "sessions", fmt.Sprint(c.PID)+".json"),
				[]byte(fmt.Sprintf(`{"sessionId":%q}`, c.SID)), 0o644)
			if w.cut[c.SID] {
				delete(w.cut, c.SID)
				c.Write(map[string]any{"type": "assistant", "uuid": w.uuid(), "message": map[string]any{"role": "assistant",
					"model": "<synthetic>", "stop_reason": "stop_sequence", "content": []map[string]any{{"type": "text", "text": "No response requested."}}}})
			}
		}
	}
	return c.Block
}

// launchFlag is the value a launch line gives flag, or "" when it names none.
func launchFlag(line, flag string) string {
	_, after, _ := strings.Cut(line, flag+" ")
	words := strings.Fields(after)
	if len(words) == 0 {
		return ""
	}
	return strings.Trim(strings.TrimSuffix(words[0], ";"), "'")
}

// RexSessions says how many Rex sessions run under label.
func (w *World) RexSessions(label string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.rexSessions()[label]
}

// EnsureSession records the Rex sessions a test's batches start in. An id
// names none: the fake's sessions have only labels.
func (w *World) EnsureSession(ref string) (string, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isDown() {
		return "", false, down("session")
	}
	if rex.IsSessionID(ref) {
		return "", false, fmt.Errorf("no Rex session has id %s: %w", ref, rex.ErrNoSession)
	}
	if w.rexSessions()[ref] > 0 {
		return ref, false, nil
	}
	w.rexSessions()[ref] = 1
	return ref, true, nil
}

func (w *World) Close(block string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isDown() {
		return down("block")
	}
	c, ok := w.blocks[block]
	if !ok {
		return fmt.Errorf("no block")
	}
	w.closed = append(w.closed, c)
	delete(w.blocks, block)
	return nil
}

// --- session.Host ---

func (w *World) Registry(pid int) (session.Registration, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.blocks {
		if c.PID == pid {
			status := c.Activity
			if status == "idle" && len(c.Shells) > 0 {
				status = "shell" // idle at its prompt, a background job still running
			}
			return session.Registration{ID: c.SID, Config: c.Config, Status: status, WaitingFor: c.WaitingFor,
				StatusAt: c.ActivityAt, ProcStart: c.ProcStart}, nil
		}
	}
	return session.Registration{}, fmt.Errorf("no registry for %d", pid)
}

func (w *World) Started(pid int) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.blocks {
		if c.PID == pid && c.Running && !c.crashed {
			return c.ProcStart
		}
	}
	return ""
}

// Crash ends the process with no SessionEnd: Rex keeps its record.
func (c *Claude) Crash() {
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	c.crashed = true
}

func (w *World) Cwd(pid int) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.blocks {
		if c.PID == pid {
			return c.Cwd
		}
	}
	return ""
}

func (w *World) Transcript(id string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.blocks {
		if c.SID == id {
			return c.Transcript()
		}
	}
	for _, c := range w.closed {
		if c.SID == id {
			return c.Transcript()
		}
	}
	return ""
}

// CodexThread is what the real host finds: the thread drive bound the TUI
// to while it is the TUI's own, none before a prompt, else the TUI's
// thread, unless Untellable says timing cannot tell it from a neighbour's.
func (w *World) CodexThread(pid int, known string, fresh bool) (id, home string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.blocks {
		if c.PID != pid || c.Harness != harness.Codex {
			continue
		}
		switch {
		case known != "" && known == c.SID:
			return known, c.Config, nil
		case c.SID == "", c.Untellable && fresh:
			return "", c.Config, nil
		case c.Untellable:
			return "", c.Config, &session.CodexUnknown{Why: "another Codex TUI started near it in " + c.Cwd}
		}
		return c.SID, c.Config, nil
	}
	return "", "", nil
}

// CodexThreadOf is what the real host finds: among the threads of every
// Codex TUI in the TUI's directory created since it started, the one whose
// first prompt is text and came from since on.
func (w *World) CodexThreadOf(pid int, text string, since time.Time) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var me *Claude
	for _, c := range w.blocks {
		if c.PID == pid && c.Harness == harness.Codex {
			me = c
		}
	}
	if me == nil {
		return "", false
	}
	var found []string
	for _, c := range w.blocks {
		if c.Harness == harness.Codex && c.Cwd == me.Cwd && c.SID != "" && !c.started.Before(me.started) &&
			c.firstPrompt == strings.TrimSpace(text) && !c.firstAt.Before(since.Add(-2*time.Second)) {
			found = append(found, c.SID)
		}
	}
	if len(found) != 1 {
		return "", len(found) > 1
	}
	return found[0], false
}

func (w *World) AgyConversation(pid int) (id, appData string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.blocks {
		if c.PID == pid && c.Harness == harness.Agy {
			return c.SID, c.Config
		}
	}
	return "", ""
}

func (w *World) Shells(pid int) []session.Shell {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.blocks {
		if c.PID == pid {
			return c.Shells
		}
	}
	return nil
}

// Watches records the watches drive starts. Like the real ones, a name
// already running is refused.
type Watches struct {
	mu      sync.Mutex
	Running map[string][]string
	Fail    error // what Start returns, when set
	// Refuse, when set, is what Start returns for one watch name: a watch
	// that cannot start while others do, as a process table near its limit.
	Refuse func(name string) error
}

func (w *Watches) Start(name string, argv []string, log string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.Fail != nil {
		return w.Fail
	}
	if w.Refuse != nil {
		if err := w.Refuse(name); err != nil {
			return err
		}
	}
	if w.Running == nil {
		w.Running = map[string][]string{}
	}
	if _, ok := w.Running[name]; ok {
		return fmt.Errorf("a watch named %s is already running", name)
	}
	w.Running[name] = argv
	return nil
}

func (w *Watches) Alive(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.Running[name]
	return ok
}

func (w *Watches) Stop(name string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.Running, name)
	return nil
}

func (w *Watches) Claim(name string) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.Running[name]; ok {
		return false, nil
	}
	if w.Running == nil {
		w.Running = map[string][]string{}
	}
	w.Running[name] = []string{"(claimed)"}
	return true, nil
}

func (w *Watches) Retire(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.Running[name]
	delete(w.Running, name)
	return ok
}

// Sampler is the machine's sampler as drive runs it: a process that runs
// on after the command that started it, until it is stopped or killed by
// hand. Like the real one, a second while one runs is refused.
type Sampler struct {
	mu     sync.Mutex
	argv   []string // what runs; nil while nothing does
	Starts int      // how many drive started
}

func (s *Sampler) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.argv != nil
}

// Runs is the command line of the sampler running, nil while none does.
func (s *Sampler) Runs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.argv
}

func (s *Sampler) Start(argv []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Starts++
	if s.argv != nil {
		return fmt.Errorf("already sampling; not starting another")
	}
	s.argv = argv
	return nil
}

func (s *Sampler) Stop() error {
	s.Kill()
	return nil
}

// Kill ends the sampler as a hand would, leaving drive to find it gone.
func (s *Sampler) Kill() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.argv = nil
}

// JobDone ends the session's background jobs and resumes it, as Claude Code
// does: a task notification starts a turn no one typed, whose reply ends it.
func (c *Claude) JobDone(reply string) {
	c.JobsEnded()
	c.TaskNotification()
	c.Done(reply)
}

// JobsEnded is visible to the process table before Claude receives the notification.
func (c *Claude) JobsEnded() { c.Edit(func(c *Claude) { c.Shells = nil }) }

// TaskNotification starts the follow-up turn.
func (c *Claude) TaskNotification() {
	c.Write(map[string]any{"type": "user", "uuid": c.w.uuid(), "origin": map[string]any{"kind": "task-notification"},
		"message": map[string]any{"role": "user", "content": "<task-notification><status>completed</status></task-notification>"}})
	c.Set("working", "", "")
}

// Job leaves a background job running, started now, as a Bash call run in
// the background does.
func (c *Claude) Job(command string) {
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	c.Shells = append(c.Shells, session.Shell{Started: c.w.now(), Command: command})
}
