package drive_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
				progress.Stage{Name: "verify"},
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
		fmt.Sprintf("--- T1's reply, whole, %d characters ---\n%s\n--- end of T1's reply ---\n", utf8.RuneCountInString(reply), reply),
		"--- T2's reply, whole, 15 characters ---\nDesign settled.\n--- end of T2's reply ---\n",
		"T1's transcript shows, by claude-steps",
		"(2h0", // a step's age, beside its time on the batch's clock
		"requested: pasted implement-now, 4 commits since\n",
		"review-r2 (envoy said partial), result back ",
		"; asked after that: pasted strategic-review-brief at ",
		"docs     tried: update-docs (failed to load) at ",
		"prompts  ", "only named in a prompt\n",
		"no step under spec, verify\n",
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

// Claude Code shows a command's output up to 30,000 characters and past that
// a preview of 2,000, which would lose every reply and next: at once. So the
// whole stays under it however much was said, each reply keeping its opening,
// where a verdict leads, and its end, where what waits on someone closes.
func TestALongWakeStaysWithinWhatClaudeCodeShows(t *testing.T) {
	r, _ := sessionRig(t)
	prog := &taking{prs: prs{}}
	r.d.Progress = prog
	// Characters of three bytes, set off by none, one and two, so a cut that
	// splits one splits it here.
	long := func(label string, n int) string {
		off := strings.Repeat(".", int(label[1]-'1'))
		return "OPENING " + label + ": one question needs your answer.\n" + off + strings.Repeat("決", n/3) + off + "\nCLOSING " + label + ": waits for you."
	}
	var first *testkit.Claude
	for label, n := range map[string]int{"T1": 40_000, "T2": 40_000, "T3": 40_000, "T4": 900} {
		c := adopted(t, r, label)
		prog.prs[c.SID] = progress.Summary{Stages: stages(ran("build", r.w.Clock.Now()))}
		if _, err := r.d.Ask(label, strings.Repeat("Which way? ", 30), "the first", "the merge waits", ""); err != nil {
			t.Fatal(err)
		}
		done(c, "start", long(label, n))
		if label == "T1" {
			first = c
		}
	}
	leftWake(t, r, first, "T1")
	text := listened(t, r)
	if n := len(text); n >= 30_000 || n < 20_000 {
		t.Fatalf("it uses its room and no more: %d bytes", n)
	}
	for _, label := range []string{"T1", "T2", "T3", "T4"} {
		for _, want := range []string{"OPENING " + label, "CLOSING " + label, "next for " + label + ":"} {
			if !strings.Contains(text, want) {
				t.Errorf("%q is kept", want)
			}
		}
	}
	if !strings.Contains(text, "T4's reply, whole,") || !strings.Contains(text, "T1's reply, cut,") {
		t.Error("a short reply is whole, and only a long one is cut")
	}
	for _, want := range []string{"drive --batch b1 read T1 prints them …]", "next for T1: its reply is cut above: read all of it first (drive --batch b1 read T1); then decide its step, on T1@"} {
		if !strings.Contains(text, want) {
			t.Errorf("a cut says so, and what reads the whole: %q", want)
		}
	}
	if strings.Contains(text, "next for T4: its reply is cut") || !utf8.ValidString(text) {
		t.Error("a whole reply is not called cut, and no character is split")
	}
	opening, rest, _ := strings.Cut(text, "\n")
	if want := fmt.Sprintf("; read all %d lines:", strings.Count(rest, "\n")); !strings.HasSuffix(opening, want) {
		t.Errorf("its first line counts the rest, so a driver that cuts it sees that it did: %q, want %q", opening, want)
	}
	if !strings.HasSuffix(text, "next: act on each, then listen again, in the background: drive --batch b1 listen\n") {
		t.Error("what to run next is last")
	}
	if t.Failed() {
		t.Logf("%q", text[:min(len(text), 2000)])
	}
}

