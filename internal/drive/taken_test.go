package drive_test

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/progress"
	"github.com/qiushiyan/drive/internal/testkit"
)

// What a listener prints is the one drive output its driver reads whole: of
// 267 replies three drivers read through drive read, 108 were cut by head or
// tail, and one that opened "One question needs your answer before the merge"
// was cut to its end and its question never asked (2026-11-13). So the wake
// carries the reply, with the transcript's side beside it.

// taking is what claude-steps answers a listener, and what it was asked.
type taking struct {
	prs
	err    error
	asked  [][]string
	during func() // runs while a listener reads, before it has an answer
}

func (p *taking) Summaries(ids []string) (map[string]progress.SummaryRead, error) {
	p.asked = append(p.asked, ids)
	if f := p.during; f != nil {
		p.during = nil
		f()
	}
	if p.err != nil {
		return nil, p.err
	}
	return summariesOf(p.prs, ids), nil
}

// leftWake leaves the wake of c, a session of the batch, for the listener.
func leftWake(t *testing.T, r *rig, c *testkit.Claude, label string) {
	t.Helper()
	if _, err := r.d.Notify(watchOf(c), label, time.Second); err != nil {
		t.Fatal(err)
	}
}

// listened takes what waits and returns what the listener prints.
func listened(t *testing.T, r *rig) string {
	t.Helper()
	took, err := r.d.Listen()
	if err != nil {
		t.Fatal(err)
	}
	return took.Text()
}

func TestAWakeCarriesTheReplyWithWhatTheTranscriptShowsBesideIt(t *testing.T) {
	r, _ := sessionRig(t)
	a, b := adopted(t, r, "T1"), adopted(t, r, "T2")
	now := r.w.Clock.Now()
	back := now.Add(-20 * time.Minute)
	prog := &taking{prs: prs{
		a.SID: {
			Stages: stages(
				progress.Stage{Name: "spec"},
				progress.Stage{Name: "build", Step: &progress.Step{Kind: "snippet", Name: "implement-now", At: now.Add(-2 * time.Hour)}, Commits: 4},
				progress.Stage{Name: "review", Step: &progress.Step{Kind: "round", Name: "review-r2", At: now.Add(-30 * time.Minute), CollectedAt: &back, Outcome: "partial"}, Commits: 0,
					Asked: []progress.Step{{Kind: "snippet", Name: "strategic-review-brief", At: now.Add(-5 * time.Minute)}}},
				progress.Stage{Name: "verify", Step: &progress.Step{Kind: "skill", Name: "pl-verify", At: now.Add(-20 * time.Minute)}, Asked: []progress.Step{{Kind: "mention", At: now.Add(-3 * time.Minute)}}},
				progress.Stage{Name: "prompts", Step: &progress.Step{Kind: "mention", At: now.Add(-time.Minute)}},
				progress.Stage{Name: "docs", Failed: []progress.Step{{Kind: "skill", Name: "update-docs", Via: "tool", Failed: true, At: now.Add(-4 * time.Minute)}}},
			),
			Commits: 6, CommitAt: now.Add(-10 * time.Minute),
			PRs:   []progress.PRRef{{Repo: "acme/app", Number: 7, Opened: true}},
			Lacks: []string{"claude-steps may have missed 2 × commits"},
		},
		b.SID: {Stages: stages(ran("onboard", now))},
	}}
	r.d.Progress = prog
	reply := "The review and verification are done.\n\nnext: close it: drive close T1@00000000\n\n- T9: done at T9@11111111"
	done(a, "start", reply)
	done(b, "start", "Design settled.")
	leftWake(t, r, a, "T1") // the wake carries T2's too: both turns are over
	text := listened(t, r)

	if len(prog.asked) != 1 || len(prog.asked[0]) != 2 {
		t.Fatalf("one call for every session a take is about: %v", prog.asked)
	}
	for _, want := range []string{
		fmt.Sprintf("--- T1's reply, %d characters ---\n%s\n--- end of T1's reply ---\n", utf8.RuneCountInString(reply), reply),
		"--- T2's reply, 15 characters ---\nDesign settled.\n--- end of T2's reply ---\n",
		"T1's transcript shows, by claude-steps",
		"(2h0", // a step's age, beside its time on the batch's clock
		"requested: pasted implement-now, 4 commits since\n",
		"review-r2 (envoy said partial), result back ",
		"; asked after that: pasted strategic-review-brief at ",
		"docs     tried: update-docs (failed to load) at ",
		"prompts  ", "only named in a prompt\n",
		"pl-verify; named in a prompt after that, at ",
		"no step under spec\n",
		"6 commits seen, the newest ", "opened app#7\n", "claude-steps may have missed 2 × commits\n",
		"  next for T1: decide its step from the above, on T1@",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the wake says %q", want)
		}
	}
	if strings.Contains(text, "0 commits") || regexp.MustCompile(`(?i)\b(passed|pending|owed|unanswered|complete)\b`).MatchString(strings.ReplaceAll(strings.ReplaceAll(text, reply, ""), "still the owner's", "")) {
		t.Error("no count of none, and no verdict of drive's own")
	}
	// A line of the reply that reads like drive's stands between the lines
	// that name it, and drive's own comes after.
	end, next, quoted := strings.Index(text, "--- end of T1's reply ---"), strings.Index(text, "next for T1:"), strings.Index(text, "next: close it")
	if quoted > end || next < end {
		t.Errorf("what the reply says stays inside it (%d, %d), and what drive says comes after (%d):\n%s", quoted, end, next, text)
	}
	if t.Failed() {
		t.Log(text)
	}
}

