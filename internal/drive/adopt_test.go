package drive_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/progress"
	"github.com/qiushiyan/drive/internal/testkit"
)

// pageOf is the owner's page as it reads now.
func pageOf(t *testing.T, r *rig) string {
	t.Helper()
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	return string(ov.HTML(r.w.Clock.Now()))
}

func short(c *testkit.Claude) string { return c.Block[len(c.Block)-6:] }

// moved puts c's conversation in a new block, as when its tab was closed and
// reopened by hand, and is the session there.
func moved(r *rig, c *testkit.Claude, label string) *testkit.Claude {
	r.t.Helper()
	if err := r.w.Close(c.Block); err != nil {
		r.t.Fatal(err)
	}
	return reopened(r, c, label)
}

func reopened(r *rig, c *testkit.Claude, label string) *testkit.Claude {
	again := r.w.Add(label)
	again.Edit(func(n *testkit.Claude) { n.SID, n.Config = c.SID, c.Config })
	return again
}

// A session the owner started joins in the middle of its turn, with nothing
// typed into it, and its turn's end reaches the driver with the whole reply.
// Joining rode the first send, so three sessions waited 11, 32 and 35 minutes
// outside the batch, off the page and the watchdog (2026-11-30).
func TestASessionJoinsInTheMiddleOfItsTurn(t *testing.T) {
	r, _ := sessionRig(t)
	c := r.w.Add("cut")
	done(c, "what should the chat show?", "Only what happened.")
	c.Busy("agree, consult then build")
	c.Say("The consult is out.")
	goal := "The chat never shows something untrue."
	a, err := r.d.Adopt(short(c), drive.AdoptOptions{Label: "cut-turn", Goal: &goal})
	if err != nil || !a.Joined || !a.Watched {
		t.Fatalf("%+v %v", a, err)
	}
	text := a.Text()
	for _, want := range []string{"adopted cut-turn: block " + short(c), "wake armed", "read all ", "--- what it was told ---\n", "what should the chat show?\n", "agree, consult then build\n",
		"cut-turn: working at cut-turn@", "its wake comes when that turn ends"} {
		if !strings.Contains(text, want) {
			t.Errorf("the adopt says %q:\n%s", want, text)
		}
	}
	if typed, keys := c.Seen(); len(typed)+len(keys) != 0 {
		t.Fatalf("nothing is typed into it: %q %q", typed, keys)
	}
	st, err := r.d.Status(false)
	if err != nil || len(st.Rows) != 1 || st.Rows[0].Label != "cut-turn" || !st.Rows[0].Armed || st.Rows[0].Goal != goal {
		t.Fatalf("it is in the batch, watched, with its goal: %+v %v", st, err)
	}
	reply := "Built. " + strings.Repeat("All of it is told. ", 1200) + "Nothing waits."
	c.Done(reply)
	leftWake(t, r, c, "cut-turn")
	if got := listened(t, r); !strings.Contains(got, "\n"+reply+"\n--- end of cut-turn's reply ---") || strings.Contains(got, "not by drive") {
		t.Fatalf("its end comes with the whole reply, and what the adopt showed is not told again:\n%s", tailOf(got))
	}
}

func tailOf(s string) string {
	if len(s) > 1500 {
		return "…" + s[len(s)-1500:]
	}
	return s
}

