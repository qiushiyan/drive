package drive_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/drive"
)

// newDriverBatch starts a batch for driver, as its own batch new would,
// and has r act as that driver.
func newDriverBatch(t *testing.T, r *rig, name, driver string) *batch.Batch {
	t.Helper()
	// A batch with no webhook named wakes through the configuration's, which a webhook rig sets.
	wake := "none"
	if r.d.Cfg.Webhook.URL != "" {
		wake = "webhook"
	}
	b, _, err := r.d.Store.New(batch.Meta{Name: name, Started: r.w.Clock.Now(), Wake: wake, Driver: driver})
	if err != nil {
		t.Fatal(err)
	}
	r.d.DriverName = driver
	return b
}

// A session belongs to the live batch that brought it in: another driver
// reads it and is told whose it is, and every action of theirs on it is
// refused before it touches the session. The driver that brought it in
// carries it over into its own next batch.
func TestASessionAnotherDriverDrivesIsTheirs(t *testing.T) {
	r := newRig(t, "webhook")
	newDriverBatch(t, r, "2026-10-27", "session-driver")
	on := adopted(t, r, "ON")
	block := on.Block[len(on.Block)-6:]
	newDriverBatch(t, r, "itell-2026-10-28", "itell")

	rd, err := r.d.Read(block, drive.ReadLast, 10)
	if err != nil || !strings.Contains(rd.DrivenBy, "ON in batch 2026-10-27, driver session-driver") || rd.Next != "" {
		t.Fatalf("a read names the driver that drives it, and gives nothing to run: %+v %v", rd, err)
	}
	v := rd.View.String()
	typed, _ := on.Seen()
	for what, act := range map[string]func() error{
		"send": func() error {
			_, err := r.d.Send(v, drive.Step{Line: "go"}, drive.SendOptions{})
			return err
		},
		"respond": func() error { _, err := r.d.Respond(v, "interrupt"); return err },
		"park":    func() error { return r.d.Park(v, "waits", r.later()) },
		"close":   func() error { return r.d.Close(v) },
		"watch":   func() error { _, err := r.d.Watch(block); return err },
		"adopt":   func() error { _, err := r.d.Adopt(block, drive.AdoptOptions{Label: "I1"}); return err },
	} {
		if err := act(); !isRefused(err) || !strings.Contains(err.Error(), "only that driver acts on it") {
			t.Errorf("%s on another driver's session is refused: %v", what, err)
		}
	}
	if now, _ := on.Seen(); len(now) != len(typed) || r.watches.Alive("drive-itell-2026-10-28-"+block) {
		t.Fatalf("nothing reached the session, and no wake of itell's watches it: %q", now)
	}
	if st, err := r.d.Status(false); err != nil || len(st.Others) != 1 || !strings.Contains(st.Others[0].DrivenBy, "2026-10-27") {
		t.Fatalf("status lists it as another driver's: %+v %v", st, err)
	}

	newDriverBatch(t, r, "2026-10-28", "session-driver")
	if _, err := r.d.Adopt(block, drive.AdoptOptions{Label: "ON"}); err != nil {
		t.Fatalf("its driver brings it into its next batch, the last one no longer live: %v", err)
	}
	r.d.DriverName = "itell"
	if _, err := r.d.Adopt(block, drive.AdoptOptions{Label: "I1"}); !isRefused(err) ||
		!strings.Contains(err.Error(), "batch 2026-10-28") {
		t.Fatalf("and it is that batch's now: %v", err)
	}
}

// An open whose driver ended before Rex opened its block is settled from a
// block under its label; one another driver's batch opened under the same
// label is not it.
func TestASettledOpenTakesNoOtherDriversBlock(t *testing.T) {
	r := newRig(t, "webhook")
	work := filepath.Join(r.w.Root, "work")
	newDriverBatch(t, r, "2026-10-27", "session-driver")
	theirs, err := r.d.Open("S3", drive.Step{}, drive.OpenOptions{Dir: work})
	if err != nil {
		t.Fatal(err)
	}
	it := newDriverBatch(t, r, "itell-2026-10-28", "itell")
	_ = it.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindOpenIntent, Session: "S3", Intent: "gone", Dir: work})
	mine, err := r.d.Open("S3", drive.Step{}, drive.OpenOptions{Dir: work})
	if err != nil || mine.Block == theirs.Block {
		t.Fatalf("itell's S3 opens a block of its own: %+v %v", mine, err)
	}
	evs, _ := it.Events()
	for _, e := range evs {
		if e.Intent == "gone" && e.Kind == batch.KindOpen {
			t.Fatalf("the open settled as session-driver's block: %+v", e)
		}
	}
}

