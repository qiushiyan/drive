package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/turn"
)

func TestCodexCreatedReadsTheUUIDv7Time(t *testing.T) {
	// 0x01a274e6e34d ms is 2026-12-14T14:13:38.381Z, the second the rollout's name gives.
	at, ok := CodexCreated("01a274e6-e34d-78c0-8cde-610ac183d522")
	if !ok || !at.Equal(time.UnixMilli(0x01a274e6e34d)) || at.UTC().Format("15:04:05") != "14:13:38" {
		t.Fatalf("created = %s, %v", at.UTC(), ok)
	}
	if _, ok := CodexCreated("short"); ok {
		t.Fatal("a short id has no time")
	}
}

func TestClaimCodexThreads(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 14, 6, 38, 0, time.UTC)
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	ms := time.Millisecond
	cases := []struct {
		name      string
		tuis      []CodexTUI
		rollouts  []CodexRollout
		want      map[int]string
		ambiguous []int
	}{
		{
			name:     "a fresh TUI takes the thread created as it started, in its directory",
			tuis:     []CodexTUI{{PID: 10, Started: at(0), Cwd: "/w/a"}},
			rollouts: []CodexRollout{{ID: "other-dir", Created: at(800 * ms), Cwd: "/w/b"}, {ID: "mine", Created: at(900 * ms), Cwd: "/w/a"}, {ID: "too-late", Created: at(30 * time.Second), Cwd: "/w/a"}},
			want:     map[int]string{10: "mine"},
		},
		{
			// ps rounds a start down to the second, so no thread of a TUI's
			// is older than the start it reads: the newer TUI cannot take
			// the older one's thread (review r1, F1). The older could have
			// created either, as nothing says the newer has taken a prompt,
			// so it is not told.
			name:      "of TUIs started a second apart, the newer is told",
			tuis:      []CodexTUI{{PID: 11, Started: at(time.Second), Cwd: "/w/a"}, {PID: 10, Started: at(0), Cwd: "/w/a"}},
			rollouts:  []CodexRollout{{ID: "older", Created: at(900 * ms), Cwd: "/w/a"}, {ID: "newer", Created: at(1900 * ms), Cwd: "/w/a"}},
			want:      map[int]string{11: "newer"},
			ambiguous: []int{10},
		},
		{
			// Only the newer TUI's thread exists: the older one could have
			// created it too, so neither is told.
			name:      "a thread two TUIs could have created is neither's",
			tuis:      []CodexTUI{{PID: 10, Started: at(0), Cwd: "/w/a"}, {PID: 11, Started: at(3 * time.Second), Cwd: "/w/a"}},
			rollouts:  []CodexRollout{{ID: "newer", Created: at(3900 * ms), Cwd: "/w/a"}},
			want:      map[int]string{},
			ambiguous: []int{10, 11},
		},
		{
			// A neighbour that exited left its thread; which one is this
			// TUI's, timing cannot say (review r2, R1).
			name:      "a TUI beside a neighbour's left thread is not told",
			tuis:      []CodexTUI{{PID: 10, Started: at(0), Cwd: "/w/a"}},
			rollouts:  []CodexRollout{{ID: "neighbours", Created: at(500 * ms), Cwd: "/w/a"}, {ID: "mine", Created: at(900 * ms), Cwd: "/w/a"}},
			want:      map[int]string{},
			ambiguous: []int{10},
		},
		{
			// The spike's two TUIs, started in one second: which created
			// which thread, timing cannot say.
			name:      "two started in one second are not told",
			tuis:      []CodexTUI{{PID: 12, Started: at(0), Cwd: "/w/a"}, {PID: 11, Started: at(0), Cwd: "/w/a"}},
			rollouts:  []CodexRollout{{ID: "second", Created: at(838 * ms), Cwd: "/w/a"}, {ID: "first", Created: at(434 * ms), Cwd: "/w/a"}},
			want:      map[int]string{},
			ambiguous: []int{11, 12},
		},
		{
			name:     "a TUI resumed by name shows that thread, which no fresh one takes",
			tuis:     []CodexTUI{{PID: 10, Started: at(0), Cwd: "/w/a", Resumes: "old-thread"}, {PID: 11, Started: at(0), Cwd: "/w/a"}},
			rollouts: []CodexRollout{{ID: "old-thread", Created: at(500 * ms), Cwd: "/w/a"}, {ID: "fresh", Created: at(900 * ms), Cwd: "/w/a"}},
			want:     map[int]string{10: "old-thread", 11: "fresh"},
		},
		{
			name:     "a TUI resumed without a name takes nothing",
			tuis:     []CodexTUI{{PID: 10, Started: at(0), Cwd: "/w/a", Unnamed: true}},
			rollouts: []CodexRollout{{ID: "fresh", Created: at(900 * ms), Cwd: "/w/a"}},
			want:     map[int]string{},
		},
		{
			name:     "a thread older than the TUI's start is no fresh TUI's",
			tuis:     []CodexTUI{{PID: 10, Started: at(0), Cwd: "/w/a"}},
			rollouts: []CodexRollout{{ID: "before", Created: at(-100 * ms), Cwd: "/w/a"}},
			want:     map[int]string{},
		},
	}
	for _, c := range cases {
		got, ambiguous := ClaimCodexThreads(c.tuis, c.rollouts)
		if len(got) != len(c.want) || len(ambiguous) != len(c.ambiguous) {
			t.Errorf("%s: got %v ambiguous %v, want %v ambiguous %v", c.name, got, ambiguous, c.want, c.ambiguous)
			continue
		}
		for pid, id := range c.want {
			if got[pid] != id {
				t.Errorf("%s: pid %d took %q, want %q", c.name, pid, got[pid], id)
			}
		}
		for _, pid := range c.ambiguous {
			if !ambiguous[pid] {
				t.Errorf("%s: pid %d is not ambiguous", c.name, pid)
			}
		}
	}
}