// An adopt of a session whose turn is over shows the driver all a wake would,
// so no wake follows it at once: nothing done about it wakes once, after the
// time a wake nobody acted on has.
func TestAnAdoptedTurnThatIsOverWakesNoOneAgainAtOnce(t *testing.T) {
	r, _ := sessionRig(t)
	prog := &taking{prs: prs{}}
	r.d.Progress = prog
	c := r.w.Add("sr")
	prog.prs[c.SID] = progress.Summary{Stages: stages(ran("review", r.w.Clock.Now()))}
	done(c, "/strategic-review 9", "Not ready: two findings.")
	a, err := r.d.Adopt(short(c), drive.AdoptOptions{Label: "sr"})
	if err != nil || a.Watched {
		t.Fatalf("%+v %v", a, err)
	}
	if text := a.Text(); !strings.Contains(text, "--- sr's reply, 24 characters ---\nNot ready: two findings.\n") || !strings.Contains(text, "sr's transcript shows") ||
		!strings.Contains(text, "next for sr: decide its step from the above, on sr@") {
		t.Fatalf("it prints where it stands as a listener does:\n%s", text)
	}
	due := func() string {
		t.Helper()
		st, err := r.d.Status(false)
		if err != nil {
			t.Fatal(err)
		}
		return st.Rows[0].Due
	}
	r.w.Clock.Sleep(5 * time.Minute)
	if got := due(); got != "" {
		t.Fatalf("the watchdog arms nothing meanwhile: %q", got)
	}
	r.w.Clock.Sleep(6 * time.Minute)
	if got := due(); !strings.Contains(got, "nothing done since") {
		t.Fatalf("what nobody acted on is worth one wake: %q", got)
	}
	if _, err := r.d.Send(r.view("sr"), drive.Step{Line: "Fold all in."}, drive.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if w := r.events(batch.KindWake); len(w) != 0 {
		t.Fatalf("no wake went: %+v", w)
	}
}

// What an adopt will not take, each with what to run instead.
func TestAnAdoptThatCannotBeRefuses(t *testing.T) {
	r, _ := sessionRig(t)
	a := adopted(t, r, "S1")
	b := r.w.Add("two")
	done(b, "go", "went")
	two := reopened(r, a, "copy")
	fresh := r.w.Add("fresh")
	fresh.Edit(func(c *testkit.Claude) { c.Running = false })
	for what, tc := range map[string]struct {
		ref  string
		opt  drive.AdoptOptions
		want string
	}{
		"its driver has it":               {"S1", drive.AdoptOptions{}, "S1 is already in batch b1"},
		"no label":                        {short(b), drive.AdoptOptions{}, "needs a label"},
		"a label of two words":            {short(b), drive.AdoptOptions{Label: "two words"}, "needs a label"},
		"a label another session has":     {short(b), drive.AdoptOptions{Label: "S1"}, "the label S1 already names another conversation"},
		"another label than it has":       {short(two), drive.AdoptOptions{Label: "S2"}, "runs S1's conversation"},
		"one conversation in two blocks":  {short(two), drive.AdoptOptions{}, "runs in two blocks"},
		"a block with no Claude Code":     {short(fresh), drive.AdoptOptions{Label: "S3"}, "runs no Claude Code, Antigravity CLI or Codex session to adopt"},
		"a goal with no words":            {short(b), drive.AdoptOptions{Label: "S2", Goal: new("—")}, "a goal needs words"},
		"a label no session or block has": {"S9", drive.AdoptOptions{}, "no session or block named"},
	} {
		before := len(r.events(batch.KindAdopt))
		if _, err := r.d.Adopt(tc.ref, tc.opt); !isRefused(err) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", what, err)
		}
		if len(r.events(batch.KindAdopt)) != before {
			t.Errorf("%s: a refused adopt records none", what)
		}
	}
}

//go:fix inline

