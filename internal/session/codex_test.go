package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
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
		name     string
		tuis     []CodexTUI
		rollouts []CodexRollout
		want     map[int]string
	}{
		{
			name:     "a fresh TUI takes the thread created as it started, in its directory",
			tuis:     []CodexTUI{{PID: 10, Started: at(0), Cwd: "/w/a"}},
			rollouts: []CodexRollout{{ID: "other-dir", Created: at(800 * ms), Cwd: "/w/b"}, {ID: "mine", Created: at(900 * ms), Cwd: "/w/a"}, {ID: "too-late", Created: at(30 * time.Second), Cwd: "/w/a"}},
			want:     map[int]string{10: "mine"},
		},
		{
			// An older TUI whose first prompt has not landed has no rollout;
			// the newer one's thread is not its.
			name:     "an idle older TUI takes no newer TUI's thread",
			tuis:     []CodexTUI{{PID: 10, Started: at(0), Cwd: "/w/a"}, {PID: 11, Started: at(3 * time.Second), Cwd: "/w/a"}},
			rollouts: []CodexRollout{{ID: "newer", Created: at(3900 * ms), Cwd: "/w/a"}},
			want:     map[int]string{11: "newer"},
		},
		{
			name:     "both prompted, each takes its own",
			tuis:     []CodexTUI{{PID: 10, Started: at(0), Cwd: "/w/a"}, {PID: 11, Started: at(3 * time.Second), Cwd: "/w/a"}},
			rollouts: []CodexRollout{{ID: "older", Created: at(900 * ms), Cwd: "/w/a"}, {ID: "newer", Created: at(3900 * ms), Cwd: "/w/a"}},
			want:     map[int]string{10: "older", 11: "newer"},
		},
		{
			// ps reads both starts as the same second: process order decides.
			name:     "two started in one second take theirs in process order",
			tuis:     []CodexTUI{{PID: 12, Started: at(0), Cwd: "/w/a"}, {PID: 11, Started: at(0), Cwd: "/w/a"}},
			rollouts: []CodexRollout{{ID: "second", Created: at(1100 * ms), Cwd: "/w/a"}, {ID: "first", Created: at(838 * ms), Cwd: "/w/a"}},
			want:     map[int]string{11: "first", 12: "second"},
		},
		{
			name:     "a resumed TUI has the thread it names, which no fresh one takes",
			tuis:     []CodexTUI{{PID: 10, Started: at(0), Cwd: "/w/a", Resumes: "old-thread"}, {PID: 11, Started: at(0), Cwd: "/w/a"}},
			rollouts: []CodexRollout{{ID: "old-thread", Created: at(500 * ms), Cwd: "/w/a"}, {ID: "fresh", Created: at(900 * ms), Cwd: "/w/a"}},
			want:     map[int]string{10: "old-thread", 11: "fresh"},
		},
		{
			name:     "a thread older than the second ps reads is no fresh TUI's",
			tuis:     []CodexTUI{{PID: 10, Started: at(0), Cwd: "/w/a"}},
			rollouts: []CodexRollout{{ID: "before", Created: at(-2 * time.Second), Cwd: "/w/a"}},
			want:     map[int]string{},
		},
	}
	for _, c := range cases {
		got := ClaimCodexThreads(c.tuis, c.rollouts)
		if len(got) != len(c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
			continue
		}
		for pid, id := range c.want {
			if got[pid] != id {
				t.Errorf("%s: pid %d took %q, want %q", c.name, pid, got[pid], id)
			}
		}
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
