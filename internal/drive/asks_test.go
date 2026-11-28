package drive_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/progress"
	"github.com/qiushiyan/drive/internal/testkit"
)

// A question that replaces another settles it in the same write. On
// 2026-11-11 A41's own words said it replaced A4, and the owner's list
// still carried A4 a day later.
func TestAnAskThatReplacesAnotherRecordsItMoot(t *testing.T) {
	r := newRig(t, "none")
	a1, err := r.d.Ask("", "Finish the reply before web search?", "yes", "it builds that", "")
	if err != nil {
		t.Fatal(err)
	}
	a2, err := r.d.Ask("", "Stop the reply at once for web search?", "yes", "it builds that", a1)
	if err != nil {
		t.Fatal(err)
	}
	evs, _ := r.b.Events()
	_, asks, _ := batch.Records(evs)
	if len(asks) != 2 || asks[0].Answer == nil || asks[0].Answer.Took != "moot" || asks[0].Answer.Source != "replaced by "+a2 || asks[1].Answer != nil {
		t.Fatalf("%s is not recorded moot, replaced by %s: %+v %+v", a1, a2, asks[0].Answer, asks[1].Answer)
	}
	if asks[1].Ref != a1 {
		t.Errorf("%s does not say it replaces %s: %+v", a2, a1, asks[1].Event)
	}

	// An ask no longer open, or never asked, is replaced by nothing: refused, and nothing recorded.
	for _, ref := range []string{a1, "A9"} {
		if _, err := r.d.Ask("", "Again?", "", "it waits", ref); !isRefused(err) {
			t.Errorf("replacing %s: got %v, want a refusal", ref, err)
		}
	}
	if after, _ := r.b.Events(); len(after) != len(evs) {
		t.Errorf("a refused replace recorded %d events", len(after)-len(evs))
	}
}

