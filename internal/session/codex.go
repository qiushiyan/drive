package session

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qiushiyan/drive/internal/turn"
)

// CodexHost is an optional Host capability for locating the Codex thread a
// TUI process shows, and the Codex home (CODEX_HOME) it runs under.
type CodexHost interface {
	// CodexThread is the thread the TUI with pid shows: known, the thread
	// drive bound it to, while it is one this TUI can show; else the one
	// its command line resumes, or the one inferred for it. fresh says the
	// TUI looks never to have taken a prompt, so finding no thread, or one
	// timing cannot tell, is no thread yet rather than an error. An error is
	// a TUI whose thread cannot be told.
	CodexThread(pid int, known string, fresh bool) (id, home string, err error)
	// CodexThreadOf is the thread the TUI with pid could show whose first
	// prompt is text and arrived from since on, when exactly one is: what
	// drive typed as a session's first prompt binds it. ambiguous says more
	// than one is, which binds none.
	CodexThreadOf(pid int, text string, since time.Time) (id string, ambiguous bool)
}

// CodexUnknown is a Codex TUI whose thread cannot be told, and why.
type CodexUnknown struct{ Why string }

func (e *CodexUnknown) Error() string {
	return "which Codex conversation it shows cannot be told: " + e.Why
}

// Codex's TUI is a client of a shared app-server daemon, which runs each
// thread and writes its rollout, so no file of the TUI's names its thread
// and Codex's hooks run in the daemon, not the pane. drive knows a TUI's
// thread exactly in two ways: a resumed TUI names it on its command line,
// and a session drive opened is bound to the thread whose first prompt is
// the line drive typed into it (CodexThreadOf), which the batch records.
// Only a TUI drive did not start, or not yet prompted, is inferred: its
// thread was created in its directory from its start on, and the thread id
// (a UUIDv7) says when. The rollout appears only once the thread's first
// prompt lands.

// codexWindow is how long after a TUI starts its thread may be created: the
// cx launcher and Codex's start take about a second with the daemon
// running, longer while one starts.
const codexWindow = 10 * time.Second

// CodexTUI is one running Codex TUI as its process shows it.
type CodexTUI struct {
	PID     int
	Started time.Time // to the second, as ps gives it
	Cwd     string
	Resumes string // the thread its command line resumes, "" for a fresh one
	// Unnamed says it resumes a thread its command line does not name: the
	// picker, --last, or a session name.
	Unnamed bool
}

// CodexRollout is one Codex thread's rollout, by its first row. Every
// account's home shares one sessions directory, so a rollout names no home.
type CodexRollout struct {
	ID      string
	Created time.Time
	Cwd     string
	Path    string
}

// ClaimCodexThreads infers which thread each fresh TUI shows, from when the
// threads in their directory were created: a TUI's thread is created after
// it started (ps rounds the start down to the second) and within
// codexWindow of it. Nothing says whether another TUI has taken a prompt,
// so its thread may not exist yet, and one that exited leaves its thread
// behind: a TUI's thread is told only when it is the one thread the TUI
// could have created, and no other TUI's thread is told as that same one.
// Any other TUI with a thread it could have created is ambiguous, as two
// started close together, or one beside a neighbour that left its thread,
// are. A TUI resumed by name shows the thread it names, which no fresh one
// takes.
func ClaimCodexThreads(tuis []CodexTUI, rollouts []CodexRollout) (claims map[int]string, ambiguous map[int]bool) {
	claims, ambiguous = map[int]string{}, map[int]bool{}
	resumed := map[string]bool{}
	for _, t := range tuis {
		if t.Resumes != "" {
			claims[t.PID], resumed[t.Resumes] = t.Resumes, true
		}
	}
	by := map[string][]int{} // thread → the fresh TUIs it is the one thread of
	for _, t := range tuis {
		if t.Resumes != "" || t.Unnamed {
			continue
		}
		var mine []string
		for _, r := range rollouts {
			if !resumed[r.ID] && !r.Created.Before(t.Started) && !r.Created.After(t.Started.Add(codexWindow)) && sameDir(r.Cwd, t.Cwd) {
				mine = append(mine, r.ID)
			}
		}
		switch len(mine) {
		case 0:
		case 1:
			by[mine[0]] = append(by[mine[0]], t.PID)
		default:
			ambiguous[t.PID] = true
		}
	}
	for id, pids := range by {
		for _, pid := range pids {
			if len(pids) == 1 {
				claims[pid] = id
			} else {
				ambiguous[pid] = true
			}
		}
	}
	return claims, ambiguous
}