// A wake is whole however long: its output file is the only copy of what was
// said at the views it names, as a read later shows a later reply. Its first
// line counts the rest, so a driver shown part of it sees that and reads on.
func TestALongWakeIsWhole(t *testing.T) {
	r, _ := sessionRig(t)
	prog := &taking{prs: prs{}}
	r.d.Progress = prog
	var first *testkit.Claude
	long := strings.Repeat("A line of a long report.\n", 1_500) + "One question needs your answer."
	for _, label := range []string{"T1", "T2"} {
		c := adopted(t, r, label)
		prog.prs[c.SID] = progress.Summary{Stages: stages(ran("build", r.w.Clock.Now()))}
		done(c, "start", label+" "+long)
		first = cmp.Or(first, c)
	}
	leftWake(t, r, first, "T1")
	text := listened(t, r)
	for _, label := range []string{"T1", "T2"} {
		if !strings.Contains(text, "\n"+label+" "+long+"\n--- end of "+label+"'s reply ---\n") {
			t.Errorf("%s's reply is whole", label)
		}
	}
	opening, rest, _ := strings.Cut(text, "\n")
	if want := fmt.Sprintf("read all %d lines below", strings.Count(rest, "\n")); !strings.Contains(opening, want) {
		t.Errorf("its first line counts the rest: %q, want %q", opening, want)
	}
	// The parts it names cover every line once, in order, each within what one
	// command shows.
	lines := strings.SplitAfter(strings.TrimSuffix(text, "\n"), "\n")
	parts := regexp.MustCompile(`(\d+)-(\d+)`).FindAllStringSubmatch(opening, -1)
	at := 2
	for _, p := range parts {
		from, _ := strconv.Atoi(p[1])
		to, _ := strconv.Atoi(p[2])
		if from != at || to < from || to > len(lines) || len(strings.Join(lines[from-1:to], "")) > 24_000 {
			t.Errorf("part %s of %q: want one starting at line %d", p[0], opening, at)
		}
		at = to + 1
	}
	if len(parts) < 2 || at != len(lines)+1 {
		t.Errorf("its parts reach its end: %q, %d lines", opening, len(lines))
	}
	if !strings.HasSuffix(text, "next: act on each, then listen again, in the background: drive --batch b1 listen\n") {
		t.Error("what to run next is last")
	}
}

