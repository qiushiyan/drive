package drive

import (
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
)

// A session that waits on something else than its driver says so wherever it
// is read: a custody added without its words would read as driven, its wake
// due and its place on the page the next step's.
func TestEveryCustodyIsNamedWhereItIsRead(t *testing.T) {
	b := &batch.Batch{}
	for _, c := range batch.Custodies() {
		m := &batch.Member{Label: "S1", Stand: batch.Stand{Custody: c, Why: "waits for A1", At: time.Now()}}
		if c == batch.Driven {
			continue
		}
		if custodyGroups[c] == "" {
			t.Errorf("a %s session has no group on the owner's page: give it one in custodyGroups (overview.go)", c)
		}
		d := &Driver{}
		w := d.wakeOf(b, m, Row{}, batch.Hearing{}, time.UTC, "", parkEnd{})
		if w.kind == wakeNever || w.Due != "" || !strings.Contains(w.Watch, "waits for A1") {
			t.Errorf("status says nothing of a %s session: give it a case in wakeOf (status.go): %+v", c, w)
		}
		// A watch that outlives the hand-over posts nothing.
		if p := (wakeFacts{member: m}).plan(); p.covered == c.Acts() {
			t.Errorf("a watch of a %s session posts: plan (pace.go) says %+v", c, p)
		}
	}
}

// A watch that looked before the hand-over, its wake ready longer than any run
// of the driver's holds one, claims no post: the log decides, under its lock.
func TestAClaimAfterAYieldPostsNothing(t *testing.T) {
	now := time.Now()
	for _, yielded := range []bool{false, true} {
		st := batch.Store{Dir: t.TempDir()}
		b, _, err := st.New(batch.Meta{Name: "b1", Started: now, Wake: "session"})
		if err != nil {
			t.Fatal(err)
		}
		rows := []batch.Event{{At: now.Add(-time.Hour), Kind: batch.KindAdopt, Session: "S1", Block: "b", SID: "s"}}
		if yielded {
			rows = append(rows, batch.Event{At: now.Add(-30 * time.Minute), Kind: batch.KindYield, Session: "S1", Reason: "mine"})
		}
		if err := b.Append(rows...); err != nil {
			t.Fatal(err)
		}
		e := &Ending{Label: "S1", Block: "b"}
		(&Driver{Store: st}).claim(b, e, &pace{ready: now.Add(-time.Hour)})
		if e.Covered != yielded || e.claimed == yielded {
			t.Errorf("yielded %v: covered %v, claimed %v", yielded, e.Covered, e.claimed)
		}
	}
}
