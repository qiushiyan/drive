package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/qiushiyan/clikit"
	"github.com/qiushiyan/clikit/clikittest"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/config"
	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/progress"
	"github.com/qiushiyan/drive/internal/testkit"
)

// TestMain points HOME and drive's directories at a sandbox.
func TestMain(m *testing.M) {
	dir, _ := os.MkdirTemp("", "drive-cmd-home")
	os.Setenv("HOME", dir)
	os.Setenv("DRIVE_STATE_DIR", filepath.Join(dir, "state"))
	os.Setenv("DRIVE_CONFIG_DIR", filepath.Join(dir, "config"))
	os.Unsetenv("CLAUDE_PRIMARY_NAME") // the owner's shell's, not the tests'
	os.Unsetenv("HEADROOM_PRIMARY_NAME")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// A document's bytes are the same on every run, and a screen's that are not
// UTF-8 do not cost it.
func TestADocumentPrintsWhateverAScreenShows(t *testing.T) {
	var out strings.Builder
	if err := writeJSON(&out, map[string]any{"screen": "caf\xe9", "by_key": map[string]int{"b": 1, "a": 2}}); err != nil {
		t.Fatal(err)
	}
	if want := "{\n  \"by_key\": {\n    \"a\": 2,\n    \"b\": 1\n  },\n  \"screen\": \"caf\uFFFD\"\n}\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

// gwtWorld answers as gwt does for the branches the contract's sessions were
// on: pool-drain merged, pool-drain-spike not. A removed branch has no verdict
// any more. Every session's transcript shows the same build and review, and
// no pull request.
type gwtWorld struct{ removed map[string]bool }

func (gwtWorld) Summaries(ids []string) (map[string]progress.SummaryRead, error) {
	read := map[string]progress.SummaryRead{}
	at := func(h, m int) time.Time { return time.Date(2026, 10, 23, h, m, 0, 0, time.UTC) }
	back := at(0, 50)
	for _, id := range ids {
		read[id] = progress.SummaryRead{
			Stages: []progress.Stage{
				{Name: "spec"},
				{Name: "build", Step: &progress.Step{At: at(0, 10), Kind: "snippet", Name: "implement-now"}, Commits: 4},
				{Name: "review", Step: &progress.Step{At: at(0, 40), Kind: "round", Name: "review-r1", CollectedAt: &back}, Commits: 1,
					Asked: []progress.Step{{At: at(0, 55), Kind: "snippet", Name: "strategic-review-brief"}}},
				{Name: "verify", Step: &progress.Step{At: at(0, 39), Kind: "snippet", Name: "verify"}, Commits: 1},
				{Name: "docs"},
			},
			Commits: 4, CommitAt: at(0, 52)}
	}
	return read, nil
}
func (gwtWorld) Commits(string) ([]progress.Commit, error) { return nil, nil }
func (gwtWorld) PR(progress.PRRef) (progress.PR, error)    { return progress.PR{}, nil }
func (g gwtWorld) Remove(_, branch string) error {
	g.removed[branch] = true
	return nil
}
func (g gwtWorld) Landed(_ string, branches []string, _ []progress.Commit) (progress.Landing, error) {
	merged := map[string]bool{"pool-drain-spike": false}
	if !g.removed["pool-drain"] {
		merged["pool-drain"] = true
	}
	return progress.Landing{Trunk: "main", Branches: branches, Merged: merged}, nil
}

// fake is drive wired to a fake world, as main wires it to this machine.
func fake(w *testkit.World) clikit.App {
	a := app
	gwt := gwtWorld{removed: map[string]bool{}}
	a.Options = append(slices.Clone(app.Options), kong.Bind(wiring(func(cfg config.Config) *drive.Driver {
		return &drive.Driver{Term: w, Host: w, Store: batch.Store{Dir: cfg.StateDir}, Cfg: cfg, Progress: gwt,
			Watches: &testkit.Watches{}, Self: "/bin/drive", Now: w.Clock.Now, Sleep: w.Clock.Sleep}
	})))
	return a
}

// fakeAs is fake run from inside a Claude Code session, as the caller's
// environment names it. The watches persist across commands, as a
// machine's do.
func fakeAs(w *testkit.World, caller drive.Caller) clikit.App {
	a := app
	gwt := gwtWorld{removed: map[string]bool{}}
	watches := &testkit.Watches{}
	a.Options = append(slices.Clone(app.Options), kong.Bind(wiring(func(cfg config.Config) *drive.Driver {
		return &drive.Driver{Term: w, Host: w, Store: batch.Store{Dir: cfg.StateDir}, Cfg: cfg, Progress: gwt,
			Watches: watches, Self: "/bin/drive", Now: w.Clock.Now, Sleep: w.Clock.Sleep, Caller: caller}
	})))
	return a
}

// A command run inside a Claude Code or Antigravity CLI session in Rex knows
// that session from its environment, and one run anywhere else knows none.
func TestTheCallerIsTheClaudeCodeSessionTheEnvironmentNames(t *testing.T) {
	env := map[string]string{"CLAUDE_CODE_SESSION_ID": "s-1", "REX_BLOCK": "block:b-1"}
	got := callerFrom(func(k string) string { return env[k] }, "/home/q")
	if got != (drive.Caller{SID: "s-1", Block: "block:b-1", Config: "/home/q/.claude", Harness: "claude"}) {
		t.Fatalf("the primary account's directory when none is named: %+v", got)
	}
	agyEnv := map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "c-9", "REX_BLOCK": "block:b-9"}
	got = callerFrom(func(k string) string { return agyEnv[k] }, "/home/q")
	if got != (drive.Caller{SID: "c-9", Block: "block:b-9", Config: "/home/q/.gemini/antigravity-cli", Harness: "agy"}) {
		t.Fatalf("antigravity caller from env: %+v", got)
	}
	if got := callerFrom(func(string) string { return "" }, "/home/q"); got != (drive.Caller{}) {
		t.Fatalf("a shell outside any coding-agent CLI names no session: %+v", got)
	}
}

// cli runs drive as main does, returning its exit status and output.
func cli(a clikit.App, args ...string) (int, string, string) {
	r := clikittest.Run(a, upgrade(args)...)
	return r.Code, r.Stdout, r.Stderr
}

var viewForm = regexp.MustCompile(`view: (\S+@[0-9a-f]{8})`)

// park --until takes a duration from now, or a date or a date and time in the
// batch's zone; a bare date is its midnight.
func TestParkUntilReadsADurationOrADate(t *testing.T) {
	zone, _ := time.LoadLocation("Europe/London")
	now := time.Date(2026, 11, 4, 12, 0, 30, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"4h":               time.Date(2026, 11, 4, 16, 0, 0, 0, time.UTC),
		"90m":              time.Date(2026, 11, 4, 13, 30, 0, 0, time.UTC),
		"2026-11-06":       time.Date(2026, 11, 6, 0, 0, 0, 0, zone),
		"2026-11-06 09:00": time.Date(2026, 11, 6, 9, 0, 0, 0, zone),
	} {
		got, err := parseUntil(in, zone, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("%q: %v %v, want %v", in, got, err, want)
		}
	}
	if _, err := parseUntil("Friday", zone, now); err == nil {
		t.Error("a weekday is no date")
	}
}
