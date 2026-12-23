// Package session finds the coding-agent session running in a Rex block
// (Claude Code, Antigravity CLI or Codex): its process, its session id and
// transcript, the account it runs on, its working directory and the
// background shells it has started.
package session

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qiushiyan/drive/internal/filecache"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/rex"
	"github.com/qiushiyan/drive/internal/turn"
)

// Session is one coding-agent session in a Rex block (Claude Code, Agy/Neon
// or Codex).
type Session struct {
	Block   string // full block id
	Harness string // harness.Claude ("" defaults to claude), harness.Agy or harness.Codex
	PID     int
	ID      string // the session/conversation/thread id; "" until registered (or first prompt on agy and codex)
	Account string // Claude account directory's name; "primary" for ~/.claude; "" for agy and codex
	Config  string // the config/app-data directory the session runs under: CODEX_HOME for codex
	Dir     string // working directory
	Status  rex.Status
	// Activity is what Claude Code itself says the session is doing, from
	// its registry: idle, busy, waiting or shell; "" from a version that
	// does not say or from harnesses without a separate registry file.
	Activity   string
	WaitingFor string    // with waiting: "permission prompt", …
	ActivityAt time.Time // when Activity last changed
	Started    time.Time // when the process started
	// Background is how many background terminals a Codex TUI says its
	// thread runs, from its screen: Codex runs commands in its daemon, so
	// no process of the TUI's is one. -1 when its screen shows no box to
	// find the count by, which says nothing of how many run.
	Background int
	screen     *string // the capture that supplied Background, for the same observation's input box
}

// InputScreen reuses the screen already read to count Codex terminals.
func (s *Session) InputScreen(t rex.Terminal) (string, error) {
	if s.screen != nil {
		return *s.screen, nil
	}
	return t.Capture(s.Block, true)
}

// HarnessName returns the canonical harness identifier (defaulting to claude).
func (s *Session) HarnessName() string {
	if s == nil || s.Harness == "" {
		return harness.Claude
	}
	return s.Harness
}

// Spec returns the harness metadata for this session.
func (s *Session) Spec() harness.Spec { return harness.Lookup(s.HarnessName()) }

// ErrNoSession is a block with no session of a CLI drive reads in it.
var ErrNoSession = errors.New("no " + harness.Known + " session")

// Registration is what a Claude Code process writes about itself to
// <config>/sessions/<pid>.json.
type Registration struct {
	ID         string
	Config     string // the config directory the file was found under
	Status     string // idle, busy, waiting, shell; "" from older versions
	WaitingFor string
	StatusAt   time.Time
	ProcStart  string // the process's start, as ps prints lstart in UTC
}

// Host is what Locate reads besides Rex: the registries of running sessions
// and the processes. Tests substitute their own.
type Host interface {
	// Registry reads a Claude Code process's registration.
	Registry(pid int) (Registration, error)
	// Started is when a process started, as ps prints lstart in UTC, the
	// form Claude Code's registry keeps as procStart; "" when no such
	// process runs.
	Started(pid int) string
	// Cwd is a process's working directory.
	Cwd(pid int) string
	// Shells are the background shells a Claude Code process runs.
	Shells(pid int) []Shell
	// Transcript is the transcript of the session with this id, which
	// outlives its process and its block; "" when none is found.
	Transcript(id string) string
}

// Shell is a background shell a Claude Code session runs: a Bash call it
// left running, such as a wait on checks.
type Shell struct {
	Started time.Time `json:"started"`
	Command string    `json:"command"` // what it runs
}

// AgyHost is an optional Host capability for locating an Antigravity CLI
// process's open conversation id and app-data directory.
type AgyHost interface {
	AgyConversation(pid int) (id, appData string)
}