// A turn stopped on a prompt, or ended by an API error or a rejected login,
// is decided from that and from what the turn itself wrote before it. An
// earlier turn's reply says nothing of it, and no stage bears on it.
func TestAWakeOnAPromptOrAnErrorCarriesWhatItStoppedOn(t *testing.T) {
	r, _ := sessionRig(t)
	_ = os.MkdirAll(filepath.Join(r.d.Cfg.Home, ".claude-accounts", "other@example.com", "sessions"), 0o755)
	prog := &taking{prs: prs{}}
	r.d.Progress = prog
	c, e, l := adopted(t, r, "T1"), adopted(t, r, "T2"), adopted(t, r, "T3")
	prog.asked = nil // each adopt read its own
	for _, s := range []*testkit.Claude{c, e, l} {
		done(s, "start", "The earlier turn approves the release.")
	}
	c.Busy("build")
	c.Say("The lockfile moved, so this installs first.")
	c.Ask("pnpm install")
	c.Edit(func(c *testkit.Claude) { c.Screen = "Do you want to proceed? 1. Yes 2. No" })
	e.Busy("build")
	e.Fail("overloaded_error", "Overloaded")
	l.Busy("build")
	l.Fail("authentication_failed", "Please run /login")
	leftWake(t, r, c, "T1")
	leftWake(t, r, e, "T2")
	leftWake(t, r, l, "T3")
	text := listened(t, r)
	for _, want := range []string{
		"- T1: blocked:permission at T1@", "pending Bash: ", "pnpm install", "\nThe lockfile moved, so this installs first.\n--- end of T1's reply ---\n",
		"Do you want to proceed? 1. Yes 2. No", "next for T1: ", "respond T1@",
		"- T2: error at T2@", `error: overloaded_error — "Overloaded"`, "next for T2: ",
		"- T3: blocked:auth at T3@", "error: authentication_failed", "--account other@example.com start\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the wake says %q", want)
		}
	}
	if strings.Contains(text, "approves the release") || len(prog.asked) != 0 || strings.Contains(text, "wrote nothing") {
		t.Errorf("no earlier reply, and no stages asked for: %v", prog.asked)
	}
	if t.Failed() {
		t.Log(text)
	}
}

// A wake carries the session's goal, so a message about it states the goal
// the owner's page states.
func TestAWakeCarriesTheSessionsGoal(t *testing.T) {
	r, _ := sessionRig(t)
	c := adopted(t, r, "T1")
	if err := r.d.Goal("T1", "Build the importer."); err != nil {
		t.Fatal(err)
	}
	done(c, "start", "Built it.")
	leftWake(t, r, c, "T1")
	if text := listened(t, r); !strings.Contains(text, ": done at T1@") || !strings.Contains(text, "\n  goal: Build the importer.\n---") {
		t.Fatal(text)
	}
}

// The words a driver tells one kind of step from another by, each in the shape
// claude-steps gives it.
func TestAWakeTellsItsStepsApart(t *testing.T) {
	r, _ := sessionRig(t)
	c := adopted(t, r, "T1")
	now := r.w.Clock.Now()
	back := now.Add(-time.Minute)
	one := func(name string, s progress.Step) progress.Stage {
		s.At = now.Add(-time.Hour)
		return progress.Stage{Name: name, Step: &s}
	}
	r.d.Progress = &taking{prs: prs{c.SID: {Stages: stages(
		one("onboard", progress.Step{Kind: "skill", Name: "pl-onboarding", Via: "slash"}),
		one("consult", progress.Step{Kind: "skill", Name: "consult", Via: "tool"}),
		one("prompts", progress.Step{Kind: "read", Name: "revise-prompt"}),
		one("review", progress.Step{Kind: "round", Name: "review-r1", Failed: true, CollectedAt: &back, Outcome: "timeout"}),
		one("verify", progress.Step{Kind: "round", Name: "verify-r1", Failed: true, CollectFailed: true, CollectedAt: &back}),
	)}}}
	done(c, "start", "Built it.")
	leftWake(t, r, c, "T1")
	text := listened(t, r)
	for _, want := range []string{
		"  /pl-onboarding\n", "  consult\n", "  read revise-prompt\n",
		"review-r1 (its run returned an error, envoy said timeout), result back ",
		"verify-r1 (its run returned an error, its collect returned an error)\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the wake says %q:\n%s", want, text)
		}
	}
	r.d.Progress = &taking{prs: prs{c.SID: {}}}
	r.w.Clock.Sleep(time.Hour)
	done(c, "go on", "Built more.")
	leftWake(t, r, c, "T1")
	if text := listened(t, r); !strings.Contains(text, "claude-steps has no stages configured") {
		t.Error(text)
	}
}