// ps's lines as macOS prints them (pid tty lstart command): a TUI is a
// codex process at a terminal that is no exec run or daemon; a resume names
// its thread by its first word that is no option, and one by the picker,
// --last or a session name names none.
func TestParseCodexTUIs(t *testing.T) {
	out := `  50532 ttys012  Mon Dec 14 14:13:37 2026     codex
  18292 ttys013  Mon Dec 14 14:06:38 2026     codex Create a file notes/hello.txt and stop.
  23847 ttys014  Mon Dec 14 14:48:55 2026     codex resume 01a274fe-c9d7-7820-ad4b-8c029b291cce
  23850 ttys015  Mon Dec 14 14:49:00 2026     codex resume --model gpt-6.3-astra 01a274fe-c9d7-7820-ad4b-8c029b291cce
  23851 ttys016  Mon Dec 14 14:49:01 2026     codex resume --last
  23852 ttys017  Mon Dec 14 14:49:02 2026     codex resume
  23853 ttys018  Mon Dec 14 14:49:03 2026     codex resume review-of-9531
  45558 ??       Sat Dec 12 23:07:33 2026     /Users/example/.codex/packages/app-server-daemon/releases/0.177.4-aarch64-apple-darwin/bin/codex app-server --listen unix://
  24429 ttys019  Mon Dec 14 14:07:48 2026     codex exec resume --json --skip-git-repo-check -m gpt-6.3-astra
  25224 ??       Mon Dec 14 14:07:56 2026     /opt/homebrew/Caskroom/codex/0.177.4/bin/codex-code-mode-host --listen grpc+stdio://
  31478 ??       Mon Dec 14 10:43:47 2026     codex
`
	got := ParseCodexTUIs(out, true)
	want := map[int]CodexTUI{
		50532: {PID: 50532},
		18292: {PID: 18292},
		23847: {PID: 23847, Resumes: "01a274fe-c9d7-7820-ad4b-8c029b291cce"},
		23850: {PID: 23850, Resumes: "01a274fe-c9d7-7820-ad4b-8c029b291cce"},
		23851: {PID: 23851, Unnamed: true},
		23852: {PID: 23852, Unnamed: true},
		23853: {PID: 23853, Unnamed: true},
	}
	if len(got) != len(want) {
		t.Fatalf("TUIs = %+v", got)
	}
	for _, tui := range got {
		w, ok := want[tui.PID]
		if !ok || tui.Resumes != w.Resumes || tui.Unnamed != w.Unnamed || tui.Started.IsZero() {
			t.Errorf("pid %d: %+v, want %+v", tui.PID, tui, w)
		}
	}
	if got[0].Started != time.Date(2026, 12, 14, 14, 13, 37, 0, time.UTC) {
		t.Errorf("start = %s", got[0].Started)
	}
	if one := ParseCodexTUIs("  31478 ??       Mon Dec 14 10:43:47 2026     codex\n", false); len(one) != 1 {
		t.Errorf("a process asked for by pid is read wherever it runs: %+v", one)
	}
}

