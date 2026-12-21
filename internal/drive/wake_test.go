package drive_test

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/config"
	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/testkit"
)

// A chat driver comes back to a session only through its wake, so every
// action that types or presses into a session leaves it watched, whatever
// came of it.

func watchOf(c *testkit.Claude) string { return "drive-b1-" + c.Block[len(c.Block)-6:] }

// woken retires a session's watch as a watch does once its turn has ended.
func woken(r *rig, c *testkit.Claude) {
	r.watches.Retire(watchOf(c))
}

func TestEveryActionThatTouchesASessionLeavesItWatched(t *testing.T) {
	for _, tc := range []struct {
		name string
		act  func(r *rig, c *testkit.Claude) error
	}{
		{"an approve", func(r *rig, c *testkit.Claude) error {
			c.Busy("build")
			c.Ask("make build")
			_, err := r.d.Respond(r.view("T1"), "approve")
			return err
		}},
		{"a deny", func(r *rig, c *testkit.Claude) error {
			c.Busy("clean up")
			c.Ask("rm -rf /tmp/x")
			_, err := r.d.Respond(r.view("T1"), "deny")
			return err
		}},
		{"an interrupt", func(r *rig, c *testkit.Claude) error {
			c.Busy("a long build")
			_, err := r.d.Respond(r.view("T1"), "interrupt")
			return err
		}},
		{"a send whose Enter was lost", func(r *rig, c *testkit.Claude) error {
			c.Edit(func(c *testkit.Claude) { c.LoseEnter = true })
			_, err := r.d.Send(r.view("T1"), drive.Step{Line: "go on"}, drive.SendOptions{})
			if err == nil {
				t.Fatal("a lost Enter is not an arrival")
			}
			return nil
		}},
		{"a send whose Enter Rex refused", func(r *rig, c *testkit.Claude) error {
			r.w.KeyFails = 1 // the line is typed; the press after it fails
			_, err := r.d.Send(r.view("T1"), drive.Step{Line: "go on"}, drive.SendOptions{})
			if f := (*drive.Failed)(nil); !errors.As(err, &f) || !strings.Contains(f.Next, "send the step again on the view drive --batch b1 read T1 gives") {
				t.Fatalf("a line typed with no Enter is a failure that says the step goes again over it: %v", err)
			}
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, "webhook")
			c := adopted(t, r, "T1")
			woken(r, c)
			if err := tc.act(r, c); err != nil {
				t.Fatal(err)
			}
			if !r.watches.Alive(watchOf(c)) {
				t.Fatal("the session is left with no wake")
			}
		})
	}
	// An action that touched nothing leaves the session to its driver, and a park unwatches it.
	r := newRig(t, "webhook")
	c := adopted(t, r, "T1")
	woken(r, c)
	c.Busy("working")
	if _, err := r.d.Send(r.view("T1"), drive.Step{Line: "go on"}, drive.SendOptions{}); !isRefused(err) {
		t.Fatalf("refused: %v", err)
	}
	if r.watches.Alive(watchOf(c)) {
		t.Fatal("a refusal arms nothing")
	}
	if err := r.d.Park(r.view("T1"), "waits on the owner", r.later()); err != nil {
		t.Fatal(err)
	}
	if r.watches.Alive(watchOf(c)) {
		t.Fatal("a parked session wakes no one")
	}
	// A session drive opened is watched like one it typed into, its first step to come.
	o, err := r.d.Open("J1", drive.Step{}, drive.OpenOptions{Dir: filepath.Join(r.w.Root, "work")})
	if err != nil || !r.watches.Alive("drive-b1-"+o.Block[len(o.Block)-6:]) {
		t.Fatalf("an open with no step is watched: %+v %v", o, err)
	}
}