// A compaction's wake is the command's own output, which claims nothing to
// hold to the transcript.
func TestACompactionsWakeCarriesItsOutputAlone(t *testing.T) {
	r, _ := sessionRig(t)
	prog := &taking{prs: prs{}}
	r.d.Progress = prog
	c := adopted(t, r, "T1")
	prog.asked = nil // the adopt read its own
	prog.prs[c.SID] = progress.Summary{Stages: stages(ran("build", r.w.Clock.Now()))}
	done(c, "start", "Built it.")
	if _, err := r.d.Send(r.view("T1"), drive.Step{Line: "/compact"}, drive.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	c.Compacted()
	r.w.Clock.Sleep(5 * time.Minute)
	leftWake(t, r, c, "T1")
	if text := listened(t, r); !strings.Contains(text, "/compact finished: ") || strings.Contains(text, "Built it.") || strings.Contains(text, "transcript") || len(prog.asked) != 0 {
		t.Fatalf("%v\n%s", prog.asked, text)
	}
}

// What claude-steps cannot say costs a wake one line, never the reply.
func TestAWakeWithoutItsTranscriptsSideSaysWhy(t *testing.T) {
	for name, prog := range map[string]*taking{
		"one session":  {prs: prs{}},
		"all of them":  {err: errors.New("claude-steps: no answer within 10s")},
		"none to read": nil,
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := sessionRig(t)
			if prog != nil {
				r.d.Progress = prog
			}
			c := adopted(t, r, "T1")
			done(c, "start", "Built it.")
			leftWake(t, r, c, "T1")
			text := listened(t, r)
			if !strings.Contains(text, "\nBuilt it.\n--- end of T1's reply ---\n") {
				t.Errorf("the reply stands: %s", text)
			}
			if said := strings.Contains(text, "what its transcript shows could not be read: claude-steps: no "); said != (prog != nil) {
				t.Errorf("it says why when there was something to read: %s", text)
			}
		})
	}
}

// The take goes on record once everything taken is read: a listener killed
// while it reads has taken nothing, since a timer's wake is never posted
// again, and a wake left meanwhile is read and printed, not cleared unseen.
func TestAWakeLeftWhileAListenerReadsIsTakenWithTheRest(t *testing.T) {
	r, _ := sessionRig(t)
	a, b := adopted(t, r, "T1"), adopted(t, r, "T2")
	prog := &taking{prs: prs{}}
	r.d.Progress = prog
	done(a, "start", "First.")
	leftWake(t, r, a, "T1")
	prog.during = func() {
		if n := len(r.events(batch.KindTaken)); n != 0 {
			t.Errorf("nothing is on record as taken while it is still being read: %d", n)
		}
		done(b, "start", "Second.")
		r.w.Clock.Sleep(5 * time.Minute)
		leftWake(t, r, b, "T2")
	}
	text := listened(t, r)
	if !strings.Contains(text, "\nFirst.\n") || !strings.Contains(text, "\nSecond.\n") {
		t.Fatalf("both are printed:\n%s", text)
	}
	evs, _ := r.b.Events()
	if len(r.events(batch.KindTaken)) != 1 || len(batch.Untaken(evs)) != 0 {
		t.Fatalf("one take, of everything printed: %d", len(r.events(batch.KindTaken)))
	}
}