func sameDir(a, b string) bool {
	if a == b {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// CodexCreated is when a Codex thread was created, from its id: a UUIDv7,
// whose first 48 bits are the Unix time in milliseconds.
func CodexCreated(id string) (time.Time, bool) {
	h := strings.ReplaceAll(id, "-", "")
	if len(h) < 12 {
		return time.Time{}, false
	}
	b, err := hex.DecodeString(h[:12])
	if err != nil {
		return time.Time{}, false
	}
	var ms int64
	for _, x := range b {
		ms = ms<<8 | int64(x)
	}
	return time.UnixMilli(ms), true
}

// CodexRolloutPath is the rollout of thread id under home's sessions,
// filed by the day it was created; "" until its first prompt writes it.
func CodexRolloutPath(home, id string) string {
	key := home + "\x00" + id
	if p, ok := rolloutPaths.Load(key); ok {
		return p.(string)
	}
	var found []string
	if at, ok := CodexCreated(id); ok {
		for _, day := range []time.Time{at, at.Add(-24 * time.Hour), at.Add(24 * time.Hour)} {
			found, _ = filepath.Glob(filepath.Join(home, "sessions", day.Local().Format("2006/01/02"), "rollout-*-"+id+".jsonl"))
			if len(found) > 0 {
				break
			}
		}
	}
	if len(found) == 0 {
		found, _ = filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+id+".jsonl"))
	}
	if len(found) == 0 {
		return ""
	}
	rolloutPaths.Store(key, found[0])
	return found[0]
}

var rolloutPaths sync.Map // home and thread id → rollout path, which never moves

// CodexHistory is the files a Codex thread's history is read from: its
// rollout, then each continuation a rewind wrote beside it
// (rollout-<time>-<thread>_<continuation>.jsonl, in the sessions folder of
// the day it was written), oldest first.
func CodexHistory(rollout string) []string {
	base := strings.TrimSuffix(filepath.Base(rollout), ".jsonl")
	if len(base) < 36 || strings.Contains(base[len(base)-36:], "_") {
		return []string{rollout}
	}
	sessions := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(rollout))))
	more, _ := filepath.Glob(filepath.Join(sessions, "*", "*", "*", "rollout-*-"+base[len(base)-36:]+"_*.jsonl"))
	slices.SortFunc(more, func(a, b string) int {
		at, _ := CodexCreated(continuation(a))
		bt, _ := CodexCreated(continuation(b))
		return at.Compare(bt)
	})
	return append([]string{rollout}, more...)
}

// continuation is the id a continuation's file name ends with.
func continuation(path string) string {
	_, id, _ := strings.Cut(strings.TrimSuffix(filepath.Base(path), ".jsonl"), "_")
	return id
}

// IsCodexRollout says whether path names a Codex rollout.
func IsCodexRollout(path string) bool {
	return strings.HasPrefix(filepath.Base(path), "rollout-") && strings.HasSuffix(path, ".jsonl") &&
		filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(path))))) == "sessions"
}

// codexRollouts are the user threads home's rollouts record as created
// between from and until, by their first row: a sub-agent's thread and a
// codex exec run are no TUI's.
func codexRollouts(home string, from, until time.Time) []CodexRollout {
	var out []CodexRollout
	seen := map[string]bool{}
	for day := from.Local(); !day.After(until.Local().Add(24 * time.Hour)); day = day.Add(24 * time.Hour) {
		dir := filepath.Join(home, "sessions", day.Format("2006/01/02"))
		if seen[dir] {
			continue
		}
		seen[dir] = true
		names, _ := filepath.Glob(filepath.Join(dir, "rollout-*.jsonl"))
		for _, p := range names {
			id, ok := rolloutThread(p)
			if !ok {
				continue // a continuation: its thread's own rollout stands for it
			}
			created, ok := CodexCreated(id)
			if !ok || created.Before(from) || created.After(until) {
				continue
			}
			meta, ok := codexMeta(p)
			if !ok || meta.ThreadSource == "subagent" || string(meta.Source) == `"exec"` {
				continue
			}
			out = append(out, CodexRollout{ID: id, Created: created, Cwd: meta.Cwd, Path: p})
		}
	}
	return out
}

type codexSessionMeta struct {
	Cwd          string          `json:"cwd"`
	ThreadSource string          `json:"thread_source"`
	Source       json.RawMessage `json:"source"`
}