// The watchdog is one command: it arms what has no wake and needs one, and
// reminds a driver of a wake nothing was done about once per view.
func TestDueArmsWhatHasNoWake(t *testing.T) {
	r := newRig(t, "webhook")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer srv.Close()
	r.d.Cfg.Webhook = config.Webhook{URL: srv.URL}
	a, b, p := adopted(t, r, "A"), adopted(t, r, "B"), adopted(t, r, "P")
	// A's watch died; B was woken and nothing was done; P is parked on the owner.
	r.watches.Stop(watchOf(a))
	woken(r, b)
	view := r.view("B")
	_ = r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindWake, Session: "B", HTTP: 204, View: view})
	if err := r.d.Park(r.view("P"), "waits on the owner", r.later()); err != nil {
		t.Fatal(err)
	}
	r.w.Clock.Sleep(11 * time.Minute)
	armed, _, err := r.d.Due()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, x := range armed {
		got[x.Label] = true
	}
	if !got["A"] || !got["B"] || got["P"] || len(armed) != 2 {
		t.Fatalf("armed the dead watch and the unhandled wake, not the park: %+v", armed)
	}
	// The reminder is posted for the same view; nothing more is due for it.
	woken(r, b)
	r.watches.Retire(watchOf(a))
	_ = r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindWake, Session: "B", HTTP: 204, View: view})
	_ = r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindWake, Session: "A", HTTP: 204, View: r.view("A")})
	r.w.Clock.Sleep(time.Second)
	r.d.Seen() // a run read them, and acted on neither
	r.w.Clock.Sleep(11 * time.Minute)
	if armed, _, _ := r.d.Due(); len(armed) != 1 || armed[0].Label != "A" {
		t.Fatalf("a wake is re-posted once per view: %+v", armed)
	}
	// B then moves on by itself, as a usage limit's reset continues a turn:
	// that turn's end is news the driver has had no wake for.
	b.Busy("Your usage limit has reset. Continue the task.")
	if armed, _, _ := r.d.Due(); len(armed) != 1 || armed[0].Label != "B" {
		t.Fatalf("a session that moved on by itself since its wake is due: %+v", armed)
	}
	_ = p
}

// A watch that has begun posting is not one that ended without a wake.
func TestAWakeBeingPostedReadsPosting(t *testing.T) {
	r := newRig(t, "webhook")
	c := adopted(t, r, "T1")
	woken(r, c)
	r.w.Clock.Sleep(time.Second)
	_ = r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindPosting, Session: "T1", Block: c.Block})
	st, _ := r.d.Status(false)
	if !strings.HasPrefix(st.Rows[0].Watch, "posting") || st.Rows[0].Due != "" {
		t.Fatalf("a post under way is neither lost nor due: %+v", st.Rows[0])
	}
}

// A watch that dies while it posts, as a reboot or a kill ends it, records no
// result. Its post reads as under way for as long as a post's retries can
// take, and from then on as a watch that ended without a wake, which the
// watchdog arms again: before, it read "posting" for good and nothing was due.
func TestAPostThatNeverReturnsIsDue(t *testing.T) {
	r := newRig(t, "webhook")
	c := adopted(t, r, "T1")
	woken(r, c)
	r.w.Clock.Sleep(time.Second)
	_ = r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindPosting, Session: "T1", Block: c.Block})
	r.w.Clock.Sleep(11 * time.Minute)
	if st, _ := r.d.Status(false); st.Rows[0].Due != "" {
		t.Fatalf("a post's retries can take ten minutes: %+v", st.Rows[0].Wake)
	}
	r.w.Clock.Sleep(2 * time.Minute)
	st, _ := r.d.Status(false)
	if st.Rows[0].Due == "" {
		t.Fatalf("a post with no result after that ended without a wake: %+v", st.Rows[0].Wake)
	}
	if armed, _, err := r.d.Due(); err != nil || len(armed) != 1 || armed[0].Label != "T1" || !r.watches.Alive(watchOf(c)) {
		t.Fatalf("the watchdog arms it again: %+v %v", armed, err)
	}
}