// While its owner has a session nothing of its reaches the driver and nothing
// of the driver's reaches it; the owner's word brings it back with what was
// said. A driver parked such sessions for 24 hours nobody had named, twice
// (2026-11-29), and any step, or that time, would have ended the park.
func TestWhileItsOwnerHasItNothingPassesBetweenDriverAndSession(t *testing.T) {
	r, _ := sessionRig(t)
	c := adopted(t, r, "S1")
	done(c, "onboard", "Analysis.")
	v := r.view("S1")
	y, err := r.d.Yield("S1", "asking it some questions before its consult")
	if err != nil || y.Back != "drive --batch b1 adopt S1" || r.watches.Alive(watchOf(c)) {
		t.Fatalf("%+v %v %v", y, err, r.watches.Running)
	}
	typed, keys := c.Seen()
	for what, act := range map[string]func() error{
		"send": func() error { _, err := r.d.Send(v, drive.Step{Line: "go"}, drive.SendOptions{}); return err },
		"queue": func() error {
			_, err := r.d.Send(v, drive.Step{Line: "go"}, drive.SendOptions{Queue: true})
			return err
		},
		"respond": func() error { _, err := r.d.Respond(v, "interrupt"); return err },
		"park":    func() error { return r.d.Park(v, "waits", r.later()) },
		"close":   func() error { return r.d.Close(v) },
		"watch":   func() error { _, err := r.d.Watch("S1"); return err },
	} {
		if err := act(); !isRefused(err) || !strings.Contains(err.Error(), "owner has it since") || !strings.Contains(err.Error(), "asking it some questions before its consult") ||
			!strings.Contains(err.Error(), "drive --batch b1 adopt S1") {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err := r.d.Yield("S1", "again"); !isRefused(err) || !strings.Contains(err.Error(), "already has it") {
		t.Errorf("a second yield: %v", err)
	}
	c.Busy("check tsgo as well")
	c.Done("tsgo is out: it has no API.")
	c.Busy("and tsrs?")
	c.Done("tsrs works.")
	r.w.Clock.Sleep(3 * time.Hour)
	if reports, err := r.d.DueAll(); err != nil || len(reports) != 1 || len(reports[0].Armed) != 0 || reports[0].Posted != "" {
		t.Fatalf("the watchdog has nothing to arm or say: %+v %v", reports, err)
	}
	if now, k := c.Seen(); len(now) != len(typed) || len(k) != len(keys) || len(r.events(batch.KindWake)) != 0 {
		t.Fatalf("nothing reached it, and no wake came: %q %q", now, k)
	}
	st, _ := r.d.Status(false)
	if w := st.Rows[0].Watch; !strings.Contains(w, "its owner has it since") || !strings.Contains(w, "before its consult") {
		t.Fatalf("status says so: %q", w)
	}
	if page := pageOf(t, r); !strings.Contains(page, "With you") || !strings.Contains(page, "before its consult") {
		t.Fatal("and so does the owner's page")
	}
	a, err := r.d.Adopt("S1", drive.AdoptOptions{})
	if err != nil || a.Joined {
		t.Fatalf("%+v %v", a, err)
	}
	text := a.Text()
	for _, want := range []string{"S1 is yours again, its owner's since ", "check tsgo as well\n", "and tsrs?\n", "tsrs works.\n--- end of S1's reply ---"} {
		if !strings.Contains(text, want) {
			t.Errorf("taken back, it says %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "]\nstart\n") {
		t.Errorf("but not the step its driver sent:\n%s", text)
	}
	if _, err := r.d.Send(r.view("S1"), drive.Step{Line: "now the consult"}, drive.SendOptions{}); err != nil {
		t.Fatalf("and its driver acts on it again: %v", err)
	}
}

// A wake on its way when the owner takes a session does not ask the driver
// for its step, whichever of the two came first.
func TestAWakeThatMeetsAYieldAsksForNothing(t *testing.T) {
	r, _ := sessionRig(t)
	c := adopted(t, r, "S1")
	done(c, "onboard", "Which one?")
	leftWake(t, r, c, "S1")
	if _, err := r.d.Yield("S1", "mine for a moment"); err != nil {
		t.Fatal(err)
	}
	if got := listened(t, r); !strings.Contains(got, "S1: its owner has it since ") || strings.Contains(got, "next for S1") {
		t.Fatalf("a wake already left:\n%s", got)
	}
	// A watch that had looked just before posts nothing.
	if e, err := r.d.Notify(watchOf(c), "S1", time.Second); err != nil || !e.Covered {
		t.Fatalf("%+v %v", e, err)
	}
	if w := r.events(batch.KindWake); len(w) != 1 {
		t.Fatalf("one wake, from before: %+v", w)
	}
}

// A hold its holder's owner keeps busy is the driver's to judge: no wake says
// whether the owner's turns are the held work, and a step of it that ended
// frees the hold as it goes to its owner.
func TestAHoldOfASessionItsOwnerHas(t *testing.T) {
	r := newRig(t, "webhook")
	a, b := adopted(t, r, "S1"), adopted(t, r, "S2")
	a.Edit(func(c *testkit.Claude) { c.Reply = func(c *testkit.Claude, _ string) {} })
	if _, err := r.d.Send(r.view("S1"), drive.Step{Line: "merge it"}, drive.SendOptions{Hold: "release"}); err != nil {
		t.Fatal(err)
	}
	done(b, "start", "ready")
	y, err := r.d.Yield("S1", "watching the merge myself")
	if err != nil || len(y.Holds) != 1 || len(y.Freed) != 0 || !strings.Contains(y.Text(), "drive --batch b1 free release") {
		t.Fatalf("still running, the hold stands and says how it goes back: %+v %v", y, err)
	}
	_, err = r.d.Send(r.view("S2"), drive.Step{Line: "merge mine"}, drive.SendOptions{Hold: "release"})
	if !isRefused(err) || !strings.Contains(err.Error(), "whose owner has it") || !strings.Contains(err.Error(), "free release") || strings.Contains(err.Error(), "S1's wake comes") {
		t.Fatalf("the waiter is promised no wake: %v", err)
	}
	if f, err := r.d.Free("release", "the merge is in; the owner is asking about the next one"); err != nil || f.By != "S1" ||
		strings.Contains(f.Text(), "background job") || !strings.Contains(f.Text(), "its owner") {
		t.Fatalf("%+v %v", f, err)
	}
	if _, err := r.d.Send(r.view("S2"), drive.Step{Line: "merge mine"}, drive.SendOptions{Hold: "release"}); err != nil {
		t.Fatal(err)
	}
	b.Done("merged")
	if y, err := r.d.Yield("S2", "mine now"); err != nil || len(y.Freed) != 1 || y.Freed[0] != "release" {
		t.Fatalf("an ended step's hold goes with it: %+v %v", y, err)
	}
}

// A conversation reopened by hand in another block keeps its label, goal,
// asks, park and how it was opened, by one command and under no second name.
// Two were refused as "label taken", closed on record to free the labels, and
// joined anew (2026-11-29).
func TestAConversationReopenedByHandKeepsItsRecord(t *testing.T) {
	r := newRig(t, "webhook")
	o, err := r.d.Open("S1", drive.Step{Line: "review it"}, drive.OpenOptions{Dir: r.w.Root, Model: "fable", Goal: new("Review it.")})
	if err != nil {
		t.Fatal(err)
	}
	c := r.w.Session(o.Block)
	ask, err := r.d.Ask("S1", "Keep it?", "Yes.", "It stays.", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.d.Park(r.view("S1"), ask+": keep it?", time.Time{}); err != nil {
		t.Fatal(err)
	}
	n := moved(r, c, "by hand")
	st, _ := r.d.Status(false)
	if next := st.Rows[0].Next; st.Rows[0].State != drive.Gone || !strings.Contains(next, "drive --batch b1 adopt "+short(n)) || strings.Contains(next, "open S1") {
		t.Fatalf("gone, its next is where it runs, never a second process on it: %q", next)
	}
	if _, err := r.d.Open("S1", drive.Step{}, drive.OpenOptions{Dir: r.w.Root, Resume: c.SID}); !isRefused(err) || !strings.Contains(err.Error(), "already runs, in block "+short(n)) {
		t.Fatalf("and an open of it is refused: %v", err)
	}
	if _, err := r.d.Open("other", drive.Step{}, drive.OpenOptions{Dir: r.w.Root, Resume: c.SID}); !isRefused(err) || !strings.Contains(err.Error(), "adopt "+short(n)) {
		t.Fatalf("under any label: %v", err)
	}
	// Either names it: the block, or the label it keeps.
	a, err := r.d.Adopt("S1", drive.AdoptOptions{})
	if err != nil || a.Label != "S1" || a.Block != n.Block || a.Joined {
		t.Fatalf("%+v %v", a, err)
	}
	if text := a.Text(); !strings.Contains(text, "S1 moved to where its conversation runs: block "+short(n)) || !strings.Contains(text, "it stays parked: "+ask) {
		t.Fatal(text)
	}
	evs, _ := r.b.Events()
	m := batch.Find(batch.Members(evs), "S1")
	if m.Goal != "Review it." || m.Model != "fable" || m.Stand.Custody != batch.Parked || m.LastSend == nil || m.Block != n.Block {
		t.Fatalf("%+v", m)
	}
	if got := len(batch.Members(evs)); got != 1 {
		t.Fatalf("it is one member: %d", got)
	}
}

// A member's block that runs another conversation is not the member: nothing
// is typed there under its label, and its own is gone until it is found.
func TestABlockRunningAnotherConversationIsNotItsMember(t *testing.T) {
	r := newRig(t, "webhook")
	c := adopted(t, r, "S1")
	v := r.view("S1")
	sid := c.SID
	c.Edit(func(c *testkit.Claude) { c.SID = "another" })
	done(c, "something else", "Else.")
	if _, err := r.d.Send(v, drive.Step{Line: "go on"}, drive.SendOptions{}); !isRefused(err) || !strings.Contains(err.Error(), "runs another conversation") {
		t.Fatalf("%v", err)
	}
	st, _ := r.d.Status(false)
	if row := st.Rows[0]; row.State != drive.Gone || !strings.Contains(row.Next, "another conversation runs in its block") {
		t.Fatalf("%+v", row)
	}
	// The one there joins under a label of its own once S1 is settled.
	if _, err := r.d.Adopt(short(c), drive.AdoptOptions{Label: "S2"}); !isRefused(err) || !strings.Contains(err.Error(), "is S1's, whose own conversation no longer runs there") {
		t.Fatalf("%v", err)
	}
	if _, err := r.d.CloseGone("S1"); err != nil {
		t.Fatal(err)
	}
	if a, err := r.d.Adopt(short(c), drive.AdoptOptions{Label: "S2"}); err != nil || !a.Joined {
		t.Fatalf("%+v %v", a, err)
	}
	// Reopened, S1's own comes back under its label, closed as it was.
	n := r.w.Add("again")
	n.Edit(func(n *testkit.Claude) { n.SID, n.Config = sid, c.Config })
	if a, err := r.d.Adopt(short(n), drive.AdoptOptions{}); err != nil || a.Label != "S1" || !strings.Contains(a.Text(), "S1 is back, its conversation reopened") {
		t.Fatalf("%+v %v", a, err)
	}
}

// A wake and a read name what was typed in a session's window since the step
// drive sent it, and never a step of drive's own: one that arrived as typed,
// after its start was lost, queued mid-turn, or recorded twice as a /compact
// is. 24 prompts were typed by hand into 8 of 47 driven
// sessions, and no wake said so (2026-11-30).
func TestAWakeNamesWhatDriveDidNotSend(t *testing.T) {
	r, _ := sessionRig(t)
	c := adopted(t, r, "S1")
	send := func(step string, opt drive.SendOptions) {
		t.Helper()
		if _, err := r.d.Send(r.view("S1"), drive.Step{Line: step}, opt); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	foreign := func() []string {
		t.Helper()
		rd, err := r.d.Read("S1", drive.ReadLast, 1)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range rd.Foreign {
			out = append(out, p.Text)
		}
		return out
	}
	none := func(what string) {
		t.Helper()
		if got := foreign(); len(got) != 0 {
			t.Errorf("%s is drive's own: %q", what, got)
		}
	}
	none("a step as typed")
	c.Edit(func(c *testkit.Claude) { c.SlowCompact = true })
	send("/compact", drive.SendOptions{})
	none("a compaction under way")
	c.Compacted()
	none("a compaction that ended")
	r.w.Clock.Sleep(time.Minute)
	c.Edit(func(c *testkit.Claude) {
		c.SlowCompact, c.DropHead = false, 3
		c.Reply = func(c *testkit.Claude, _ string) {} // the turn that lost its start still runs
	})
	send("rerun the whole suite", drive.SendOptions{})
	none("a step retyped after its start was lost")
	c.Edit(func(c *testkit.Claude) { c.Reply = nil })
	c.Done("Green.")
	// The same words by hand are the owner's: the row tells them apart.
	send("go on", drive.SendOptions{})
	c.Busy("go on")
	c.Done("Went on.")
	if got := foreign(); len(got) != 1 || got[0] != "go on" {
		t.Errorf("the owner's, in words drive had sent: %q", got)
	}
	c.Busy("more")
	if got := foreign(); len(got) != 2 || got[0] != "go on" || got[1] != "more" {
		t.Errorf("what was typed by hand: %q", got)
	}
	send("also run fable", drive.SendOptions{Queue: true})
	none("a queued step")
	c.Done("Done with it.")
	c.Done("And fable.")
	none("a queued step taken")
	r.w.Clock.Sleep(time.Minute)
	c.Busy("why did you pick astra?\nand not neon?")
	c.Done("It was warm.")
	c.Busy("ok, keep it")
	c.Done("Kept.")
	rd, _ := r.d.Read("S1", drive.ReadLast, 1)
	if text := rd.Text(); !strings.Contains(text, `not by drive: `) || !strings.Contains(text, `"why did you pick astra? and not neon?"; `) || !strings.Contains(text, `"ok, keep it"`) {
		t.Errorf("a read says so on one line:\n%s", text)
	}
	leftWake(t, r, c, "S1")
	if got := listened(t, r); !strings.Contains(got, "--- typed in S1's window since your last step, not by drive ---\n") || !strings.Contains(got, "]\nwhy did you pick astra?\nand not neon?\n") || !strings.Contains(got, "]\nok, keep it\n") {
		t.Errorf("a wake carries it whole:\n%s", got)
	}
	send("consult-then-build", drive.SendOptions{})
	none("what came before the step it was answered with")
}

// status names a session outside the batch every way its owner might: its
// window, its tab, where it works and its account, in whichever Rex session
// it is, and never a driver's own.
func TestStatusNamesASessionAnyWayItsOwnerMight(t *testing.T) {
	r, _ := sessionRig(t)
	c := r.w.Add("a status line")
	c.Edit(func(c *testkit.Claude) { c.Tab, c.Cwd, c.Rex = "cut-turn", "/w/ux/cut-turn-honesty", "elsewhere" })
	done(c, "go", "went")
	st, err := r.d.Status(false)
	if err != nil || len(st.Others) != 1 {
		t.Fatalf("the driver's own block is no session to adopt: %+v %v", st.Others, err)
	}
	text := st.Text(r.w.Clock.Now())
	if line := text[strings.Index(text, "other coding-agent sessions"):]; !strings.Contains(line, short(c)) || !strings.Contains(line, "cut-turn") || !strings.Contains(line, "/w/ux/cut-turn-honesty") || !strings.Contains(line, "acct@example.com") {
		t.Fatal(line)
	}
}

// A driver is its conversation: one whose tab was reopened elsewhere is still
// a driver's, neither listed nor adopted, though the record names its old
// block. The live driver's block was no longer its registered one (2026-11-30).
func TestADriverReopenedElsewhereIsNeitherListedNorAdopted(t *testing.T) {
	r, drv := sessionRig(t)
	again := moved(r, drv, "driver")
	st, err := r.d.Status(false)
	if err != nil || len(st.Others) != 0 {
		t.Fatalf("its driver is listed: %+v %v", st.Others, err)
	}
	if _, err := r.d.Adopt(short(again), drive.AdoptOptions{Label: "D"}); !isRefused(err) || !strings.Contains(err.Error(), "is the Claude Code session that drives batch") {
		t.Fatalf("and it is no session of its own: %v", err)
	}
}

// What drive says of a gone session its owner has leaves it theirs: a next:
// that brought it back would end the yield on no word of theirs.
func TestAGoneSessionItsOwnerHasStaysTheirs(t *testing.T) {
	r := newRig(t, "webhook")
	c := adopted(t, r, "S1")
	done(c, "onboard", "Analysis.")
	if _, err := r.d.Yield("S1", "asking it some questions"); err != nil {
		t.Fatal(err)
	}
	theirs := func(what string) {
		t.Helper()
		st, err := r.d.Status(false)
		if err != nil {
			t.Fatal(err)
		}
		rd, err := r.d.Read("S1", drive.ReadLast, 1)
		if err != nil {
			t.Fatal(err)
		}
		for where, next := range map[string]string{"status": st.Rows[0].Next, "read": rd.Next} {
			// Whoever runs what it names has read that it is theirs first.
			if has, run := strings.Index(next, "its owner has it"), strings.Index(next, "drive --batch"); has != 0 || run < has {
				t.Errorf("%s, %s: %q", what, where, next)
			}
		}
		if !strings.Contains(rd.Text(), "asking it some questions") {
			t.Errorf("%s: a read says who has it:\n%s", what, rd.Text())
		}
	}
	if err := r.w.Close(c.Block); err != nil {
		t.Fatal(err)
	}
	theirs("its tab closed")
	reopened(r, c, "by hand")
	theirs("its tab reopened by hand")
	// Put on record closed, it comes back where it runs, never as a second process.
	if _, err := r.d.Adopt("S1", drive.AdoptOptions{}); err != nil {
		t.Fatalf("on their word it comes back: %v", err)
	}
}

// What its owner typed while they had a session is told however it comes back:
// read while it is gone, and after the open that resumes it, as by an adopt.
func TestWhatTheOwnerTypedOutlivesTheTab(t *testing.T) {
	r := newRig(t, "webhook")
	c := adopted(t, r, "S1")
	done(c, "onboard", "Analysis.")
	if _, err := r.d.Yield("S1", "asking it some questions"); err != nil {
		t.Fatal(err)
	}
	c.Busy("use Postgres, not SQLite")
	c.Done("Postgres it is.")
	if err := r.w.Close(c.Block); err != nil {
		t.Fatal(err)
	}
	told := func(when string) {
		t.Helper()
		rd, err := r.d.Read("S1", drive.ReadLast, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range rd.Foreign {
			if p.Text == "use Postgres, not SQLite" {
				return
			}
		}
		t.Errorf("%s, a read tells it: %+v", when, rd.Foreign)
	}
	told("gone")
	r.w.Clock.Sleep(time.Minute)
	if _, err := r.d.Open("S1", drive.Step{}, drive.OpenOptions{Dir: r.w.Root, Resume: c.SID}); err != nil {
		t.Fatal(err)
	}
	told("resumed by an open")
}

// A close of a gone session whose conversation runs elsewhere gives the adopt
// that brings it back, not an open that refuses.
func TestAClosedGoneSessionComesBackWhereItRuns(t *testing.T) {
	r := newRig(t, "webhook")
	c := adopted(t, r, "S1")
	n := moved(r, c, "by hand")
	out, err := r.d.CloseGone("S1")
	if err != nil || !strings.Contains(out.Text(), "adopt "+short(n)) || strings.Contains(out.Text(), "--resume") {
		t.Fatalf("%+v %v", out, err)
	}
}

// A session working as it joins shows its stages, which is all that says where
// it is, and no batch that wakes no one is promised a wake.
func TestAnAdoptMidTurnShowsTheStages(t *testing.T) {
	r := newRig(t, "none")
	prog := &taking{prs: prs{}}
	r.d.Progress = prog
	c := r.w.Add("cut")
	prog.prs[c.SID] = progress.Summary{Stages: stages(ran("consult", r.w.Clock.Now()))}
	c.Busy("build it")
	a, err := r.d.Adopt(short(c), drive.AdoptOptions{Label: "cut-turn"})
	if err != nil {
		t.Fatal(err)
	}
	if text := a.Text(); !strings.Contains(text, "- cut-turn: working at cut-turn@") || !strings.Contains(text, "cut-turn's transcript shows") ||
		strings.Contains(text, "its wake comes") || !strings.Contains(text, "next: hear its turn end: drive --batch b1 wait cut-turn") {
		t.Fatal(text)
	}
}

// What drive tells a batch's driver to run about a session outside it is the
// adopt: every other action on it refuses.
func TestASessionOutsideTheBatchIsToldToJoinFirst(t *testing.T) {
	r := newRig(t, "webhook")
	c := r.w.Add("out")
	c.Busy("clean up")
	c.Ask("rm -rf node_modules/.vite")
	rd, err := r.d.Read(short(c), drive.ReadPending, 0)
	if err != nil || !strings.Contains(rd.Next, "adopt "+short(c)+" --as LABEL") || strings.Contains(rd.Next, "respond") {
		t.Fatalf("%+v %v", rd, err)
	}
	e, err := r.d.Wait(short(c), time.Minute, 10*time.Minute)
	if err != nil || !strings.Contains(e.Next, "adopt "+short(c)+" --as LABEL") || strings.Contains(e.Next, "respond") {
		t.Fatalf("%+v %v", e, err)
	}
}

// A send --as of a member is told to leave --as out, as an adopt would refuse it.
func TestSendAsOfAMemberNamesNoAdopt(t *testing.T) {
	r := newRig(t, "webhook")
	adopted(t, r, "S1")
	if err := r.d.JoinsByAdopt("S1", "S1"); !isRefused(err) || strings.Contains(err.Error(), "adopt S1") || !strings.Contains(err.Error(), "leave out --as") {
		t.Fatalf("%v", err)
	}
	c := r.w.Add("two")
	if err := r.d.JoinsByAdopt(short(c), "S2"); !isRefused(err) || !strings.Contains(err.Error(), "adopt "+short(c)+" --as S2") {
		t.Fatalf("%v", err)
	}
}

// A driver whose tab was reopened in another block is still its batch's: the
// doorbell rings it there, the page knows it works, and no other Claude Code
// session's batch replaces its own. One whose conversation runs nowhere is
// rung nowhere and keeps no one out (the live driver's tab had moved, 2026-11-30).
func TestADriverReopenedElsewhereStillDrives(t *testing.T) {
	waiting := func(t *testing.T) (*rig, *testkit.Claude, *drive.Driver) {
		r, drv := sessionRig(t)
		// The rig's own batch ends first: a conversation that drove two started
		// at one instant would act in either.
		if _, err := r.d.EndBatch(); err != nil {
			t.Fatal(err)
		}
		st, err := r.d.StartBatch(drive.BatchOptions{Name: "b2", Wake: batch.WakeSession, Driver: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		r.b = st.Batch
		c := adopted(t, r, "S1")
		done(c, "go", "went")
		if _, err := r.d.Notify("drive-b2-"+short(c), "S1", time.Second); err != nil {
			t.Fatal(err)
		}
		r.w.Clock.Sleep(5 * time.Minute)
		o := r.w.Add("other")
		other := *r.d
		other.Caller = drive.Caller{SID: o.SID, Block: o.Block, Config: o.Config}
		return r, drv, &other
	}
	start := drive.BatchOptions{Name: "b3", Wake: batch.WakeSession, Driver: "claude"}
	t.Run("reopened by hand", func(t *testing.T) {
		r, drv, other := waiting(t)
		n := moved(r, drv, "driver")
		if _, err := other.StartBatch(start); !isRefused(err) || !strings.Contains(err.Error(), "block "+short(n)) {
			t.Fatalf("its batch is replaced by no other session's, and the refusal says where it runs: %v", err)
		}
		n.Busy("a long wake turn")
		if ov, err := r.d.Overview(true); err != nil || ov.Unheard != "" {
			t.Fatalf("mid-turn, it starts its listener as that turn ends: %q %v", ov.Unheard, err)
		}
		n.Done("handled")
		rang, err := r.d.Doorbell(r.b)
		if typed, _ := n.Seen(); err != nil || rang == "" || len(typed) != 1 || strings.TrimLeft(typed[0], " ") != rang {
			t.Fatalf("it is rung where it runs: %q %v %q", rang, err, typed)
		}
		if told := r.events(batch.KindTold); len(told) != 1 || told[0].Block != n.Block {
			t.Fatalf("and the ring is on record there: %+v", told)
		}
	})
	t.Run("running nowhere", func(t *testing.T) {
		r, drv, other := waiting(t)
		if err := r.w.Close(drv.Block); err != nil {
			t.Fatal(err)
		}
		if rang, err := r.d.Doorbell(r.b); rang != "" || err != nil {
			t.Fatalf("no one is rung: %q %v", rang, err)
		}
		if _, err := other.StartBatch(start); err != nil {
			t.Fatalf("a driver that ended keeps no one out: %v", err)
		}
	})
}

// A command is let at a session in one place, which says what for and refuses
// one its owner has; a command of its own that takes the session's lock, or
// types past an action, would reach a session its owner is talking to.
func TestASessionIsTakenInOnePlace(t *testing.T) {
	only := map[string]string{"own": "action.go open.go", "ownedHere": "action.go", "hasIt": "action.go"}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(src, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "d" {
				if in, held := only[sel.Sel.Name]; held && !strings.Contains(in, f) {
					t.Errorf("%s calls d.%s: take the session through take or onView, or admit for a run that is no driver's, saying what for (action.go)", f, sel.Sel.Name)
				}
			}
			if x, ok := sel.X.(*ast.SelectorExpr); ok && x.Sel.Name == "Term" && (sel.Sel.Name == "Type" || sel.Sel.Name == "Key") && f != "action.go" && f != "open.go" {
				t.Errorf("%s calls Term.%s: an action reaches the keyboard through its typeInto and press (action.go); open.go types only its launch line into a shell", f, sel.Sel.Name)
			}
			return true
		})
	}
}