// codexMeta reads a rollout's first row, its session_meta, which never
// changes once written.
func codexMeta(path string) (codexSessionMeta, bool) {
	if m, ok := metas.Load(path); ok {
		return m.(codexSessionMeta), true
	}
	f, err := os.Open(path)
	if err != nil {
		return codexSessionMeta{}, false
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return codexSessionMeta{}, false // not written whole yet
	}
	var row struct {
		Type    string           `json:"type"`
		Payload codexSessionMeta `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil || row.Type != "session_meta" {
		return codexSessionMeta{}, false
	}
	metas.Store(path, row.Payload)
	return row.Payload, true
}

var metas sync.Map // rollout path → its session_meta

// rolloutThread is the thread a rollout's file name names,
// rollout-<YYYY-MM-DDTHH-MM-SS>-<thread>.jsonl; false for a continuation,
// which names its thread and its own id.
func rolloutThread(path string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSuffix(filepath.Base(path), ".jsonl"), "rollout-")
	if !ok || len(rest) != len("2006-01-02T15-04-05-")+36 {
		return "", false
	}
	id := rest[len("2006-01-02T15-04-05-"):]
	return id, isUUID(id)
}

// codexFound holds the thread each TUI process was found to show, by pid,
// for as long as that pid is the process that started then: a TUI shows
// one thread for its life, unless its owner types /new.
var codexFound sync.Map

type codexClaim struct{ started, id string }

// CodexThread implements CodexHost.
func (m Machine) CodexThread(pid int, known string, fresh bool) (id, home string, err error) {
	home = m.codexHome(pid)
	me, ok := m.codexTUI(pid)
	if !ok {
		return "", home, nil
	}
	started := me.Started.Format(lstart)
	if v, ok := codexFound.Load(pid); ok && v.(codexClaim).started == started && (known == "" || known == v.(codexClaim).id) {
		return v.(codexClaim).id, home, nil
	}
	defer func() {
		if id != "" && err == nil {
			codexFound.Store(pid, codexClaim{started: started, id: id})
		}
	}()
	switch {
	case me.Resumes != "":
		return me.Resumes, home, nil
	case me.Unnamed:
		return "", home, &CodexUnknown{Why: "it resumed a conversation its command line does not name (the picker, --last or a session name)"}
	}
	me.Cwd = m.Cwd(pid)
	if known != "" && m.couldShow(home, me, known) {
		return known, home, nil
	}
	// Only TUIs that could have created the same threads matter: those
	// started near it in its directory, on any account.
	group := []CodexTUI{me}
	for _, t := range m.codexTUIs() {
		if t.PID == me.PID || t.Started.Sub(me.Started).Abs() > codexWindow {
			continue
		}
		if t.Cwd = m.Cwd(t.PID); sameDir(t.Cwd, me.Cwd) {
			group = append(group, t)
		}
	}
	slices.SortFunc(group, func(a, b CodexTUI) int { return a.Started.Compare(b.Started) })
	claims, ambiguous := ClaimCodexThreads(group, codexRollouts(home, group[0].Started, group[len(group)-1].Started.Add(codexWindow)))
	if ambiguous[pid] && fresh {
		return "", home, nil // most likely no prompt yet, so no thread of its own to tell
	}
	if ambiguous[pid] {
		var near []string
		for _, t := range group {
			if t.PID != pid {
				near = append(near, strconv.Itoa(t.PID))
			}
		}
		return "", home, &CodexUnknown{Why: fmt.Sprintf("another Codex TUI (process %s) started within %s of it in %s, and when the threads there were created does not tell which is whose",
			strings.Join(near, ", "), codexWindow, me.Cwd)}
	}
	return claims[pid], home, nil
}

// couldShow says whether TUI me can show thread id: a thread of its
// directory created after it started.
func (m Machine) couldShow(home string, me CodexTUI, id string) bool {
	created, ok := CodexCreated(id)
	if !ok || created.Before(me.Started) {
		return false
	}
	p := CodexRolloutPath(home, id)
	if p == "" {
		return false
	}
	meta, ok := codexMeta(p)
	return ok && sameDir(meta.Cwd, me.Cwd)
}

// CodexThreadOf implements CodexHost. A thread whose first prompt came
// before the line was typed is another session's that was sent the same
// line, whatever this TUI's own rollout has yet to show.
func (m Machine) CodexThreadOf(pid int, text string, since time.Time) (string, bool) {
	me, ok := m.codexTUI(pid)
	if !ok || me.Resumes != "" || me.Unnamed {
		return "", false
	}
	me.Cwd = m.Cwd(pid)
	var found []string
	for _, r := range codexRollouts(m.codexHome(pid), me.Started, time.Now().Add(time.Minute)) {
		if !sameDir(r.Cwd, me.Cwd) {
			continue
		}
		if first, at := firstPrompt(r.Path); first == strings.TrimSpace(text) && !at.Before(since.Add(-2*time.Second)) {
			found = append(found, r.ID)
		}
	}
	if len(found) != 1 {
		return "", len(found) > 1
	}
	return found[0], false
}

// firstPrompt is the text of a rollout's first prompt, as the reader reads
// it, and when it arrived; "" before one lands.
func firstPrompt(path string) (string, time.Time) {
	f, err := os.Open(path)
	if err != nil {
		return "", time.Time{}
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !strings.Contains(string(line), `"UserMessage"`) {
			continue
		}
		var row struct {
			Timestamp string `json:"timestamp"`
			Payload   struct {
				Type string `json:"type"`
				Item struct {
					Type    string          `json:"type"`
					Content json.RawMessage `json:"content"`
				} `json:"item"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &row) == nil && row.Payload.Type == "item_completed" && row.Payload.Item.Type == "UserMessage" {
			at, _ := time.Parse(time.RFC3339Nano, row.Timestamp)
			return strings.TrimSpace(turn.CodexText(row.Payload.Item.Content)), at
		}
	}
	return "", time.Time{}
}