// A new batch stops the old one's watches, timers included.
func TestANewBatchStopsTheOldOnesWatches(t *testing.T) {
	r := newRig(t, "webhook")
	c := adopted(t, r, "T1")
	if err := r.d.Timer(5*time.Minute, "veto"); err != nil {
		t.Fatal(err)
	}
	if n, err := r.d.StopWatches(r.b); err != nil || n != 2 {
		t.Fatalf("stopped the watch and the timer: %d %v", n, err)
	}
	if r.watches.Alive(watchOf(c)) || len(r.watches.Running) != 0 {
		t.Fatalf("nothing of the old batch still runs: %v", r.watches.Running)
	}
}

// One unreadable look at Rex is not a session gone.
func TestAMomentaryRexFailureEndsNoWait(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.Busy("build")
	r.w.StatusFails = 2
	ended := make(chan *drive.Ending, 1)
	go func() {
		e, _ := r.d.Wait("T1", time.Minute, 10*time.Minute)
		ended <- e
	}()
	time.Sleep(100 * time.Millisecond)
	c.Done("built")
	if e := <-ended; e == nil || e.State != "done" {
		t.Fatalf("the wait rode out the failure: %+v", e)
	}
}

// An after-wake command that hangs is killed, and none runs for a wake that was never posted.
func TestAfterWakeIsBounded(t *testing.T) {
	r := newRig(t, "webhook")
	code := 204
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	defer srv.Close()
	r.d.Cfg.Webhook = config.Webhook{URL: srv.URL}
	marker := filepath.Join(r.w.Root, "ran")
	r.d.Cfg.AfterWake = []string{"echo ran >> " + marker + "; sleep 30"}
	limit := drive.AfterWakeLimit
	drive.AfterWakeLimit = 200 * time.Millisecond
	defer func() { drive.AfterWakeLimit = limit }()
	c := adopted(t, r, "T1")
	e, _ := r.d.Wait("T1", time.Minute, 10*time.Minute)
	start := time.Now()
	if err := r.d.Wake("T1", e, ""); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("the hung command held the wake")
	}
	if notes := r.events(batch.KindNote); len(notes) != 1 || !strings.Contains(notes[0].Note, "killed") {
		t.Fatalf("the kill is noted: %+v", notes)
	}
	code = 500
	r.d.Sleep = func(time.Duration) {}
	_ = r.d.Wake("T1", e, "")
	if b, _ := os.ReadFile(marker); strings.Count(string(b), "ran") != 1 {
		t.Fatalf("no after-wake command runs for a wake that was never posted: %q", b)
	}
	_ = c
}

// A key Rex refused reached nothing, and arms nothing.
func TestAKeyRexRefusedArmsNoWake(t *testing.T) {
	r := newRig(t, "webhook")
	c := adopted(t, r, "T1")
	woken(r, c)
	c.Busy("build")
	c.Ask("make build")
	r.w.KeyFails = 1
	if _, err := r.d.Respond(r.view("T1"), "approve"); !isRefused(err) {
		t.Fatalf("a press Rex refused is a refusal, nothing done: %v", err)
	}
	if r.watches.Alive(watchOf(c)) {
		t.Fatal("nothing reached the session, so nothing is armed")
	}
}