// An ask outlives its session's close and its pull request's merge while it
// still holds something, as A1, A2 and A16 did on 2026-11-11 with a
// production repair and a message, and goes stale once it holds nothing, as
// A36 had: the record alone told the owner neither. Status says what
// overtook each so its driver judges it again, a restatement stands it
// again from then, and the owner's page sets the same beside it.
func TestAnAskOvertakenByACloseOrAMergeIsJudgedAgain(t *testing.T) {
	r := newRig(t, "none")
	prog := &pageProgress{steps: map[string]progress.Summary{}, prs: map[int]progress.PR{
		7: {Number: 7, State: "OPEN"},
		8: {Number: 8, State: "OPEN"},
	}}
	r.d.Progress = prog
	ref := func(n int) *progress.PRRef {
		return &progress.PRRef{Repo: "acme/app", Number: n, URL: "https://github.com/acme/app/pull/1", Opened: true}
	}
	for label, n := range map[string]int{"S1": 7, "S2": 8} {
		c := r.w.Add(label)
		done(c, "x", "y")
		if _, err := r.d.Send(r.view(c.Block[len(c.Block)-6:]), drive.Step{Line: "onboard"}, drive.SendOptions{Label: label}); err != nil {
			t.Fatal(err)
		}
		prog.steps[c.SID] = progress.Summary{Stages: stages(ran("build", r.w.Clock.Now())), PR: ref(n), PRs: []progress.PRRef{*ref(n)}}
	}
	a1, _ := r.d.Ask("S1", "Repair the 24 pages in production?", "yes", "the merge waits", "")
	a2, _ := r.d.Ask("S2", "Merge #8?", "yes", "the merge waits", "")
	status := func() *drive.Status {
		t.Helper()
		st, err := r.d.Status(true)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := status(); len(st.Overtaken) != 0 {
		t.Fatalf("nothing happened since the asks, yet: %+v", st.Overtaken)
	}

	r.w.Clock.Sleep(time.Minute)
	prog.prs[7] = progress.PR{Number: 7, State: "MERGED", MergedAt: r.w.Clock.Now()}
	st := status()
	if o, ok := st.Overtaken[a1]; !ok || o.PR == nil || o.PR.Number != 7 || !o.Closed.IsZero() {
		t.Fatalf("%s's pull request merged after it, yet status says %+v", a1, st.Overtaken)
	}
	if _, ok := st.Overtaken[a2]; ok {
		t.Errorf("%s was overtaken by nothing: %+v", a2, st.Overtaken[a2])
	}
	if st.Overtaken[a1].Next == "" {
		t.Errorf("status gives no command for %s", a1)
	}
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	if page := string(ov.HTML(r.w.Clock.Now())); strings.Count(page, `<span class="since">`) != 1 {
		t.Errorf("the page should set one fact beside %s, and none beside %s", a1, a2)
	}

	// Still holding the production repair, it is restated, and stands again from then.
	r.w.Clock.Sleep(time.Minute)
	if err := r.d.Restate(a1, "The repair script is built; the production run waits for your word.", ""); err != nil {
		t.Fatal(err)
	}
	st = status()
	if _, ok := st.Overtaken[a1]; ok {
		t.Errorf("%s was restated after its merge, yet status still flags it: %+v", a1, st.Overtaken[a1])
	}
	if i := slices.IndexFunc(st.Asks, func(a *batch.Ask) bool { return a.ID == a1 }); i < 0 || st.Asks[i].Restated == nil || !strings.HasPrefix(st.Asks[i].IfUnanswered, "The repair script") {
		t.Errorf("status does not hold %s as restated: %+v", a1, st.Asks)
	}

	// A close after the ask overtakes it as well, read from the record alone.
	r.w.Clock.Sleep(time.Minute)
	if err := r.d.Close(r.view("S2")); err != nil {
		t.Fatal(err)
	}
	st, err = r.d.Status(false)
	if err != nil {
		t.Fatal(err)
	}
	if o, ok := st.Overtaken[a2]; !ok || o.Closed.IsZero() || o.PR != nil {
		t.Errorf("S2 closed after %s, yet status says %+v", a2, st.Overtaken)
	}

	// A restatement, like an answer, is for an open ask only.
	if err := r.d.Restate("A9", "it waits", ""); !isRefused(err) {
		t.Errorf("restating an ask never asked: got %v, want a refusal", err)
	}
	if err := r.d.Restate(a2, " ", ""); !isRefused(err) {
		t.Errorf("restating with no words: got %v, want a refusal", err)
	}
}

// An ask moves with its change. A builder closed once its review session
// opened left its asks on a closed session; recorded again with --replaces,
// each read as a question withdrawn and a new one asked (2026-11-13: 13 of
// 15 moot asks). Moved, it is the same question, on the session its
// answer's step goes to.
func TestAnOpenAskMovesToTheSessionThatHoldsItsChange(t *testing.T) {
	r := newRig(t, "none")
	adopted(t, r, "search")
	adopted(t, r, "sr-search")
	a1, err := r.d.Ask("search", "Rank by recency or by score?", "By score.", "It builds by score; the merge waits.", "")
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := r.d.Ask("search", "Keep the flag?", "No.", "It ships without.", "")
	if _, err := r.d.MoveAsks("search", "elsewhere"); !isRefused(err) || !strings.Contains(err.Error(), "not an open session of this batch") {
		t.Fatalf("an ask moves only to a session a step can reach: %v", err)
	}
	moved, err := r.d.MoveAsks("search", "sr-search")
	if err != nil || len(moved) != 2 || moved[0] != a1 || moved[1] != a2 {
		t.Fatalf("every open ask of the session moves: %v %v", moved, err)
	}
	evs, err := r.b.Events()
	if err != nil {
		t.Fatal(err)
	}
	_, asks, _ := batch.Records(evs)
	if len(asks) != 2 {
		t.Fatalf("two asks: %+v", asks)
	}
	for _, a := range asks {
		if a.Session != "sr-search" || a.Answer != nil || a.IfUnanswered == "" {
			t.Fatalf("it is the same open question, on the review session: %+v", a)
		}
	}
	if left := r.d.AsksLeft("search"); left != "" {
		t.Fatalf("nothing stays on the builder: %q", left)
	}
	if err := r.d.Restate(a1, "", "search"); err != nil {
		t.Fatalf("one ask moves by itself: %v", err)
	}
	if left := r.d.AsksLeft("search"); !strings.Contains(left, a1+" stay open on search") || !strings.Contains(left, "drive --batch b1 record restate "+a1+" --session LABEL") {
		t.Fatalf("a close says what stays, and how it moves: %q", left)
	}
}

// A builder closes and its asks move in one step, so a close that is
// refused has moved nothing: its asks stay with the session that is still
// open and still holds the work.
func TestACloseThatIsRefusedLeavesTheAsksWhereTheyWere(t *testing.T) {
	r := newRig(t, "webhook")
	c := adopted(t, r, "search")
	adopted(t, r, "sr-search")
	a1, err := r.d.Ask("search", "Rank by recency or by score?", "By score.", "It builds by score; the merge waits.", "")
	if err != nil {
		t.Fatal(err)
	}
	on := func() string {
		t.Helper()
		evs, err := r.b.Events()
		if err != nil {
			t.Fatal(err)
		}
		_, asks, _ := batch.Records(evs)
		if len(asks) != 1 || asks[0].ID != a1 {
			t.Fatalf("one ask: %+v", asks)
		}
		return asks[0].Session
	}
	c.Edit(func(c *testkit.Claude) { c.Input = "a line of the owner's" })
	if _, err := r.d.CloseTo(r.view("search"), "sr-search"); !isRefused(err) || !strings.Contains(err.Error(), "unsent line") {
		t.Fatalf("a typed line refuses the close: %v", err)
	}
	if got := on(); got != "search" {
		t.Fatalf("the refused close moved its ask to %s", got)
	}
	c.Edit(func(c *testkit.Claude) { c.Input = "" })
	if _, err := r.d.CloseTo(r.view("search"), "elsewhere"); !isRefused(err) || !strings.Contains(err.Error(), "not an open session of this batch") {
		t.Fatalf("asks move only to a session a step can reach: %v", err)
	}
	if blocks, _ := r.w.Blocks(""); len(blocks) != 2 {
		t.Fatalf("and that refusal closed nothing: %+v", blocks)
	}
	moved, err := r.d.CloseTo(r.view("search"), "sr-search")
	if err != nil || len(moved) != 1 || moved[0] != a1 {
		t.Fatalf("the close moves its open ask: %v %v", moved, err)
	}
	if got := on(); got != "sr-search" {
		t.Fatalf("the ask waits with %s, want the review session", got)
	}
	if blocks, _ := r.w.Blocks(""); len(blocks) != 1 {
		t.Fatalf("the builder's block is closed: %+v", blocks)
	}
}