// The stage a session is at reads one way on every surface: its newest run or
// paste, with the commits seen since and never a count of none. A prompt that
// only names a skill is no stage, and a later paste outranks an earlier run,
// as a build's is all it ever has.
func TestEverySurfaceNamesTheSameStage(t *testing.T) {
	r, prog := pageBatch(t)
	before := int(prog.reads.Load()) // each adopt read its own
	evs, _ := r.b.Events()
	members := batch.Members(evs)
	now := r.w.Clock.Now()
	at := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	step := func(name, kind, what string, m, commits int) progress.Stage {
		return progress.Stage{Name: name, Step: &progress.Step{Kind: kind, Name: what, At: at(m)}, Commits: commits}
	}
	later := func(st progress.Stage, key string, m int) progress.Stage {
		st.Asked = []progress.Step{{Kind: "snippet", Name: key, At: at(m)}, {Kind: "mention", At: at(1)}}
		return st
	}
	for label, s := range map[string][]progress.Stage{
		"W": {step("consult", "round", "consult-r2", 40, 0), step("build", "snippet", "implement-now", 30, 5), step("verify", "mention", "", 1, 0)},
		"P": {{Name: "spec"}, step("review", "round", "review-r3", 20, 0), step("verify", "skill", "pl-verify", 20, 1)},
		"Q": {step("verify", "mention", "", 1, 0)},
		"L": {step("onboard", "relay", "a-kind-of-tomorrow", 2, 0)},
		"C": {later(step("review", "round", "review-r3", 60, 4), "strategic-review-brief", 10), step("pr-review", "skill", "pl-land", 30, 1)},
	} {
		prog.steps[batch.Find(members, label).SID] = progress.Summary{Stages: s, Commits: 6, CommitAt: at(4)}
	}
	want := map[string]string{"W": "build: pasted implement-now, 5 commits since", "P": "verify: pl-verify, 1 commit since", "Q": "", "L": "onboard: relay a-kind-of-tomorrow",
		"C": "review: pasted strategic-review-brief"} // asked for after its run, and after every other stage's

	st, err := r.d.Status(true)
	if err != nil {
		t.Fatal(err)
	}
	text := st.Text(now)
	var doc struct {
		Sessions []struct {
			Label        string    `json:"label"`
			Stage        string    `json:"stage"`
			Step         string    `json:"step"`
			StepAt       time.Time `json:"step_at"`
			CommitsSince int       `json:"commits_since"`
		} `json:"sessions"`
	}
	body, _ := json.Marshal(st.JSON())
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	page := string(ov.HTML(now))
	for label, cell := range want {
		strip := page[strings.Index(page, `id="b1/`+label+`"`):]
		strip = strip[:strings.Index(strip, "</details>")]
		line := regexp.MustCompile(`(?m)^` + label + ` .*$`).FindString(text)
		if cell != "" && !strings.Contains(strip, `<span class="stage">`+cell+" <em>") {
			t.Errorf("the page says %s is at %q:\n%s", label, cell, strip[:600])
		}
		if line == "" {
			continue // closed, and on the page alone
		}
		if cell == "" {
			if strings.Contains(strip, `class="stage"`) || strings.Contains(line, "verify") {
				t.Errorf("%s's prompt only names a skill, which is no stage: %s", label, line)
			}
			continue
		}
		if !strings.Contains(line, cell) {
			t.Errorf("status says %s is at %q: %s", label, cell, line)
		}
		for _, s := range doc.Sessions {
			if s.Label == label {
				got := s.Stage + ": " + s.Step
				if s.CommitsSince > 0 {
					got += ", " + strings.TrimSuffix(fmt.Sprintf("%d commits", s.CommitsSince), map[bool]string{true: "s"}[s.CommitsSince == 1]) + " since"
				}
				if got != cell || s.StepAt.IsZero() {
					t.Errorf("status --json says %s is at %q (%s)", label, got, s.StepAt)
				}
			}
		}
	}
	// An opened card says each stage's step, in the words a wake says it in.
	strip := page[strings.Index(page, `id="b1/P"`):]
	if strip = strip[:strings.Index(strip, "</details>")]; !regexp.MustCompile(`<li>review  .{5,11} \(20m ago\)  review-r3</li><li>verify  .{5,11} \(20m ago\)  pl-verify, 1 commit since</li>`).MatchString(strip) {
		t.Errorf("an opened card names the step under each stage:\n%s", strip)
	}
	if strings.Contains(strip, "no step under") {
		t.Error("the track shows a bare stage as bare, and nothing says it twice")
	}
	if !regexp.MustCompile(`<dt>Commits</dt><dd>6 commits seen, the newest .{5,11} \(4m ago\)</dd>`).MatchString(strip) {
		t.Errorf("an opened card says what was committed in all:\n%s", strip)
	}
	// What could not be read says so, where an empty cell would read as none.
	if !strings.Contains(text, "stages and pull requests not read for E: claude-steps: no such session\n") || !strings.Contains(string(body), `"stages_error":"claude-steps: no such session"`) {
		t.Errorf("status says E's stages were not read:\n%s", text)
	}
	if n := int(prog.reads.Load()) - before; n != 2 {
		t.Errorf("status and the page each read every session, open and closed, in one call: %d calls", n)
	}
	if _, err := r.d.Metrics(); err != nil {
		t.Fatal(err)
	}
	if n := int(prog.reads.Load()) - before; n != 3 || len(prog.named[before+2]) != 7 {
		t.Errorf("so does metrics, which counts every session of the batch: %d calls, the last naming %d", n, len(prog.named[before+2]))
	}
}