// A batch's watches are named for it with its punctuation read as dashes,
// so a name that reads as another batch's there is refused: ending one
// batch would stop the other's watches.
func TestABatchNameSharingAnothersWatchNamesIsRefused(t *testing.T) {
	r := newRig(t, "none")
	if _, err := r.d.StartBatch(drive.BatchOptions{Name: "itell-2026-10-28", Wake: "none", Driver: "itell"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.StartBatch(drive.BatchOptions{Name: "itell.2026-10-28", Wake: "none", Driver: "other"}); !isRefused(err) ||
		!strings.Contains(err.Error(), "too like batch itell-2026-10-28's") {
		t.Fatalf("a name whose watches read as another batch's is refused: %v", err)
	}
}

// A driver's new batch replaces its own last one and stops that one's
// watches; another driver's batch and watches stay as they were.
func TestANewBatchStopsOnlyItsOwnDriversWatches(t *testing.T) {
	r := newRig(t, "webhook")
	newDriverBatch(t, r, "2026-10-27", "session-driver")
	on := adopted(t, r, "ON")
	newDriverBatch(t, r, "itell-2026-10-28", "itell")
	nb := adopted(t, r, "NB")
	theirs, mine := "drive-2026-10-27-"+on.Block[len(on.Block)-6:], "drive-itell-2026-10-28-"+nb.Block[len(nb.Block)-6:]
	if !r.watches.Alive(theirs) || !r.watches.Alive(mine) {
		t.Fatal("each driver's send armed its session's wake")
	}
	r.d.Cfg.ConfigDir = filepath.Join(r.w.Root, "config")
	st, err := r.d.StartBatch(drive.BatchOptions{Name: "itell-2026-10-29", Wake: "none", Driver: "itell"})
	if err != nil || st.Prev == nil || st.Prev.Meta.Name != "itell-2026-10-28" || st.Stopped != 1 {
		t.Fatalf("itell's new batch replaces its own last one, stopping its watch: %+v %v", st, err)
	}
	if !r.watches.Alive(theirs) || r.watches.Alive(mine) {
		t.Fatal("session-driver's wake runs on; itell's last batch's stopped")
	}
	if cur, err := r.d.Store.Current("session-driver"); err != nil || cur.Meta.Name != "2026-10-27" {
		t.Fatalf("session-driver still drives its batch: %+v %v", cur, err)
	}
}

// A read changes nothing, so a session that drives no batch reads the tabs
// beside it by their blocks where named drivers drive batches: one outside
// every batch as it stands, and one a driver has with whose it is. Neither
// batch records the read, and a label, which only a batch gives meaning,
// still needs its batch named.
func TestASessionDrivingNothingReadsBlocksWhereNamedDriversDrive(t *testing.T) {
	r := newRig(t, "webhook")
	newDriverBatch(t, r, "2026-10-27", "session-driver")
	on := adopted(t, r, "ON")
	loose := r.w.Add("loose")
	done(loose, "design the tree", "Two questions for you.")
	logs := func() (n int) {
		live, err := r.d.Store.Live()
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range live {
			evs, err := b.Events()
			if err != nil {
				t.Fatal(err)
			}
			n += len(evs)
		}
		return n
	}
	before := logs()
	desk := *r.d
	desk.DriverName = ""
	desk.Caller = drive.Caller{SID: "a-session-driving-nothing", Block: "block:elsewhere"}

	rd, err := desk.Read(loose.Block[len(loose.Block)-6:], drive.ReadLast, 10)
	if err != nil || rd.DrivenBy != "" || !strings.Contains(rd.Body, "Two questions for you.") {
		t.Fatalf("a session outside every batch is read as it stands: %+v %v", rd, err)
	}
	desk = *r.d
	desk.DriverName = ""
	desk.Caller = drive.Caller{SID: "a-session-driving-nothing", Block: "block:elsewhere"}
	rd, err = desk.Read(on.Block[len(on.Block)-6:], drive.ReadLast, 10)
	if err != nil || !strings.Contains(rd.DrivenBy, "2026-10-27, driver session-driver") || rd.Next != "" {
		t.Fatalf("a driver's session is read with whose it is and nothing to run: %+v %v", rd, err)
	}
	desk.Seen()
	if after := logs(); after != before {
		t.Fatalf("no batch records a read by a session that drives none: %d events before, %d after", before, after)
	}
	desk = *r.d
	desk.DriverName = ""
	desk.Caller = drive.Caller{SID: "a-session-driving-nothing", Block: "block:elsewhere"}
	if _, err := desk.Read("ON", drive.ReadLast, 10); !isRefused(err) || !strings.Contains(err.Error(), "this Claude Code session drives no batch") {
		t.Fatalf("a label still needs its batch named: %v", err)
	}
}