// An open refused on a hold waits for it like a send, and the holder's wake
// names the open to run.
func TestARefusedOpenWaitsForItsHold(t *testing.T) {
	r := newRig(t, "webhook")
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		body = string(b)
		w.WriteHeader(204)
	}))
	defer srv.Close()
	r.d.Cfg.Webhook = config.Webhook{URL: srv.URL}
	a := adopted(t, r, "T5")
	a.Edit(func(c *testkit.Claude) { c.Reply = func(*testkit.Claude, string) {} })
	if _, err := r.d.Send(r.view("T5"), drive.Step{Line: "release"}, drive.SendOptions{Hold: "release"}); err != nil {
		t.Fatal(err)
	}
	_, err := r.d.Open("sr-1", drive.Step{Line: "/strategic-review 9531"}, drive.OpenOptions{Dir: filepath.Join(r.w.Root, "work"), Hold: "release"})
	if !isRefused(err) {
		t.Fatalf("the open waits for the hold: %v", err)
	}
	if st, _ := r.d.Status(false); len(st.Holds) != 1 || !strings.Contains(st.Holds[0], "sr-1") {
		t.Fatalf("status lists the open among the waiters: %q", st.Holds)
	}
	a.Done("released")
	woken(r, a)
	e, _ := r.d.Wait("T5", time.Minute, 10*time.Minute)
	if err := r.d.Wake("T5", e, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "drive --batch b1 open sr-1") || !strings.Contains(body, "--hold release") {
		t.Fatalf("the holder's wake names the open to run: %s", body)
	}
}

// A wake for a rejected login prints the relaunch with the step the session
// was last sent, which a driver with no memory cannot supply.
func TestALoginWakeRelaunchesWithTheLastStep(t *testing.T) {
	r := newRig(t, "none")
	_ = os.MkdirAll(filepath.Join(r.d.Cfg.Home, ".claude-accounts", "other@example.com", "sessions"), 0o755)
	c := adopted(t, r, "T4")
	c.Edit(func(c *testkit.Claude) {
		c.Reply = func(c *testkit.Claude, _ string) {
			c.Fail("authentication_failed", "Login expired · Please run /login")
		}
	})
	if _, err := r.d.Send(r.view("T4"), drive.Step{Line: "implement-spec"}, drive.SendOptions{}); err == nil {
		t.Fatal("the rejected login fails the send")
	}
	e, err := r.d.Wait("T4", time.Minute, 10*time.Minute)
	if err != nil || e.State != "blocked:auth" {
		t.Fatalf("%+v %v", e, err)
	}
	if !strings.Contains(e.Next, "--account other@example.com implement-spec") || strings.Contains(e.Next, "<the step>") {
		t.Fatalf("the relaunch carries the last step: %s", e.Next)
	}
}