// A read that failed for every session leaves each one unread, never unmerged.
func TestMetricsCountEverySessionOfAFailedRead(t *testing.T) {
	r, _ := sessionRig(t)
	adopted(t, r, "T1")
	adopted(t, r, "T2")
	r.d.Progress = &taking{prs: prs{}, err: errors.New("claude-steps: no answer within 10s")}
	if m, err := r.d.Metrics(); err != nil || m.Unread != 2 {
		t.Fatalf("both sessions are unread: %+v %v", m, err)
	}
}

// What a session's transcript shows reaches drive through one call site, and
// its words and what counts as a step come from one file. A second reader
// would read a session a second way, or once per session.
func TestStagesAreReadInOnePlace(t *testing.T) {
	dirs, err := filepath.Glob("../*")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range append(dirs, "../../cmd/drive") {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") || filepath.Base(f) == "stages.go" || filepath.Base(dir) == "progress" {
				continue
			}
			src, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(src, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					name := n.Sel.Name
					of, chained := n.X.(*ast.SelectorExpr)
					ofStep := chained && of.Sel.Name == "Step" && (name == "Name" || name == "Kind")
					if ofStep {
						name = "Step." + name
					}
					if name == "Summaries" || name == "Mention" || name == "CollectedAt" || ofStep {
						t.Errorf("%s reads .%s: take a session's stages from d.summaries, and what a step is or says from stageNow, newestStep, stageLines or transcriptLines (internal/drive/stages.go)", f, name)
					}
				case *ast.BasicLit:
					if n.Value == `"claude-steps"` {
						t.Errorf("%s names the claude-steps command: what it reads is progress.Source's (internal/progress/progress.go)", f)
					}
				}
				return true
			})
		}
	}
}

// interrupt ends c's turn as an interrupt does, with nothing written after.
func interrupt(c *testkit.Claude) {
	c.Write(map[string]any{"type": "user", "uuid": "int-" + c.SID, "message": map[string]any{"role": "user", "content": "[Request interrupted by user]"}})
	c.Set("done", "", "")
}

// A turn cut short is shown by its own words alone: the newest reply before it
// is an earlier turn's, which would read as its own, while what it wrote
// before it was cut short is where it stopped. It says nothing of what comes
// next, as a denied command and a restart are cut short alike.
func TestATurnCutShortCarriesOnlyItsOwnWords(t *testing.T) {
	const earlier = "The earlier turn approves the release."
	unsigned := map[string]any{"type": "user", "uuid": "n-1", "message": map[string]any{"role": "user", "content": "<task-notification>done</task-notification>"}}
	for name, tc := range map[string]struct {
		turn func(c *testkit.Claude)
		says string
	}{
		"it wrote nothing": {func(c *testkit.Claude) { c.Busy("check"); interrupt(c) }, "\n  it wrote nothing this turn\n"},
		"it wrote first":   {func(c *testkit.Claude) { c.Busy("check"); c.Say("Checking."); interrupt(c) }, "\nChecking.\n--- end of T1's reply ---\n"},
		"it took in a message": {func(c *testkit.Claude) {
			c.Busy("check")
			c.Say("One decision.")
			c.Absorb("and the docs")
			interrupt(c)
		}, "\nOne decision.\n--- end of T1's reply ---\n"},
		"a compaction came before it": {func(c *testkit.Claude) { c.Compacted(); c.Busy("check"); interrupt(c) }, "\n  it wrote nothing this turn\n"},
		"a notification started it": {func(c *testkit.Claude) {
			c.Write(unsigned)
			c.Set("working", "", "")
			c.Ask("pnpm install")
		}, "\n  pending Bash: pnpm install"},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := sessionRig(t)
			c := adopted(t, r, "T1")
			r.d.Progress = &taking{prs: prs{c.SID: {Stages: stages(ran("build", r.w.Clock.Now()))}}}
			done(c, "start", earlier)
			r.w.Clock.Sleep(time.Minute)
			tc.turn(c)
			leftWake(t, r, c, "T1")
			text := listened(t, r)
			if strings.Contains(text, earlier) || !strings.Contains(text, tc.says) {
				t.Errorf("the wake says %q and no earlier reply:\n%s", tc.says, text)
			}
			if !strings.Contains(text, "T1: interrupted at") {
				return
			}
			if !strings.Contains(text, "T1's transcript shows") || !strings.Contains(text, "next for T1: decide its step from the above, on T1@") {
				t.Errorf("it stands where its driver judges it:\n%s", text)
			}
		})
	}
}