// Locate finds the coding-agent session in a block (Claude Code, Agy/Neon or
// Codex). known is the conversation the batch bound the block's session
// to, when it did: a Codex TUI's thread is found by it while the TUI can
// show it, as nothing of Codex's says which thread a TUI shows.
// A record whose process has gone, or whose pid now belongs to another
// process, is no session: an agent that crashed never told Rex it ended.
func Locate(t rex.Terminal, h Host, block string, known ...string) (*Session, error) {
	st, err := t.Status(block)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, ErrNoSession
	}
	spec, ok := harness.ByApp(st.App)
	if !ok {
		return nil, ErrNoSession
	}
	started := h.Started(st.PID)
	if started == "" {
		return nil, ErrNoSession
	}
	s := &Session{Block: block, Harness: spec.Name, PID: st.PID, Status: *st}
	s.Started, _ = time.ParseInLocation(lstart, started, time.UTC)
	s.Dir = h.Cwd(st.PID)
	switch spec.Name {
	case harness.Agy:
		if ah, ok := h.(AgyHost); ok {
			s.ID, s.Config = ah.AgyConversation(st.PID)
		}
		return s, nil
	case harness.Codex:
		ch, ok := h.(CodexHost)
		if !ok {
			return s, nil
		}
		prompted := codexPrompted(*st, s.Started)
		if s.ID, s.Config, err = ch.CodexThread(st.PID, firstOf(known), !prompted); err != nil {
			return nil, err
		}
		if s.ID == "" && prompted {
			return nil, &CodexUnknown{Why: "it has taken a prompt, and no thread created as it started in " + s.Dir + " was found"}
		}
		// Only its screen counts the commands it runs on: one unread is no
		// count of none, which would free a hold its job still needs.
		screen, err := t.Capture(block, true)
		if err != nil {
			return nil, fmt.Errorf("its screen, which counts the commands it runs on, could not be read: %w", err)
		}
		s.screen = &screen
		if n, ok := turn.CodexBackground(screen); ok {
			s.Background = n
		} else {
			s.Background = -1
		}
		return s, nil
	}
	if reg, err := h.Registry(st.PID); err == nil {
		if !sameStart(reg.ProcStart, started) {
			return nil, ErrNoSession // the pid is another process's now
		}
		s.ID, s.Config = reg.ID, reg.Config
		s.Activity, s.WaitingFor, s.ActivityAt = reg.Status, reg.WaitingFor, reg.StatusAt
	}
	s.Account = accountOf(s.Config)
	return s, nil
}

const lstart = "Mon Jan 2 15:04:05 2006"

// codexFresh is how long after a Codex TUI starts Rex's first record of it
// may still change without a prompt: the record Rex keeps idle from the
// TUI's start until a prompt makes it work.
const codexFresh = 30 * time.Second

// codexPrompted says whether a Codex TUI has surely taken a prompt, as Rex's
// record of it says: working, done, or idle again well after it started.
// Idle soon after its start says nothing either way, a turn interrupted in
// its first seconds reading so too, so its thread is still looked for.
func codexPrompted(st rex.Status, started time.Time) bool {
	return st.State != "idle" || st.UpdatedAt.Sub(started) > codexFresh
}

func firstOf(s []string) string {
	if len(s) > 0 {
		return s[0]
	}
	return ""
}

// sameStart says whether the start a registration recorded is this
// process's. Claude Code writes it in UTC; a start in another zone or a form
// that does not parse is not taken as a different process, since a wrong
// "gone" would hide every live session.
func sameStart(recorded, started string) bool {
	at, err := time.ParseInLocation(lstart, Lstart(started), time.UTC)
	if recorded == "" || err != nil {
		return true
	}
	for _, zone := range []*time.Location{time.UTC, time.Local} {
		if r, err := time.ParseInLocation(lstart, Lstart(recorded), zone); err != nil {
			return true
		} else if r.Equal(at) {
			return true
		}
	}
	return false
}

// Lstart normalizes a process start as ps prints its lstart ("Thu Oct  2
// 10:52:29 2026" pads the day), so two readings of one process compare equal.
func Lstart(s string) string { return strings.Join(strings.Fields(s), " ") }

// Since is when the session's state last changed: Claude Code's own record
// when it keeps one, else Rex's.
func (s *Session) Since() time.Time {
	if s.Activity != "" && !s.ActivityAt.IsZero() {
		return s.ActivityAt
	}
	return s.Status.UpdatedAt
}

func accountOf(config string) string {
	switch {
	case config == "":
		return ""
	case filepath.Base(config) == ".claude":
		return "primary"
	default:
		return filepath.Base(config)
	}
}

// Transcript is the session's transcript path; "" until its first prompt
// creates the file.
func (s *Session) Transcript() string {
	if s.ID == "" || s.Config == "" {
		return ""
	}
	if s.HarnessName() == harness.Codex {
		return CodexRolloutPath(s.Config, s.ID)
	}
	if s.HarnessName() == harness.Agy {
		for _, name := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
			p := filepath.Join(s.Config, "brain", s.ID, ".system_generated", "logs", name)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
		return ""
	}
	return claudeTranscript(s.Config, s.ID)
}