func TestCodexHomeOf(t *testing.T) {
	line := "codex TERM=xterm CODEX_HOME=/home/example/.codex-accounts/work@example.com REX_BLOCK=block:1"
	if got := CodexHomeOf(line, "/home/example/.codex"); got != "/home/example/.codex-accounts/work@example.com" {
		t.Errorf("home = %q", got)
	}
	if got := CodexHomeOf("codex TERM=xterm", "/home/example/.codex"); got != "/home/example/.codex" {
		t.Errorf("default home = %q", got)
	}
}

// A rollout is filed under the day its thread was created; a sub-agent's
// thread and a codex exec run in the same directory are no TUI's.
func TestCodexRollouts(t *testing.T) {
	home := t.TempDir()
	created := time.UnixMilli(0x01a274e6e34d)
	write := func(id, meta string) {
		dir := filepath.Join(home, "sessions", created.Local().Format("2006/01/02"))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		name := "rollout-" + created.Local().Format("2006-01-02T15-04-05") + "-" + id + ".jsonl"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"timestamp":"x","type":"session_meta","payload":`+meta+"}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("01a274e6-e34d-78c0-8cde-610ac183d522", `{"cwd":"/w/a","source":"vscode","thread_source":"user"}`)
	write("01a274e6-e34e-78c0-8cde-610ac183d523", `{"cwd":"/w/a","source":{"subagent":{}},"thread_source":"subagent"}`)
	write("01a274e6-e34f-78c0-8cde-610ac183d524", `{"cwd":"/w/a","source":"exec","thread_source":"user"}`)
	got := codexRollouts(home, created.Add(-time.Second), created.Add(time.Second))
	if len(got) != 1 || got[0].ID != "01a274e6-e34d-78c0-8cde-610ac183d522" || got[0].Cwd != "/w/a" {
		t.Fatalf("rollouts = %+v", got)
	}
	if p := CodexRolloutPath(home, got[0].ID); p != got[0].Path {
		t.Fatalf("rollout path = %q, want %q", p, got[0].Path)
	}
	if p := CodexRolloutPath(home, "01a274e6-ffff-78c0-8cde-610ac183d599"); p != "" {
		t.Fatalf("a thread with no rollout yet has a path: %q", p)
	}
}

// A rewind writes a continuation beside the thread's rollout. Every row
// carries its place in the thread's history (its ordinal), and the
// continuation's first row is the place the rewind went back to: the rows
// before it stand, everything from it on is the continuation's (seen live on
// Codex 0.177.3 to 0.178.0 with a session_meta history_base naming the same
// place, and on 0.179.0 with none, for a rewind to the first prompt). The
// thread reads as its newest file leaves it, live or closed.
func TestACodexThreadReadsAcrossItsContinuations(t *testing.T) {
	home := t.TempDir()
	day := filepath.Join(home, "sessions", "2026", "12", "14")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	// rows numbers each row from its first ordinal, as Codex does within a file.
	rows := func(from int, kinds ...string) string {
		var b strings.Builder
		for i, k := range kinds {
			fmt.Fprintf(&b, `{"timestamp":"2026-12-14T10:43:48.000Z","ordinal":%d,%s}`+"\n", from+i, k[1:len(k)-1])
		}
		return b.String()
	}
	meta := func(id string) string {
		return `{"type":"session_meta","payload":{"id":"` + id + `","cwd":"/w/a","source":"vscode","thread_source":"user"}}`
	}
	user := func(id, text string) string {
		return `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"` + id + `","content":[{"type":"text","text":"` + text + `"}]}}}`
	}
	agent := func(id, text string) string {
		return `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"` + id + `","content":[{"type":"Text","text":"` + text + `"}],"phase":"final_answer"}}}`
	}
	started := `{"type":"event_msg","payload":{"type":"task_started","turn_id":"t"}}`
	done := `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t"}}`
	aborted := `{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`
	prompts := func(f turn.Frontier) []string {
		var out []string
		for _, p := range f.Prompts {
			out = append(out, p.Text)
		}
		return out
	}
	read := func(path, want string) turn.Frontier {
		t.Helper()
		f, err := ReadTranscript(path)
		if err != nil {
			t.Fatalf("want prompts %s: %v", want, err)
		}
		if got := strings.Join(prompts(f), " | "); got != want {
			t.Fatalf("prompts %q, want %q", got, want)
		}
		return f
	}

	id := "01a27426-c663-7a70-a3e3-7e9eada87528"
	base := filepath.Join(day, "rollout-2026-12-14T10-43-47-"+id+".jsonl")
	// Places 0-4 are a finished turn; the rewind goes back to 5.
	write(t, base, rows(0, meta(id), started, user("u1", "build it"), agent("a1", "built"), done,
		started, user("u2", "recap"), aborted))
	if f := read(base, "build it | recap"); !f.Interrupted {
		t.Fatalf("before the rewind: not interrupted")
	}
	// Rewound, nothing sent yet: the history stands as it was before place 5.
	cont := filepath.Join(day, "rollout-2026-12-14T13-50-35-"+id+"_01a274d1-c99d-7213-bd1f-aed4d28a0270.jsonl")
	write(t, cont, rows(5, meta(id)))
	if f := read(base, "build it"); f.Interrupted || !f.Answered() || f.Reply.Text != "built" {
		t.Fatalf("rewound: interrupted %v answered %v reply %+v", f.Interrupted, f.Answered(), f.Reply)
	}
	write(t, cont, rows(5, meta(id), started, user("u3", "recap, please"), agent("a3", "here is the recap"), done,
		started, user("u4", "and the tests"), agent("a4", "tests run"), done))
	if f := read(base, "build it | recap, please | and the tests"); f.Interrupted || f.Reply.Text != "tests run" {
		t.Fatalf("after the rewind: interrupted %v reply %+v", f.Interrupted, f.Reply)
	}
	// A second rewind goes back into the first continuation, to place 10.
	later := filepath.Join(day, "rollout-2026-12-14T15-00-00-"+id+"_01a27515-0000-7000-8000-000000000001.jsonl")
	write(t, later, rows(10, meta(id), started, user("u5", "and the docs"), agent("a5", "docs written"), done))
	if got := CodexHistory(base); len(got) != 3 || got[1] != cont || got[2] != later {
		t.Fatalf("history = %v", got)
	}
	read(base, "build it | recap, please | and the docs")
	// A continuation with no whole first row yet says nothing.
	again := filepath.Join(day, "rollout-2026-12-14T16-00-00-"+id+"_01a27515-0000-7000-8000-000000000002.jsonl")
	write(t, again, `{"timestamp":"2026-12-14T16:00:00.000Z","ordinal":2,"type":"sess`)
	read(base, "build it | recap, please | and the docs")
	// One whose rows carry no place starts the history over, so a Codex that
	// stops numbering them still reads as its newest file says.
	write(t, again, `{"type":"event_msg","payload":{"type":"task_started","turn_id":"t"}}`+"\n"+user("u6", "start over")+"\n"+agent("a6", "started over")+"\n"+done+"\n")
	if f := read(base, "start over"); f.Reply.Text != "started over" {
		t.Fatalf("unnumbered: reply %+v", f.Reply)
	}

	// Codex 0.179.0 rewinding to a thread's first prompt: a lone continuation
	// from place 0, its session_meta naming no history_base.
	first := "01a28e00-eed3-7652-a041-9049d72f4b01"
	orig := filepath.Join(day, "rollout-2026-12-14T11-12-35-"+first+".jsonl")
	write(t, orig, rows(0, meta(first), started, user("u1", "review it"), done))
	write(t, filepath.Join(day, "rollout-2026-12-14T11-18-05-"+first+"_01a28e05-f71b-7a92-b215-79ba4e03edd6.jsonl"),
		rows(0, meta(first), started, user("u2", "review it, again"), agent("a2", "reviewed"), done))
	if f := read(orig, "review it, again"); f.Reply.Text != "reviewed" {
		t.Fatalf("rewound to the first prompt: reply %+v", f.Reply)
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A closed session's transcript is found by its id alone: Claude Code's
// projects first, then Codex's sessions, which a Claude id never names
// (review r1, F17).
func TestMachineTranscriptFindsACodexRollout(t *testing.T) {
	home := t.TempDir()
	m := Machine{Home: home}
	codexID := "01a274fe-c9d7-7820-ad4b-8c029b291cce"
	rollout := filepath.Join(home, ".codex", "sessions", "2026", "12", "14", "rollout-2026-12-14T14-39-44-"+codexID+".jsonl")
	claude := filepath.Join(home, ".claude", "projects", "proj", "6f1d2c3b-0000-4000-8000-000000000001.jsonl")
	for _, p := range []string{rollout, claude} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, p, "{}\n")
	}
	if got := m.Transcript(codexID); got != rollout {
		t.Errorf("codex id: %q", got)
	}
	if got := m.Transcript("6f1d2c3b-0000-4000-8000-000000000001"); got != claude {
		t.Errorf("claude id: %q", got)
	}
	if got := m.Transcript("01a274fe-0000-7000-8000-000000000000"); got != "" {
		t.Errorf("an id with no transcript: %q", got)
	}
}
