package batch

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNewUseCurrent(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	if _, err := s.Current(""); err != ErrNoBatch {
		t.Fatalf("no batch yet: %v", err)
	}
	b, _, err := s.New(Meta{Name: "2026-10-22", Started: time.Now(), Wake: "webhook"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.New(Meta{Name: "2026-10-22"}); err == nil || !strings.Contains(err.Error(), "batch use") {
		t.Fatalf("a used name is refused: %v", err)
	}
	if _, _, err := s.New(Meta{Name: "../x"}); err == nil {
		t.Fatal("a name that leaves the store is refused")
	}
	cur, err := s.Current("")
	if err != nil || cur.Meta.Name != b.Meta.Name || cur.Meta.Wake != "webhook" {
		t.Fatalf("current: %+v %v", cur, err)
	}
	if _, replaced, err := s.New(Meta{Name: "next", Started: time.Now()}); err != nil || replaced == nil || replaced.Meta.Name != "2026-10-22" {
		t.Fatalf("next replaces 2026-10-22: %+v %v", replaced, err)
	}
	if _, err := s.Use("2026-10-22", time.Now()); err != nil {
		t.Fatal(err)
	}
	if cur, _ := s.Current(""); cur.Meta.Name != "2026-10-22" {
		t.Fatal("use switches the current batch")
	}
}

// Each driver drives a batch of its own: one driver starting, using or
// ending a batch leaves every other driver's current one as it was.
func TestEachDriverHasItsOwnCurrentBatch(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	at := time.Date(2026, 10, 28, 13, 0, 0, 0, time.UTC)
	mustNew := func(m Meta) *Batch {
		t.Helper()
		b, _, err := s.New(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	mustNew(Meta{Name: "2026-10-27", Started: at, Wake: "webhook", Webhook: "session-driver"})
	mustNew(Meta{Name: "verify", Started: at.Add(time.Minute), Wake: "none"})
	_, replaced, err := s.New(Meta{Name: "itell-2026-10-28", Started: at.Add(2 * time.Minute), Wake: "webhook", Webhook: "itell", Driver: "itell"})
	if err != nil || replaced != nil {
		t.Fatalf("itell's first batch replaces none of another driver's: %+v %v", replaced, err)
	}
	for driver, want := range map[string]string{"session-driver": "2026-10-27", "": "verify", "itell": "itell-2026-10-28"} {
		if cur, err := s.Current(driver); err != nil || cur.Meta.Name != want {
			t.Fatalf("driver %q drives %s: %+v %v", driver, want, cur, err)
		}
	}
	live, err := s.Live()
	if err != nil || len(live) != 3 || live[0].Meta.Name != "2026-10-27" || live[2].Meta.Name != "itell-2026-10-28" {
		t.Fatalf("three live batches, oldest first: %+v %v", live, err)
	}
	if err := s.End("2026-10-27", at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Current("session-driver"); err != ErrNoBatch {
		t.Fatalf("an ended batch is nobody's current: %v", err)
	}
	if err := s.End("2026-10-27", at.Add(time.Hour)); err == nil || !strings.Contains(err.Error(), "not live") {
		t.Fatalf("a batch ends once: %v", err)
	}
	d, _ := s.Drivers()
	if _, ok := d.Ended["2026-10-27"]; !ok || d.Current["itell"] != "itell-2026-10-28" {
		t.Fatalf("2026-10-27 ended, itell's untouched: %+v", d)
	}
	if _, err := s.Use("2026-10-27", at.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Drivers(); d.Current["session-driver"] != "2026-10-27" || !d.Ended["2026-10-27"].IsZero() {
		t.Fatalf("a used batch is live again: %+v", d)
	}
}

// A store an older drive kept has one current batch for every driver: it
// becomes the current batch of the driver that batch names, once.
func TestAnOlderStoresCurrentBatchCarriesOver(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	if _, _, err := s.New(Meta{Name: "2026-10-27", Started: time.Now(), Wake: "webhook", Webhook: "session-driver"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.changesPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("batches", "2026-10-27"), filepath.Join(s.Dir, "current")); err != nil {
		t.Fatal(err)
	}
	cur, err := s.Current("session-driver")
	if err != nil || cur.Meta.Name != "2026-10-27" {
		t.Fatalf("the older current batch is its driver's: %+v %v", cur, err)
	}
	if _, err := s.Current(""); err != ErrNoBatch {
		t.Fatalf("and no other driver's: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(s.Dir, "current")); !os.IsNotExist(err) {
		t.Fatalf("the older link is gone, so no older drive reads it: %v", err)
	}
}

func TestSendsAreNeverOverwritten(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	b, _, _ := s.New(Meta{Name: "b", Started: time.Now()})
	p1, _ := b.SaveSend("T1", []byte("one"))
	p2, _ := b.SaveSend("T1", []byte("two"))
	if p1 == p2 {
		t.Fatal("each send gets its own file")
	}
	if got, _ := os.ReadFile(p1); string(got) != "one" {
		t.Fatalf("the first file keeps what was sent: %q", got)
	}
}

func TestDerivedViews(t *testing.T) {
	t0 := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	evs := []Event{
		{At: at(0), Kind: KindOpen, Session: "T1", Block: "block:aaaa-111111"},
		{At: at(1), Kind: KindSendIntent, Session: "T1", Intent: "i1", Hold: "release"},
		{At: at(2), Kind: KindSend, Session: "T1", Intent: "i1", Outcome: "arrived", Hold: "release"},
		{At: at(2), Kind: KindSendIntent, Session: "T1", Intent: "i0", Hold: "deploy"},
		{At: at(2), Kind: KindFailure, Session: "T1", Intent: "i0", Reason: "Type failed"},
		{At: at(3), Kind: KindSendIntent, Session: "T1", Intent: "i2", Text: "next"},
		{At: at(4), Kind: KindGrant, ID: "G1", Scope: "merge"},
		{At: at(5), Kind: KindAsk, ID: "A1", Question: "q"},
		{At: at(9), Kind: KindAnswer, Ref: "A1", Took: "recommended"},
		{At: at(10), Kind: KindPark, Session: "T1", Reason: "waits on Qiushi"},
	}
	ms := Members(evs)
	if len(ms) != 1 || ms[0].LastSend == nil || ms[0].Stand.Custody != Parked || ms[0].Stand.Why != "waits on Qiushi" {
		t.Fatalf("members: %+v", ms[0])
	}
	if Find(ms, "111111") != ms[0] || Find(ms, "T1") != ms[0] || Find(ms, "11") != nil {
		t.Fatal("find by label or six characters of the block")
	}
	if p := Unresolved(evs, "T1"); len(p) != 1 || p[0].Intent != "i2" {
		t.Fatalf("the intent with no outcome is unresolved: %+v", p)
	}
	// A hold is taken from admission; a send that failed before reaching its session took none.
	if h := Holds(evs); len(h) != 1 || h[0].Session != "T1" || h[0].Name != "release" || !h[0].Since.Equal(at(1)) || h[0].Pending {
		t.Fatalf("holds: %+v", h)
	}
	g, asks, _ := Records(evs)
	if len(g) != 1 || len(asks) != 1 || asks[0].Answer == nil || asks[0].Answer.Took != "recommended" {
		t.Fatalf("records: %+v %+v", g, asks)
	}
	if NextID(evs, KindAsk, "A") != "A2" {
		t.Fatal("next id")
	}
	// A hold a driver freed is no one's until a later send takes it, and the
	// free is a driver's trace.
	free := Event{At: at(11), Kind: KindFree, Session: "T1", Hold: "release", Intent: "i1", Reason: "the job it left is its eval"}
	freed := append(evs, free)
	if h := Holds(freed); len(h) != 0 {
		t.Fatalf("freed, release is no one's: %+v", h)
	}
	if !Heard(free) || Acted(free) {
		t.Fatal("a free shows a driver ran, and changes no session")
	}
	again := append(freed,
		Event{At: at(12), Kind: KindOpen, Session: "T2", Block: "block:aaaa-222222"},
		Event{At: at(13), Kind: KindSendIntent, Session: "T2", Intent: "i3", Hold: "release"})
	if h := Holds(again); len(h) != 1 || h[0].Session != "T2" || h[0].Intent != "i3" || !h[0].Pending {
		t.Fatalf("a later send takes it again: %+v", h)
	}
}

func TestOwnRefusesASecondDriver(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	release, err := s.Own("block:1", "b1", "sending T1 \"recap\"")
	if err != nil {
		t.Fatal(err)
	}
	if o := s.Busy("block:1"); o == nil || o.What != "sending T1 \"recap\"" {
		t.Fatalf("busy names the owner: %+v", o)
	}
	var busy *Busy
	if _, err := s.Own("block:1", "b1", "closing T1"); !errors.As(err, &busy) || busy.What != "sending T1 \"recap\"" {
		t.Fatalf("a second owner is refused with the first's action: %v", err)
	}
	if _, err := s.Own("block:2", "b1", "x"); err != nil {
		t.Fatalf("another session is free: %v", err)
	}
	release()
	if s.Busy("block:1") != nil {
		t.Fatal("released")
	}
	again, err := s.Own("block:1", "b1", "closing T1")
	if err != nil {
		t.Fatal(err)
	}
	again()
}

// A goal belongs to its label: an open sets it once its block opens, a
// failed open leaves the one the label had, and a reopen or relaunch without
// a goal keeps it, whichever of an open's two records comes last.
func TestAGoalOutlivesReopensAndFailedOpens(t *testing.T) {
	t0 := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	goal := func(evs []Event, label string) string {
		if m := Find(Members(evs), label); m != nil {
			return m.Goal
		}
		return "(no member)"
	}
	evs := []Event{
		{At: at(0), Kind: KindOpenIntent, Session: "S1", Intent: "o1", Goal: "never opened"},
		{At: at(1), Kind: KindFailure, Session: "S1", Intent: "o1", Reason: "Rex did not open a block"},
	}
	if got := goal(evs, "S1"); got != "(no member)" {
		t.Fatalf("a failed open makes no member: %q", got)
	}
	evs = append(evs,
		Event{At: at(2), Kind: KindOpenIntent, Session: "S1", Intent: "o2"},
		Event{At: at(3), Kind: KindOpen, Session: "S1", Intent: "o2", Block: "b1", Outcome: "starting"},
		Event{At: at(4), Kind: KindOpen, Session: "S1", Block: "b1", SID: "s1"})
	if got := goal(evs, "S1"); got != "" {
		t.Fatalf("a failed open's goal is not the label's: %q", got)
	}
	evs = append(evs,
		Event{At: at(5), Kind: KindOpenIntent, Session: "S1", Intent: "o3", Goal: "keep settled facts"},
		// A driver that ended before recording the open: the next one settles it from the block.
		Event{At: at(6), Kind: KindOpen, Session: "S1", Intent: "o3", Block: "b2"},
		Event{At: at(7), Kind: KindOpen, Session: "S1", Block: "b2", SID: "s2"})
	if got := goal(evs, "S1"); got != "keep settled facts" {
		t.Fatalf("an open's goal stands once its block opens, through both records: %q", got)
	}
	evs = append(evs,
		Event{At: at(8), Kind: KindClose, Session: "S1"},
		Event{At: at(9), Kind: KindOpenIntent, Session: "S1", Intent: "o4"},
		Event{At: at(10), Kind: KindOpen, Session: "S1", Intent: "o4", Block: "b3"},
		Event{At: at(11), Kind: KindOpen, Session: "S1", Block: "b3", SID: "s2", Ref: "s2"})
	if got := goal(evs, "S1"); got != "keep settled facts" {
		t.Fatalf("a relaunch without a goal keeps the label's: %q", got)
	}
	evs = append(evs,
		Event{At: at(12), Kind: KindOpenIntent, Session: "S1", Intent: "o5", Goal: "a relaunch that failed"},
		Event{At: at(13), Kind: KindFailure, Session: "S1", Intent: "o5"})
	if got := goal(evs, "S1"); got != "keep settled facts" {
		t.Fatalf("a relaunch that failed leaves the label's goal: %q", got)
	}
	evs = append(evs,
		Event{At: at(14), Kind: KindGoal, Session: "S1", Goal: "decide whether the summariser replaces develop's"},
		Event{At: at(15), Kind: KindAdopt, Session: "P0", Block: "b4", SID: "s4"})
	if got := goal(evs, "S1"); got != "decide whether the summariser replaces develop's" {
		t.Fatalf("a recorded goal replaces the open's: %q", got)
	}
	if got := goal(evs, "P0"); got != "" {
		t.Fatalf("an adopted session has no goal until one is recorded: %q", got)
	}
}

// A session refused on a hold waits for it until it is sent a step or
// closes, whichever name the log knows it by. On 2026-11-09 a block was
// refused before it joined the batch, joined as S1 a minute later, was
// parked and sent on, and closed that night; status listed the block as
// waiting for the hold all the while, since the refusal named it by its
// block id and nothing after it did.
func TestAWaiterIsDoneUnderTheLabelItJoinedAs(t *testing.T) {
	t0 := time.Date(2026, 11, 9, 14, 46, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	const block = "block:00000000-0000-0000-0000-000000a00002"
	refused := Event{At: at(0), Kind: KindRefused, Session: "a00002", Hold: "release", Path: "/tmp/merge.md"}
	joined := []Event{refused,
		{At: at(1), Kind: KindAdopt, Session: "S1", Block: block, SID: "s1"},
		{At: at(1), Kind: KindSendIntent, Session: "S1", Intent: "i1"}}
	sent := Event{At: at(2), Kind: KindSend, Session: "S1", Intent: "i1", Outcome: "arrived"}
	with := func(evs []Event, more ...Event) []Event { return append(append([]Event{}, evs...), more...) }
	for _, tc := range []struct {
		name string
		evs  []Event
		want string // the session waiting for release, "" when none does
	}{
		{"refused, and nothing since", []Event{refused}, "a00002"},
		{"joined, and sent its first step", with(joined, sent), ""},
		{"joined, its first step lost on the way", with(joined, Event{At: at(2), Kind: KindFailure, Session: "S1", Intent: "i1"}), "S1"},
		{"joined, sent on, parked and sent again, then closed", with(joined, sent,
			Event{At: at(30), Kind: KindPark, Session: "S1", Reason: "waits for release, held by S2"},
			Event{At: at(300), Kind: KindSend, Session: "S1", Outcome: "arrived"},
			Event{At: at(560), Kind: KindClose, Session: "S1"}), ""},
		{"closed by its block, never having joined", []Event{refused, {At: at(1), Kind: KindClose, Session: "a00002"}}, ""},
		{"a session of the batch, parked behind the hold", []Event{
			{At: at(0), Kind: KindAdopt, Session: "S4", Block: "block:00000000-0000-0000-0000-000000a00004"},
			{At: at(1), Kind: KindRefused, Session: "S4", Hold: "release", Text: "merge it"},
			{At: at(2), Kind: KindPark, Session: "S4", Reason: "waits for release, held by S2"}}, "S4"},
		{"a session of the batch, closed", []Event{
			{At: at(0), Kind: KindAdopt, Session: "S4", Block: "block:00000000-0000-0000-0000-000000a00004"},
			{At: at(1), Kind: KindRefused, Session: "S4", Hold: "release", Text: "merge it"},
			{At: at(2), Kind: KindClose, Session: "S4"}}, ""},
		{"a session of the batch, while another block joins", []Event{
			{At: at(0), Kind: KindAdopt, Session: "S4", Block: "block:00000000-0000-0000-0000-000000a00004"},
			{At: at(1), Kind: KindRefused, Session: "S4", Hold: "release", Text: "merge it"},
			{At: at(2), Kind: KindAdopt, Session: "S5", Block: "block:00000000-0000-0000-0000-000000a00005"},
			{At: at(3), Kind: KindSend, Session: "S5", Outcome: "arrived"}}, "S4"},
	} {
		got := ""
		for _, w := range Waiting(tc.evs) {
			if w.Hold != "release" || got != "" {
				t.Errorf("%s: %+v", tc.name, Waiting(tc.evs))
			}
			got = w.Session
		}
		if got != tc.want {
			t.Errorf("%s: %q waits for release, want %q", tc.name, got, tc.want)
		}
	}
	// What it was refused goes with it under its label.
	if w := Waiting(with(joined, Event{At: at(2), Kind: KindFailure, Session: "S1", Intent: "i1"})); len(w) != 1 || w[0].Path != "/tmp/merge.md" || !w[0].Since.Equal(at(0)) {
		t.Errorf("the waiter keeps the step it was refused: %+v", w)
	}
}

// Every custody says what it means for its readers: a new one without a row
// in rules has no name, and would read as a session nobody drives.
func TestEveryCustodyIsDeclared(t *testing.T) {
	names := map[string]bool{}
	for _, c := range Custodies() {
		if c.String() == "" || names[c.String()] {
			t.Errorf("custody %d has no name of its own: declare it in rules (internal/batch/custody.go)", c)
		}
		names[c.String()] = true
		if c.Wakes() && !c.Acts() {
			t.Errorf("a %s session wakes a driver that may not act on it", c)
		}
	}
	if got := (Stand{}).Custody; got != Driven {
		t.Fatalf("a session nothing is said of is its driver's, not %s", got)
	}
}

// Who has a member, and where its conversation runs, as the log tells it: a
// park and a yield replace each other, its driver bringing it back ends a
// yield but not a park, and its conversation in another block keeps its record.
func TestAMemberChangesHandsAndBlocks(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	evs := []Event{
		{At: at(0), Kind: KindOpen, Session: "S1", Block: "b1", SID: "s1", Dir: "/w", Model: "fable", Effort: "xhigh"},
		{At: at(1), Kind: KindSend, Session: "S1", Outcome: SendArrived, Text: "go"},
		{At: at(2), Kind: KindPark, Session: "S1", Reason: "waits for A1"},
	}
	stand := func(more ...Event) *Member { return Members(append(slices.Clone(evs), more...))[0] }
	yield := Event{At: at(3), Kind: KindYield, Session: "S1", Reason: "asking it some questions"}
	if m := stand(yield); m.Stand.Custody != Yielded || m.Stand.Why != "asking it some questions" || !m.Stand.At.Equal(at(3)) || m.Stand.Acts() || m.Stand.Wakes() {
		t.Fatalf("a yield replaces a park: %+v", m.Stand)
	}
	back := Event{At: at(4), Kind: KindAdopt, Session: "S1", Block: "b1", SID: "s1"}
	if m := stand(yield, back); m.Stand.Custody != Driven || !m.Shown.Equal(at(4)) || m.LastSend == nil {
		t.Fatalf("taken back, it is its driver's: %+v", m)
	}
	moved := Event{At: at(5), Kind: KindAdopt, Session: "S1", Block: "b2", SID: "s1", Ref: "s1", Account: "other"}
	m := stand(moved)
	if len(Members(append(slices.Clone(evs), moved))) != 1 || m.Block != "b2" || m.Stand.Custody != Parked || m.LastSend == nil ||
		m.Model != "fable" || m.Effort != "xhigh" || m.Dir != "/w" || m.Account != "other" {
		t.Fatalf("its conversation in another block keeps its park, its record and how it was opened: %+v", m)
	}
	if m := stand(yield, moved); m.Stand.Custody != Driven {
		t.Fatalf("brought back in another block, it is its driver's again: %+v", m.Stand)
	}
	if m := stand(yield, Event{At: at(6), Kind: KindOpen, Session: "S1", Block: "b3", SID: "s1", Ref: "s1"}); m.Stand.Custody != Driven {
		t.Fatalf("as it is once an open brings its conversation back: %+v", m.Stand)
	}
}

// A view its driver was shown as it adopted the session stands as a wake it
// heard: nothing done about it is worth one more word, and no more.
func TestAnAdoptionThatShowsATurnStandsAsAWakeHeard(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	evs := []Event{
		{At: at(0), Kind: KindOpen, Session: "S1", Block: "b1", SID: "s1"},
		{At: at(1), Kind: KindWatch, Session: "S1", Block: "b1"},
		{At: at(2), Kind: KindPosting, Session: "S1", Block: "b1", View: "S1@1", Why: "turn-ended"},
		{At: at(2), Kind: KindWake, Session: "S1", Block: "b1", View: "S1@1", Inbox: true, Why: "turn-ended"},
		{At: at(3), Kind: KindYield, Session: "S1", Reason: "mine"},
		{At: at(9), Kind: KindAdopt, Session: "S1", Block: "b1", SID: "s1", View: "S1@2"},
	}
	m := Members(evs)[0]
	if told, ok := m.Wake.ToldOf("S1@2"); !ok || !told.Heard || !told.Shown || told.Times != 1 {
		t.Fatalf("%+v %v", told, ok)
	}
	if s, since := m.Wake.Standing(at(10)); s != WakeUnhandled || !since.Equal(at(9)) {
		t.Fatalf("its driver owes it a decision since then: %v %v", s, since)
	}
	if n := len(Posts(evs)); n != 1 {
		t.Fatalf("and it is no post: %d", n)
	}
	sent := append(slices.Clone(evs), Event{At: at(12), Kind: KindSend, Session: "S1", Outcome: SendArrived})
	if s, _ := Members(sent)[0].Wake.Standing(at(13)); s != WakeActed {
		t.Fatalf("a step after it is that decision: %v", s)
	}
}

// A row leaves out every field its kind does not use, and words that are not
// UTF-8 stand in it as U+FFFD: they keep no event out of the log.
func TestARowHoldsOnlyWhatItsEventSays(t *testing.T) {
	b := &Batch{Dir: t.TempDir()}
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if err := b.Append(Event{At: at, Kind: KindReply, Note: "caf\xe9 <b>", Answers: []Said{{Ask: "A1", Stood: at}}}); err != nil {
		t.Fatal(err)
	}
	row, _ := os.ReadFile(b.logPath())
	if want := `{"at":"2026-11-01T00:00:00Z","kind":"reply","answers":[{"ask":"A1","stood":"2026-11-01T00:00:00Z"}],"note":"caf` + "\uFFFD" + ` <b>"}` + "\n"; string(row) != want {
		t.Fatalf("got  %s\nwant %s", row, want)
	}
	if evs, err := b.Events(); err != nil || len(evs) != 1 || evs[0].Note != "caf\uFFFD <b>" {
		t.Fatalf("%+v %v", evs, err)
	}
}

// Rows an older drive wrote still read: a session refused a hold by its block
// waits under the label it then joined as, and a turn that only carried the
// notice is no step.
func TestAnOlderDrivesRowsStillRead(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	evs := []Event{
		{At: t0, Kind: KindRefused, Session: "aaa111", Hold: "release", Text: "merge"},
		{At: t0, Kind: KindAdopt, Session: "S1", Block: "block:x-aaa111", SID: "s1"},
		{At: t0, Kind: KindSendIntent, Session: "S1", Mode: "notice", Intent: "n", Text: "Read /n and do what it asks.", Notice: true},
	}
	if w := Waiting(evs); len(w) != 1 || w[0].Session != "S1" {
		t.Fatalf("%+v", w)
	}
	if !OldNotice(evs[2]) || OldNotice(evs[0]) {
		t.Fatal("the notice's turn is known by its mode")
	}
}
