package progress

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/gitenv"
)

// fakeSteps puts a claude-steps on the PATH that prints out and exits with
// code, writing the arguments it was run with to the file returned.
func fakeSteps(t *testing.T, out string, code int) (args string) {
	t.Helper()
	bin := t.TempDir()
	args = filepath.Join(bin, "args")
	shim := fmt.Sprintf("#!/bin/sh\necho \"$@\" >> %s\ncat <<'EOF'\n%s\nEOF\n[ %d = 0 ] || echo 'claude-steps: error: summary could not name 1 of the 2 sessions asked' >&2\nexit %d\n", args, out, code, code)
	if err := os.WriteFile(filepath.Join(bin, "claude-steps"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return args
}

// summaryJSON is claude-steps summary --json as it prints it for five
// sessions: one whose stages it read, one it cannot name, one whose
// transcript it cannot read, one it finds none of, and one read in part.
const summaryJSON = `[
 {"ref":"s-1","id":"s-1","branch":"b","status":"ok","reads_left_out":1,"missed":[{"fact":"commits","count":2}],
  "stages":[
   {"name":"spec"},
   {"name":"build","step":{"at":"2026-10-29T11:46:53Z","kind":"snippet","name":"implement-now","via":"file"},"commits_since":4},
   {"name":"review","step":{"at":"2026-10-29T12:30:00Z","kind":"round","name":"review-r2","collected_at":"2026-10-29T12:40:00Z","outcome":"partial",
      "asked":{"at":"2026-10-29T12:29:00Z","kind":"snippet","name":"review-verify","via":"file"}},"commits_since":0,
      "asked_after":[{"at":"2026-10-29T13:00:00Z","kind":"snippet","name":"strategic-review-brief","via":"file"}]},
   {"name":"verify","step":{"at":"2026-10-29T14:00:00Z","kind":"mention","names":["pl-verify"],"text":"have we run pl-verify yet?"}},
   {"name":"docs","failed_after":[{"at":"2026-10-29T13:30:00Z","kind":"skill","name":"update-docs","via":"tool","failed":true}]}],
  "pull_requests":[
   {"at":"2026-10-21T15:00:00Z","repo":"planlab-ai/main","number":9520,"url":"https://github.com/planlab-ai/main/pull/9520","opened_here":true},
   {"at":"2026-10-21T16:00:00Z","repo":"planlab-ai/main","number":9531,"url":"https://github.com/planlab-ai/main/pull/9531"}],
  "commits":{"count":6,"latest":{"at":"2026-10-29T12:50:00Z","kind":"commit","text":"third"}}},
 {"ref":"ffffffff","error":"no session matches ffffffff"},
 {"ref":"s-3","id":"s-3","status":"unreadable","path":"/x"},
 {"ref":"s-4","id":"s-4","status":"missing","path":"/y"},
 {"ref":"s-5","id":"s-5","status":"partial","path":"/z","unread_lines":3,"stages":[{"name":"spec"}]},
 {"ref":"s-7","id":"s-7","status":"archived","stages":[{"name":"spec"}]}
]`

// A batch's summaries are one call, and claude-steps exits 1 when any one
// session cannot be named: the others keep theirs, and a session whose
// transcript cannot be read or found is that, never one in which nothing ran.
func TestSummariesKeepEachSessionsAnswer(t *testing.T) {
	args := fakeSteps(t, summaryJSON, 1)
	read, err := Tools{}.Summaries([]string{"s-1", "ffffffff", "s-3", "s-4", "s-5", "s-6"})
	if err != nil {
		t.Fatalf("a partial answer is an answer: %v", err)
	}
	if got, _ := os.ReadFile(args); string(got) != "summary --json s-1 ffffffff s-3 s-4 s-5 s-6\n" {
		t.Fatalf("one call for all of them: %q", got)
	}
	for id, want := range map[string]string{"ffffffff": "no session matches ffffffff", "s-3": "could not read its transcript", "s-4": "no transcript of it", "s-6": "no entry for it"} {
		if r := read[id]; r.Err == nil || !strings.Contains(r.Err.Error(), want) {
			t.Errorf("%s says why it has no summary, %q: %+v", id, want, r)
		}
	}
	if r := read["s-5"]; r.Err != nil || len(r.Lacks) != 1 || !strings.Contains(r.Lacks[0], "could not be read: 3") {
		t.Errorf("a transcript read in part says so beside its stages: %+v", r)
	}

	if r := read["s-7"]; r.Err != nil || len(r.Lacks) != 1 || r.Lacks[0] != `claude-steps read its transcript as "archived"` {
		t.Errorf("a status this drive does not know is said, never as lines unread: %+v", r)
	}

	s := read["s-1"]
	if s.Err != nil || s.Branch != "b" || s.Commits != 6 || s.CommitAt.Format(time.RFC3339) != "2026-10-29T12:50:00Z" {
		t.Fatalf("what it read: %+v", s)
	}
	if len(s.Lacks) != 2 || !strings.Contains(s.Lacks[0], "may have missed 2 × commits") || !strings.Contains(s.Lacks[1], "no run counted for it: 1 times") {
		t.Errorf("what it may lack: %q", s.Lacks)
	}
	var names []string
	for _, st := range s.Stages {
		names = append(names, st.Name)
	}
	if strings.Join(names, ",") != "spec,build,review,verify,docs" {
		t.Fatalf("every stage, in the configuration's order: %v", names)
	}
	build, review, verify, docs := s.Stages[1], s.Stages[2], s.Stages[3], s.Stages[4]
	if s.Stages[0].Step != nil || build.Step == nil || build.Step.Name != "implement-now" || build.Commits != 4 {
		t.Errorf("a stage with no step has none, and one with a step its commits: %+v", s.Stages[:2])
	}
	if st := review.Step; st == nil || st.Name != "review-r2" || st.CollectedAt == nil || st.Outcome != "partial" ||
		len(review.Asked) != 1 || review.Asked[0].Name != "strategic-review-brief" {
		t.Errorf("a run, how it went, and what was asked after: %+v", review)
	}
	if verify.Step == nil || !verify.Step.Mention() || review.Step.Mention() {
		t.Errorf("a prompt that only names a skill is told from a run: %+v", verify.Step)
	}
	if docs.Step != nil || len(docs.Failed) != 1 || !docs.Failed[0].Failed {
		t.Errorf("a stage tried and failed is told from one never tried: %+v", docs)
	}

	// claude-steps lists every pull request the session linked, each once, at
	// the time it was first linked; a builder that landed two lists both.
	if s.PR == nil || s.PR.Number != 9531 {
		t.Fatalf("the newest is the one status shows: %+v", s.PR)
	}
	if len(s.PRs) != 2 || s.PRs[0].Number != 9520 || s.PRs[1].Number != 9531 || !s.PRs[0].Opened || s.PRs[1].Opened {
		t.Fatalf("every one linked, in order, the one it opened told from the one it only named: %+v", s.PRs)
	}
}

// Named none, claude-steps answers for the session it runs in, which is the
// driver's own.
func TestSummariesOfNoSessionAskNothing(t *testing.T) {
	args := fakeSteps(t, summaryJSON, 0)
	if read, err := (Tools{}).Summaries(nil); len(read) != 0 || err != nil {
		t.Fatalf("%v %v", read, err)
	}
	if _, err := os.Stat(args); err == nil {
		t.Fatal("it ran claude-steps for no session")
	}
}

// A claude-steps that cannot answer at all says why.
func TestSummariesThatFailSayWhy(t *testing.T) {
	fakeSteps(t, "", 1)
	if _, err := (Tools{}).Summaries([]string{"s-1"}); err == nil || !strings.Contains(err.Error(), "could not name 1 of the 2") {
		t.Fatalf("%v", err)
	}
}

// The commits a landing is judged by come oldest first, each in its checkout.
func TestCommitsAreListedOldestFirst(t *testing.T) {
	args := fakeSteps(t, `{"events":[{"at":"2026-10-21T15:30:00Z","kind":"commit","text":"second","dir":"/w/b"},{"at":"2026-10-21T14:00:00Z","kind":"commit","text":"first","dir":"/w/a"},`+
		`{"at":"2026-10-21T15:40:00Z","kind":"snippet"},{"at":"2026-10-21T15:50:00Z","kind":"commit","text":"third","dir":"/w/a"}]}`, 0)
	commits, err := Tools{}.Commits("s-1")
	if err != nil || len(commits) != 3 || commits[0].Dir != "/w/a" || commits[1].Text != "second" || commits[2].Dir != "/w/a" {
		t.Fatalf("%+v %v", commits, err)
	}
	if got, _ := os.ReadFile(args); string(got) != "show s-1 --json\n" {
		t.Fatalf("%q", got)
	}
}

// gwt exits 1 when one branch cannot be judged, such as one already
// removed, and still prints its verdict on the rest.
func TestLandedReadsVerdictsWhenOneBranchCannotBeJudged(t *testing.T) {
	bin := t.TempDir()
	out := `{"trunk":{"name":"main"},"branches":[{"branch":"shout","merged":true},{"branch":"gone","merged":null,"error":"no local branch gone"},{"branch":"park","merged":false}]}`
	shim := "#!/bin/sh\necho '" + out + "'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "gwt"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	l, err := Tools{}.Landed(t.TempDir(), []string{"shout", "gone", "park"}, nil)
	if err != nil || l.Trunk != "main" || !l.Merged["shout"] || l.Merged["park"] {
		t.Fatalf("the verdicts it gave: %+v %v", l, err)
	}
	if _, judged := l.Merged["gone"]; judged {
		t.Fatalf("a branch it could not judge has no verdict: %+v", l)
	}
}

// gwt names a remote trunk as its remote-tracking branch (gwt trunk --json:
// "origin/<branch> for a remote trunk, else a local branch"), and a session
// that worked in the main checkout names the local branch, which is the
// trunk all the same: no cleanup or merge count takes it for the session's
// work.
func TestLandedNamesTheTrunkAsTheLocalBranch(t *testing.T) {
	for _, tc := range []struct{ trunk, want string }{
		{`{"name":"origin/develop","commit":"829fd16c","remote":"origin","stale":true}`, "develop"},
		{`{"name":"upstream/release/2026","commit":"829fd16c","remote":"upstream"}`, "release/2026"},
		{`{"name":"main","commit":"829fd16c"}`, "main"},
	} {
		bin := t.TempDir()
		out := `{"trunk":` + tc.trunk + `,"branches":[{"branch":"develop","commit":"4fce83d6","merged":true}]}`
		if err := os.WriteFile(filepath.Join(bin, "gwt"), []byte("#!/bin/sh\necho '"+out+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		l, err := Tools{}.Landed(t.TempDir(), []string{"develop"}, nil)
		if err != nil || l.Trunk != tc.want {
			t.Errorf("trunk %s: %q %v, want %q", tc.trunk, l.Trunk, err, tc.want)
		}
	}
}

// A session's newest commit is found by its subject in the repository and
// judged by its id, which a closeout's removal of the branch leaves in place.
func TestLandedJudgesTheNewestCommitByItsId(t *testing.T) {
	repo := t.TempDir()
	t0 := time.Now().Add(-time.Hour).Truncate(time.Second)
	at := t0
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		date := at.Format(time.RFC3339)
		cmd.Env = append(gitenv.Env(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
			"GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "Add --shout")
	sha := git("rev-parse", "HEAD")
	at = t0.Add(time.Minute) // another session's commit, nearer the time the transcript saw this one
	git("commit", "-q", "--allow-empty", "-m", "Add CHANGELOG.md")
	bin := t.TempDir()
	// gwt answers each target it is given as merged.
	shim := "#!/bin/sh\nshift\nprintf '{\"trunk\":{\"name\":\"main\"},\"branches\":['\nsep=\nfor a in \"$@\"; do [ \"$a\" = --json ] && continue; printf '%s{\"branch\":\"%s\",\"merged\":true}' \"$sep\" \"$a\"; sep=,; done\nprintf ']}\\n'\n"
	if err := os.WriteFile(filepath.Join(bin, "gwt"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	l, err := Tools{}.Landed(repo, nil, []Commit{{At: t0.Add(50 * time.Second), Text: "Add --shout", Dir: filepath.Join(repo, "gone")}})
	if err != nil || l.Commit != sha || !l.Merged[sha] {
		t.Fatalf("its newest commit, by id: %+v %v (want %s)", l, err, sha)
	}
}

// A branch gwt failed on is no branch that has gone: only one it found no such
// branch for has.
func TestLandedTellsAFailureFromABranchThatHasGone(t *testing.T) {
	bin := t.TempDir()
	out := `{"trunk":{"name":"main"},"branches":[{"branch":"odd","merged":null,"error":"bad object"},{"branch":"gone","merged":null,"error":"no local branch gone"}]}`
	shim := "#!/bin/sh\necho '" + out + "'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "gwt"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	l, err := Tools{}.Landed(t.TempDir(), []string{"odd", "gone"}, nil)
	if err != nil || l.Errors["odd"] != "bad object" || l.Errors["gone"] != "" {
		t.Fatalf("%+v %v", l, err)
	}
}

// Nothing to judge is an answer, not a failure: the session named no branch.
func TestLandedWithNothingToJudgeSaysSo(t *testing.T) {
	if _, err := (Tools{}).Landed(t.TempDir(), nil, nil); !errors.Is(err, ErrNothingToJudge) {
		t.Fatalf("%v", err)
	}
}

// Removing runs gwt in the session's checkout, and a refusal comes back as gwt's
// own reason for it, without its prefix.
func TestRemoveRunsGwtInTheCheckout(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	log := filepath.Join(bin, "called")
	shim := "#!/bin/sh\npwd > '" + log + "'\necho \"$@\" >> '" + log + "'\n[ \"$2\" = bad ] && { echo noise >&2; echo 'gwt: error: bad: has uncommitted work' >&2; exit 1; }\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "gwt"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := (Tools{}).Remove(dir, "fine"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(log)
	if lines := strings.Split(strings.TrimSpace(string(got)), "\n"); len(lines) != 2 || lines[0] != dir || lines[1] != "remove fine" {
		t.Fatalf("%q", got)
	}
	if err := (Tools{}).Remove(dir, "bad"); err == nil || err.Error() != "bad: has uncommitted work" {
		t.Fatalf("%v", err)
	}
}

// A lookup that hangs is killed at its limit and says so, rather than
// holding whatever waits on it.
func TestAHungLookupIsKilled(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude-steps"), []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	defer func(was, sum time.Duration) { lookupLimit, summaryLimit = was, sum }(lookupLimit, summaryLimit)
	if summaryLimit >= lookupLimit {
		t.Fatalf("a driver's wake waits on a summary, so it is given less than a lookup gh makes: %s, %s", summaryLimit, lookupLimit)
	}
	lookupLimit, summaryLimit = 400*time.Millisecond, 150*time.Millisecond
	for limit, lookup := range map[time.Duration]func() error{
		lookupLimit:  func() error { _, err := Tools{}.Commits("s-1"); return err },
		summaryLimit: func() error { _, err := Tools{}.Summaries([]string{"s-1"}); return err },
	} {
		start := time.Now()
		if err := lookup(); err == nil || !strings.Contains(err.Error(), "no answer within "+limit.String()) {
			t.Fatalf("a hung lookup fails saying so, at its own limit of %s: %v", limit, err)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Fatalf("it is killed at its limit, not waited out: %s", took)
		}
	}
}