// A turn stopped on a prompt, or ended by an API error, is decided from that:
// the newest reply is an earlier turn's, and no stage bears on it.
func TestAWakeOnAPromptOrAnErrorCarriesWhatItStoppedOn(t *testing.T) {
	r, _ := sessionRig(t)
	prog := &taking{prs: prs{}}
	r.d.Progress = prog
	c, e := adopted(t, r, "T1"), adopted(t, r, "T2")
	done(c, "start", "an earlier turn's reply")
	done(e, "start", "an earlier turn's reply")
	c.Busy("build")
	c.Ask("pnpm install")
	c.Edit(func(c *testkit.Claude) { c.Screen = "Do you want to proceed? 1. Yes 2. No" })
	e.Busy("build")
	e.Fail("overloaded_error", "Overloaded")
	leftWake(t, r, c, "T1")
	leftWake(t, r, e, "T2")
	text := listened(t, r)
	for _, want := range []string{
		"- T1: blocked:permission at T1@", "pending Bash: ", "pnpm install", "Do you want to proceed? 1. Yes 2. No", "next for T1: ", "respond T1@",
		"- T2: error at T2@", `error: overloaded_error — "Overloaded"`, "next for T2: ",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the wake says %q", want)
		}
	}
	if strings.Contains(text, "an earlier turn's reply") || len(prog.asked) != 0 {
		t.Errorf("no earlier reply, and no stages asked for: %v", prog.asked)
	}
	if t.Failed() {
		t.Log(text)
	}
}

// A compaction's wake is the command's own output, which claims nothing to
// hold to the transcript.
func TestACompactionsWakeCarriesItsOutputAlone(t *testing.T) {
	r, _ := sessionRig(t)
	prog := &taking{prs: prs{}}
	r.d.Progress = prog
	c := adopted(t, r, "T1")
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
	evs, _ := r.b.Events()
	members := batch.Members(evs)
	now := r.w.Clock.Now()
	at := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	step := func(name, kind, what string, m, commits int) progress.Stage {
		return progress.Stage{Name: name, Step: &progress.Step{Kind: kind, Name: what, At: at(m)}, Commits: commits}
	}
	for label, s := range map[string][]progress.Stage{
		"W": {step("consult", "round", "consult-r2", 40, 0), step("build", "snippet", "implement-now", 30, 5), step("verify", "mention", "", 1, 0)},
		"P": {step("review", "round", "review-r3", 20, 0), step("verify", "skill", "pl-verify", 20, 1)},
		"Q": {step("verify", "mention", "", 1, 0)},
		"L": {step("onboard", "relay", "a-kind-of-tomorrow", 2, 0)},
	} {
		prog.steps[batch.Find(members, label).SID] = progress.Summary{Stages: s}
	}
	want := map[string]string{"W": "build: pasted implement-now, 5 commits since", "P": "verify: pl-verify, 1 commit since", "Q": "", "L": "onboard: relay a-kind-of-tomorrow"}

	st, err := r.d.Status(true)
	if err != nil {
		t.Fatal(err)
	}
	text := st.Text(now)
	var doc struct {
		Sessions []struct {
			Label, Stage, Step string
			StepAt             time.Time `json:"step_at"`
			CommitsSince       int       `json:"commits_since"`
		}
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
		if cell == "" {
			if strings.Contains(strip, `class="stage"`) || strings.Contains(line, "verify") {
				t.Errorf("%s's prompt only names a skill, which is no stage: %s", label, line)
			}
			continue
		}
		if !strings.Contains(strip, `<span class="stage">`+cell+" <em>") {
			t.Errorf("the page says %s is at %q:\n%s", label, cell, strip[:600])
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
	if n := prog.reads.Load(); n != 2 {
		t.Errorf("status and the page each read every session, open and closed, in one call: %d calls", n)
	}
}

// What a session's transcript shows reaches drive through one call site. A
// second would read a session a second way, or once per session, so a new
// surface takes a stage's words from stages.go.
func TestStagesAreReadInOnePlace(t *testing.T) {
	dirs, err := filepath.Glob("../*")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range append(dirs, "../../cmd/drive") {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			code := regexp.MustCompile(`(?m)//.*$`).ReplaceAllString(string(src), "")
			home := filepath.Base(f) == "stages.go" || filepath.Base(dir) == "progress"
			if !home && regexp.MustCompile(`\.Summaries\(|"claude-steps"|\.Step\.(Name|Kind)\b`).MatchString(code) {
				t.Errorf("%s reads claude-steps or words a stage's step itself: take the read from d.summaries and the words from stageCell, stepName or transcriptLines (internal/drive/stages.go)", f)
			}
		}
	}
}