// A batch that wakes a chat driver is bound to that driver's webhook, whose
// name is the driver's: it starts before the owner has written the file,
// says so, and no wake starts until it is; then its wakes go there only.
func TestABatchWakesItsOwnDriver(t *testing.T) {
	r := newRig(t, "none")
	r.d.Cfg.ConfigDir = filepath.Join(r.w.Root, "config")
	opt := drive.BatchOptions{Name: "b2", Wake: "webhook", RexSession: "dogfood"}
	if _, err := r.d.StartBatch(opt); !isRefused(err) || !strings.Contains(err.Error(), "--webhook") {
		t.Fatalf("a webhook batch names its webhook: %v", err)
	}
	opt.Webhook = "drive-test"
	st, err := r.d.StartBatch(opt)
	if err != nil || !st.RexStarted || st.NoWebhook == nil || !strings.Contains(st.Text(), filepath.Join("webhooks", "drive-test")) ||
		!strings.Contains(st.Text(), "drive --batch b2 watch --due") {
		t.Fatalf("a webhook with no URL yet starts the batch, and says where it goes and what to run then: %+v %v\n%s", st, err, st.Text())
	}
	if st.Prev != nil {
		t.Fatalf("the driver's first batch replaces no other driver's: %+v", st.Prev)
	}
	r.d.DriverName = "drive-test"
	c := r.w.Add("T1")
	done(c, "onboard", "analysis")
	var f *drive.Failed
	if _, err := r.d.Send(r.joins(c, "T1"), drive.Step{Line: "go"}, drive.SendOptions{}); !errors.As(err, &f) ||
		!strings.Contains(f.What, "wake did not start") || !strings.Contains(f.Next, filepath.Join("webhooks", "drive-test")) {
		t.Fatalf("the step goes, and its wake fails saying where the URL goes: %v", err)
	}
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got = req.Header.Get("Authorization")
		w.WriteHeader(204)
	}))
	defer srv.Close()
	_ = os.MkdirAll(filepath.Join(r.d.Cfg.ConfigDir, "webhooks"), 0o700)
	hook := filepath.Join(r.d.Cfg.ConfigDir, "webhooks", "drive-test")
	if err := os.WriteFile(hook, []byte("URL="+srv.URL+"\nAUTH=Bearer mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.d.Cfg.Webhook = config.Webhook{URL: "http://127.0.0.1:9/another-driver"}
	if armed, _, err := r.d.Due(); err != nil || len(armed) != 1 || armed[0].Label != "T1" {
		t.Fatalf("once the owner writes it, --due arms the session that went unwatched: %+v %v", armed, err)
	}
	e, _ := r.d.Wait("T1", time.Minute, 10*time.Minute)
	if err := r.d.Wake("T1", e, ""); err != nil || got != "Bearer mine" {
		t.Fatalf("the wake goes to this batch's driver: %q %v", got, err)
	}
	// Emptied later, the webhook arms nothing and says so.
	_ = os.WriteFile(hook, nil, 0o600)
	r.watches.Retire("drive-b2-" + c.Block[len(c.Block)-6:])
	_, err = r.d.Send(r.view("T1"), drive.Step{Line: "next"}, drive.SendOptions{})
	f = nil
	if !errors.As(err, &f) || !strings.Contains(f.Next, "drive --batch b2 watch T1") || r.watches.Alive("drive-b2-"+c.Block[len(c.Block)-6:]) {
		t.Fatalf("no wake is armed that cannot post: %v", err)
	}
	var rf *drive.Refused
	if err := r.d.Timer(5*time.Minute, "veto"); !errors.As(err, &rf) ||
		!strings.Contains(rf.Next, "drive --batch b2 timer 300 veto") || r.watches.Alive("drive-b2-timer-veto") {
		t.Fatalf("nor a timer: %v", err)
	}
	// A batch that wakes no one arms no timer: its driver sleeps itself.
	none := newRig(t, "none")
	if err := none.d.Timer(5*time.Minute, "veto"); !errors.As(err, &rf) || !strings.HasSuffix(rf.Next, ": sleep 300") {
		t.Fatalf("a timer that would wake no one: %v", err)
	}
}

// A post that never reached the driver is a lost wake: the turn it was for
// is still unwatched.
func TestAFailedPostLeavesTheTurnUnwatched(t *testing.T) {
	r := newRig(t, "webhook")
	adopted(t, r, "T1")
	_ = r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindWake, Session: "T1", Reason: "no webhook configured"})
	if m, _ := r.d.Metrics(); m.Unwatched != 1 {
		t.Fatalf("failed: %d", m.Unwatched)
	}
	_ = r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindWake, Session: "T1", HTTP: 204})
	if m, _ := r.d.Metrics(); m.Unwatched != 0 {
		t.Fatalf("posted: %d", m.Unwatched)
	}
}

// A note or a screen that holds bytes that are not UTF-8 still wakes the driver.
func TestAWakePostsTextThatIsNotUTF8(t *testing.T) {
	r := newRig(t, "webhook")
	l := hook(t, r)
	if err := r.d.Wake("", nil, "the caf\xe9 opens"); err != nil || l.count() != 1 || !strings.Contains(l.output(0), "the caf\uFFFD opens") {
		t.Fatalf("%v: %d posts, %+v", err, l.count(), l.posts)
	}
}