// claudeTranscript is session id's transcript under config's projects, ""
// when it has none. Its folder is named for a directory, one of thousands on
// a machine in long use, so each is asked for the one file and none is
// listed: globbing them took 57 ms a look (2026-12-23), more than reading a
// transcript of 60 MB. One found is looked for again only once it is gone
// from there.
func claudeTranscript(config, id string) string {
	key := config + "\x00" + id
	if p, ok := claudePaths.Load(key); ok {
		if _, err := os.Lstat(p.(string)); err == nil {
			return p.(string)
		}
	}
	projects := filepath.Join(config, "projects")
	folders, _ := os.ReadDir(projects)
	for _, f := range folders {
		p := filepath.Join(projects, f.Name(), id+".jsonl")
		if _, err := os.Lstat(p); err == nil {
			claudePaths.Store(key, p)
			return p
		}
	}
	return ""
}

var claudePaths sync.Map // config directory and session id → transcript path

// Frontier reads where the session's conversation stands: from its
// transcript, or as that file read when last looked at, while it stands
// unwritten since.
func (s *Session) Frontier() (turn.Frontier, error) {
	return ReadTranscript(s.Transcript())
}

// ReadTranscript reads where the conversation whose transcript is path
// stands, live or closed alike: the one file for Claude Code and agy; a
// Codex thread's history across its continuations. Its reading is kept
// while the newest file stands as it was read: a continuation's history
// only grows at its end.
func ReadTranscript(path string) (turn.Frontier, error) {
	if path == "" {
		return turn.Frontier{}, nil
	}
	if IsCodexRollout(path) {
		files := CodexHistory(path)
		return frontiers.Read(files[len(files)-1], func() (turn.Frontier, error) { return turn.ReadHistory(files) })
	}
	return frontiers.Read(path, func() (turn.Frontier, error) { return turn.ReadFile(path) })
}

// Written is a question a wait can ask many times a second: whether the
// session's transcript holds something Frontier has not read. Each asking is
// a stat, since the file is found once. One the first prompt has yet to
// create is looked for at every fifth asking, as finding it asks every
// project folder. A rewind's new file, which only a Codex thread's owner
// starts, is left to the next Frontier.
func (s *Session) Written() func() bool {
	path, asked := "", 0
	return func() bool {
		if path == "" {
			if asked++; asked%5 != 1 {
				return false
			}
			if path = s.Transcript(); path == "" {
				return false
			}
			if IsCodexRollout(path) {
				files := CodexHistory(path)
				path = files[len(files)-1]
			}
		}
		return frontiers.Unread(path)
	}
}

var frontiers = filecache.Cache[turn.Frontier]{Clone: turn.Frontier.Clone}

// Machine is the Host of this machine.
type Machine struct {
	Home string
}

// Registry implements Host: the primary config directory, then each account's.
func (m Machine) Registry(pid int) (Registration, error) {
	dirs := []string{filepath.Join(m.Home, ".claude")}
	accounts, _ := filepath.Glob(filepath.Join(m.Home, ".claude-accounts", "*"))
	dirs = append(dirs, accounts...)
	for _, d := range dirs {
		b, err := os.ReadFile(filepath.Join(d, "sessions", strconv.Itoa(pid)+".json"))
		if err != nil {
			continue
		}
		if reg, err := ParseRegistration(b); err == nil {
			reg.Config = d
			return reg, nil
		}
	}
	return Registration{}, fmt.Errorf("no session registry for process %d", pid)
}

// lenient takes JSON as Claude Code and Codex write it.
var lenient = json.JoinOptions(jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true))

// ParseRegistration reads a sessions/<pid>.json file.
func ParseRegistration(b []byte) (Registration, error) {
	var raw struct {
		SessionID       string `json:"sessionId"`
		Status          string `json:"status"`
		WaitingFor      string `json:"waitingFor"`
		StatusUpdatedAt int64  `json:"statusUpdatedAt"` // milliseconds
		ProcStart       string `json:"procStart"`
	}
	if err := json.Unmarshal(b, &raw, lenient); err != nil {
		return Registration{}, err
	}
	if raw.SessionID == "" {
		return Registration{}, errors.New("no session id")
	}
	reg := Registration{ID: raw.SessionID, Status: raw.Status, WaitingFor: raw.WaitingFor, ProcStart: raw.ProcStart}
	if raw.StatusUpdatedAt > 0 {
		reg.StatusAt = time.UnixMilli(raw.StatusUpdatedAt)
	}
	return reg, nil
}

// Started implements Host.
func (Machine) Started(pid int) string {
	cmd := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "TZ=UTC", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return Lstart(string(out))
}

