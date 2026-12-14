package session

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CodexHost is an optional Host capability for locating the Codex thread a
// TUI process shows, and the Codex home (CODEX_HOME) it runs under.
type CodexHost interface {
	CodexThread(pid int) (id, home string)
}

// Codex's TUI is a client of a shared app-server daemon, which runs each
// thread and writes its rollout, so no file of the TUI's names its thread
// and Codex's hooks run in the daemon, not the pane. A thread is the TUI's
// by what both record: a fresh TUI starts its thread within a second or two
// of starting, in the directory it runs in, and a resumed one names its
// thread on its command line. The rollout itself appears only once the
// thread's first prompt lands.

// codexWindow is how long after a TUI starts its thread may be created:
// about a second with the daemon running, longer while one starts.
const codexWindow = 10 * time.Second

// CodexTUI is one running Codex TUI as its process shows it.
type CodexTUI struct {
	PID     int
	Started time.Time
	Cwd     string
	Resumes string // the thread its command line resumes, "" for a fresh one
}

// CodexRollout is one Codex thread's rollout, by its first row. Every
// account's home shares one sessions directory, so a rollout names no home.
type CodexRollout struct {
	ID      string
	Created time.Time
	Cwd     string
	Path    string
}

// ClaimCodexThreads gives each TUI the thread it shows. A resumed TUI has
// the thread it names. A fresh one, newest first, takes the earliest thread
// no newer TUI took that was created in its directory from its start on,
// whichever account either runs on: a thread is never older than its TUI, so a newer TUI's thread
// is never an older one's, and an older TUI whose first prompt has not
// landed yet, which has no rollout, takes nobody's. Two started in one
// second, which ps cannot tell apart, take theirs in process order.
func ClaimCodexThreads(tuis []CodexTUI, rollouts []CodexRollout) map[int]string {
	out := map[int]string{}
	taken := map[string]bool{}
	for _, t := range tuis {
		if t.Resumes != "" {
			out[t.PID], taken[t.Resumes] = t.Resumes, true
		}
	}
	order := slices.Clone(tuis)
	slices.SortFunc(order, func(a, b CodexTUI) int {
		if c := b.Started.Compare(a.Started); c != 0 {
			return c // newest first
		}
		return a.PID - b.PID
	})
	byAge := slices.Clone(rollouts)
	slices.SortFunc(byAge, func(a, b CodexRollout) int { return a.Created.Compare(b.Created) })
	for _, t := range order {
		if t.Resumes != "" {
			continue
		}
		// ps gives the start to the second, so the thread may be up to a
		// second older than the start it reads.
		from, until := t.Started.Add(-time.Second), t.Started.Add(codexWindow)
		for _, r := range byAge {
			if taken[r.ID] || r.Created.Before(from) || r.Created.After(until) || !sameDir(r.Cwd, t.Cwd) {
				continue
			}
			out[t.PID], taken[r.ID] = r.ID, true
			break
		}
	}
	return out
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
			base := strings.TrimSuffix(filepath.Base(p), ".jsonl")
			if len(base) < 36 {
				continue
			}
			id := base[len(base)-36:]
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

// codexFound holds the thread each TUI process was found to show, by pid,
// for as long as that pid is the process that started then: a TUI shows
// one thread for its life, unless its owner types /new.
var codexFound sync.Map

type codexClaim struct{ started, id, home string }

// CodexThread implements CodexHost: the thread the TUI with this pid shows,
// "" until its first prompt writes the rollout, and the home it runs under.
func (m Machine) CodexThread(pid int) (id, home string) {
	started := m.Started(pid)
	if v, ok := codexFound.Load(pid); ok && v.(codexClaim).started == started {
		return v.(codexClaim).id, v.(codexClaim).home
	}
	defer func() {
		if id != "" && started != "" {
			codexFound.Store(pid, codexClaim{started: started, id: id, home: home})
		}
	}()
	home = m.codexHome(pid)
	tuis := m.codexTUIs()
	i := slices.IndexFunc(tuis, func(t CodexTUI) bool { return t.PID == pid })
	if i < 0 {
		return "", home
	}
	me := tuis[i]
	if me.Resumes != "" {
		return me.Resumes, home
	}
	// Only TUIs that could take the same threads matter: those started
	// near it in its directory, on any account.
	me.Cwd = m.Cwd(pid)
	var group []CodexTUI
	for _, t := range tuis {
		if t.Started.Sub(me.Started).Abs() > codexWindow+time.Second {
			continue
		}
		if t.PID != me.PID {
			if t.Cwd = m.Cwd(t.PID); !sameDir(t.Cwd, me.Cwd) {
				continue
			}
		} else {
			t = me
		}
		group = append(group, t)
	}
	slices.SortFunc(group, func(a, b CodexTUI) int { return a.Started.Compare(b.Started) })
	from, until := group[0].Started.Add(-time.Second), group[len(group)-1].Started.Add(codexWindow)
	return ClaimCodexThreads(group, codexRollouts(home, from, until))[pid], home
}

// codexTUIs are the Codex TUIs running on this machine: codex processes at a
// terminal that are no exec run, by their process alone.
func (m Machine) codexTUIs() []CodexTUI {
	cmd := exec.Command("ps", "-axww", "-o", "pid=,tty=,lstart=,command=")
	cmd.Env = append(os.Environ(), "TZ=UTC", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var tuis []CodexTUI
	for line := range strings.SplitSeq(string(out), "\n") {
		f := strings.Fields(line)
		// pid tty Thu Oct 22 10:52:29 2026 command…
		if len(f) < 8 || f[1] == "??" || filepath.Base(f[7]) != "codex" {
			continue
		}
		args := f[8:]
		if len(args) > 0 && (args[0] == "exec" || args[0] == "e" || args[0] == "app-server") {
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
		if len(args) >= 2 && args[0] == "resume" && isUUID(args[1]) {
			t.Resumes = args[1]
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
	if out, err := cmd.Output(); err == nil {
		for f := range strings.FieldsSeq(string(out)) {
			if home, ok := strings.CutPrefix(f, "CODEX_HOME="); ok && home != "" {
				return home
			}
		}
	}
	return filepath.Join(m.Home, ".codex")
}