// A wake nobody acted on is posted once more after a while, for the same
// view, and both the wait and the repost say so: status and --due name when
// it comes, and the wake that comes says it is the second.
func TestAWakeNobodyActedOnSaysWhenItComesAgain(t *testing.T) {
	r := newRig(t, "webhook")
	var mu sync.Mutex
	var outputs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var p map[string]any
		_ = json.UnmarshalRead(req.Body, &p)
		mu.Lock()
		outputs = append(outputs, fmt.Sprint(p["output"]))
		mu.Unlock()
		w.WriteHeader(204)
	}))
	defer srv.Close()
	r.d.Cfg.Webhook = config.Webhook{URL: srv.URL}
	c := adopted(t, r, "T1")
	wake := func() {
		woken(r, c)
		e, _ := r.d.Wait("T1", time.Minute, 10*time.Minute)
		if err := r.d.Wake("T1", e, ""); err != nil {
			t.Fatal(err)
		}
	}
	wake()
	r.w.Clock.Sleep(5 * time.Minute)
	st, _ := r.d.Status(false)
	armed, later, _ := r.d.Due()
	if !strings.Contains(st.Rows[0].Watch, "drive --batch b1 watch --due posts it again from") || len(armed) != 0 || len(later) != 1 || later[0].Label != "T1" {
		t.Fatalf("not due yet, and when it will be: %q %+v %+v", st.Rows[0].Watch, armed, later)
	}
	r.w.Clock.Sleep(6 * time.Minute)
	if armed, _, _ := r.d.Due(); len(armed) != 1 {
		t.Fatalf("due now: %+v", armed)
	}
	wake()
	r.w.Clock.Sleep(time.Second)
	r.d.Seen() // a run read it, and did nothing
	mu.Lock()
	defer mu.Unlock()
	if len(outputs) != 2 || strings.HasPrefix(outputs[0], "posted again") || !strings.HasPrefix(outputs[1], "posted again: nothing was done after its wake at") {
		t.Fatalf("the second wake says it is one: %q", outputs)
	}
	if st, _ := r.d.Status(false); !strings.Contains(st.Rows[0].Watch, "posted again already") {
		t.Fatalf("and nothing more comes for that view: %q", st.Rows[0].Watch)
	}
}

// --due arms one session after another: once one is armed, a later one that
// cannot be is a failure that says so, never a refusal, which would claim
// nothing was done.
func TestDueThatArmsSomeIsNoRefusal(t *testing.T) {
	r := newRig(t, "webhook")
	a, b := adopted(t, r, "A"), adopted(t, r, "B")
	r.watches.Stop(watchOf(a))
	r.watches.Stop(watchOf(b))
	r.watches.Refuse = func(name string) error {
		if name == watchOf(b) {
			return errors.New("fork: resource temporarily unavailable")
		}
		return nil
	}
	armed, _, err := r.d.Due()
	var f *drive.Failed
	if len(armed) != 1 || armed[0].Label != "A" || !errors.As(err, &f) || !strings.Contains(f.What, "armed the wakes above, then B's") {
		t.Fatalf("A armed, then B's failure says so: %+v %v", armed, err)
	}
}

// A batch that cannot start changes nothing, and the batch whose wakes a
// new one stops is the current one, whatever batch the run was pointed at.
func TestABatchStartRefusesBeforeItsFirstEffect(t *testing.T) {
	r := newRig(t, "none")
	if _, err := r.d.StartBatch(drive.BatchOptions{Name: "b1", Wake: "none", RexSession: "fresh"}); !isRefused(err) {
		t.Fatalf("a taken name is refused: %v", err)
	}
	if _, started, _ := r.w.EnsureSession("fresh"); !started {
		t.Fatal("the refused start started its Rex session")
	}
	if _, _, err := r.d.Store.New(batch.Meta{Name: "b2", Started: r.w.Clock.Now(), Wake: "none"}); err != nil {
		t.Fatal(err)
	}
	r.d.BatchName = "b1"
	st, err := r.d.StartBatch(drive.BatchOptions{Name: "b3", Wake: "none"})
	if err != nil || st.Prev == nil || st.Prev.Meta.Name != "b2" {
		t.Fatalf("b3 takes over from the current batch, b2: %+v %v", st, err)
	}
}