// codexTUI is the Codex TUI with pid, as its process shows it.
func (m Machine) codexTUI(pid int) (CodexTUI, bool) {
	cmd := exec.Command("ps", "-ww", "-o", "pid=,tty=,lstart=,command=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "TZ=UTC", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return CodexTUI{}, false
	}
	tuis := ParseCodexTUIs(string(out), false)
	if len(tuis) != 1 {
		return CodexTUI{}, false
	}
	return tuis[0], true
}

// codexTUIs are the Codex TUIs running on this machine.
func (m Machine) codexTUIs() []CodexTUI {
	cmd := exec.Command("ps", "-axww", "-o", "pid=,tty=,lstart=,command=")
	cmd.Env = append(os.Environ(), "TZ=UTC", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return ParseCodexTUIs(string(out), true)
}

// ParseCodexTUIs reads the Codex TUIs from ps's "pid tty lstart command"
// lines, its lstart in UTC: codex processes that are no exec run, the
// daemon or another of its subcommands, and when atTTY, run at a terminal.
func ParseCodexTUIs(out string, atTTY bool) []CodexTUI {
	var tuis []CodexTUI
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		// pid tty Thu Oct 22 10:52:29 2026 command…
		if len(f) < 8 || atTTY && f[1] == "??" || filepath.Base(f[7]) != "codex" {
			continue
		}
		args := f[8:]
		if len(args) > 0 && slices.Contains([]string{"exec", "e", "app-server", "mcp", "mcp-server", "login", "logout", "apply", "sandbox", "debug", "completion", "cloud", "queue", "archive", "delete", "unarchive", "migrate-rollouts", "features"}, args[0]) {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		started, err := time.ParseInLocation(lstart, strings.Join(f[2:7], " "), time.UTC)
		if err != nil {
			continue
		}
		t := CodexTUI{PID: pid, Started: started}
		if len(args) > 0 && args[0] == "resume" {
			// codex resume [OPTIONS] [SESSION_ID] [PROMPT]: a UUID among
			// its words names the thread; the picker, --last and a session
			// name name none drive can read.
			t.Unnamed = true
			if i := slices.IndexFunc(args[1:], isUUID); i >= 0 {
				t.Resumes, t.Unnamed = args[1+i], false
			}
		}
		tuis = append(tuis, t)
	}
	return tuis
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	_, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	return err == nil && strings.Count(s, "-") == 4
}

// codexHome is the CODEX_HOME a process runs under, from its environment;
// ~/.codex, Codex's own default, when it sets none.
func (m Machine) codexHome(pid int) string {
	cmd := exec.Command("ps", "eww", "-o", "command=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, _ := cmd.Output()
	return CodexHomeOf(string(out), filepath.Join(m.Home, ".codex"))
}

// CodexHomeOf is the CODEX_HOME a process's command and environment, as ps
// eww prints them, set; def when it sets none.
func CodexHomeOf(psLine, def string) string {
	for f := range strings.FieldsSeq(psLine) {
		if home, ok := strings.CutPrefix(f, "CODEX_HOME="); ok && home != "" {
			return home
		}
	}
	return def
}