// Transcript implements Host. Checks Claude Code's projects directories first,
// then Antigravity CLI's brain directory, then Codex's sessions, which every
// Codex home shares.
func (m Machine) Transcript(id string) string {
	accounts, _ := filepath.Glob(filepath.Join(m.Home, ".claude-accounts", "*"))
	for _, config := range append([]string{filepath.Join(m.Home, ".claude")}, accounts...) {
		if p := claudeTranscript(config, id); p != "" {
			return p
		}
	}
	appData := filepath.Join(m.Home, ".gemini", "antigravity-cli")
	for _, name := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
		p := filepath.Join(appData, "brain", id, ".system_generated", "logs", name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if _, ok := CodexCreated(id); ok {
		return CodexRolloutPath(filepath.Join(m.Home, ".codex"), id)
	}
	return ""
}

// AgyConversation implements AgyHost by inspecting the process's open files
// for an Antigravity conversation database or brain directory.
func (m Machine) AgyConversation(pid int) (id, appData string) {
	appData = filepath.Join(m.Home, ".gemini", "antigravity-cli")
	out, err := exec.Command("lsof", "-a", "-p", strconv.Itoa(pid), "-Fn").Output()
	if err != nil {
		return "", appData
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if !strings.HasPrefix(line, "n") {
			continue
		}
		p := line[1:]
		if _, rest, ok := strings.Cut(p, "/conversations/"); ok {
			if base, _, ok := strings.Cut(rest, ".db"); ok && base != "" && !strings.Contains(base, "/") {
				return base, appData
			}
		}
		if _, rest, ok := strings.Cut(p, "/brain/"); ok && rest != "" {
			if cid, _, _ := strings.Cut(rest, "/"); len(cid) >= 32 {
				id = cid
			}
		}
	}
	return id, appData
}

// Cwd implements Host.
func (Machine) Cwd(pid int) string {
	out, err := exec.Command("lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn").Output()
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.HasPrefix(line, "n") {
			return line[1:]
		}
	}
	return ""
}

// Shells implements Host: Claude Code runs each Bash call as a child shell
// that sources its snapshot, so a turn that ended with background jobs still
// has such children.
func (Machine) Shells(pid int) []Shell {
	kids, err := exec.Command("pgrep", "-P", strconv.Itoa(pid)).Output()
	if err != nil {
		return nil
	}
	var out []Shell
	for k := range strings.FieldsSeq(string(kids)) {
		cmd := exec.Command("ps", "-ww", "-o", "lstart=,command=", "-p", k)
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		line, err := cmd.Output()
		if err != nil || !strings.Contains(string(line), "shell-snapshots") {
			continue
		}
		f := strings.Fields(string(line))
		if len(f) < 6 {
			continue
		}
		// lstart reads like "Thu Oct 22 10:52:29 2026".
		at, err := time.ParseInLocation(lstart, strings.Join(f[:5], " "), time.Local)
		if err != nil {
			continue
		}
		out = append(out, Shell{Started: at, Command: JobCommand(strings.Join(f[5:], " "))})
	}
	return out
}

// JobCommand is the command a Claude Code Bash shell runs, from its command
// line as ps prints it: the snapshot it sources and the setup around it are
// Claude Code's, and the job is the single-quoted word it evals, in which
// Claude Code writes a quote as a closing quote, then \' or "'" by version,
// then an opening one, and ps prints each newline as \012. A line that evals
// no such word is the job itself.
func JobCommand(line string) string {
	_, rest, ok := strings.Cut(line, "eval '")
	if !ok {
		return line
	}
	var b strings.Builder
	for {
		i := strings.IndexByte(rest, '\'')
		if i < 0 {
			return line
		}
		b.WriteString(rest[:i])
		rest = rest[i+1:]
		switch {
		case strings.HasPrefix(rest, `"'"'`):
			b.WriteByte('\'')
			rest = rest[len(`"'"'`):]
		case strings.HasPrefix(rest, `\''`):
			b.WriteByte('\'')
			rest = rest[len(`\''`):]
		default:
			return strings.ReplaceAll(b.String(), `\012`, "\n")
		}
	}
}

// Vim says whether the account whose config directory is config runs
// Claude Code's vim editor mode, as its settings say.
func Vim(config string) bool {
	var settings struct {
		EditorMode string `json:"editorMode"`
	}
	data, err := os.ReadFile(filepath.Join(config, "settings.json"))
	return err == nil && json.Unmarshal(data, &settings, lenient) == nil && settings.EditorMode == "vim"
}
