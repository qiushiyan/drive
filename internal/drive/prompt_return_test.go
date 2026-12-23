package drive_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/testkit"
)

// soon is how long after what a command waits for reached the transcript it
// may still take to return.
const soon = 500 * time.Millisecond

// A send looked at the transcript every 2 s, twice over, so it returned a
// median 1.5 s after the session's answer had landed (1,140 sends to
// 2026-12-23). It returns as the answer lands, whatever moment that is, and
// says of a turn that failed at once what it always did.
func TestASendReturnsOnceTheAnswerLands(t *testing.T) {
	resets := time.Now().Add(72 * time.Hour)
	answers := map[string]struct {
		land  func(c *testkit.Claude)
		fails string // what the send's failure says, "" when it arrived
		login bool
	}{
		"a reply":     {land: func(c *testkit.Claude) { c.Say("on it") }},
		"a tool call": {land: func(c *testkit.Claude) { c.Ask("make check") }},
		"an expired login": {fails: "Login expired", login: true, land: func(c *testkit.Claude) {
			c.Fail("authentication_failed", "Login expired · Please run /login")
		}},
		"an API error":  {fails: "overloaded", land: func(c *testkit.Claude) { c.Fail("overloaded_error", "API Error: overloaded") }},
		"a usage limit": {fails: "weekly limit", land: func(c *testkit.Claude) { c.Limit(resets) }},
	}
	for name, a := range answers {
		for _, after := range []time.Duration{0, 300 * time.Millisecond, 2100 * time.Millisecond, 4300 * time.Millisecond} {
			t.Run(name+" after "+after.String(), func(t *testing.T) {
				r := newRig(t, "none")
				c := r.w.Add("T1")
				done(c, "start", "started")
				var landed time.Time
				land := func() { a.land(c); landed = r.w.Clock.Now() }
				c.Edit(func(c *testkit.Claude) {
					c.WriteLag = 130 * time.Millisecond
					c.Reply = func(*testkit.Claude, string) {
						if after == 0 {
							land()
							return
						}
						r.w.Clock.At(r.w.Clock.Now().Add(after), land)
					}
				})
				sent, err := r.d.Send(r.joins(c, "T1"), drive.Step{Line: "go on"}, drive.SendOptions{})
				if landed.IsZero() {
					t.Fatalf("the send returned before the session answered: %+v %v", sent, err)
				}
				if late := r.w.Clock.Now().Sub(landed); late > soon {
					t.Errorf("the send returned %s after the answer landed", late)
				}
				var f *drive.Failed
				switch {
				case sent == nil || sent.Outcome != "arrived":
					t.Fatalf("the step arrived whatever became of its turn: %+v %v", sent, err)
				case a.fails == "" && err != nil:
					t.Fatalf("an answered step is no failure: %v", err)
				case a.fails != "" && (!errors.As(err, &f) || !strings.Contains(f.What, a.fails) || f.Login != a.login):
					t.Fatalf("the failure that ended the turn is the send's: %v", err)
				}
			})
		}
	}
}

// A first response can run for minutes, and a send watches only its start: it
// returns with the step arrived, and a failure that lands later is what the
// session's wait ends on.
func TestASendLeavesALateFailureToTheWait(t *testing.T) {
	r := newRig(t, "none")
	c := r.w.Add("T1")
	done(c, "start", "started")
	view := r.joins(c, "T1")
	c.Edit(func(c *testkit.Claude) {
		c.Reply = func(c *testkit.Claude, _ string) {
			r.w.Clock.At(r.w.Clock.Now().Add(20*time.Second), func() { c.Fail("overloaded_error", "API Error: overloaded") })
		}
	})
	start := r.w.Clock.Now()
	sent, err := r.d.Send(view, drive.Step{Line: "go on"}, drive.SendOptions{})
	if err != nil || sent.Outcome != "arrived" {
		t.Fatalf("a step whose turn is still thinking arrived: %+v %v", sent, err)
	}
	if took := r.w.Clock.Now().Sub(start); took > 7*time.Second {
		t.Errorf("the send watched a long first response for %s", took)
	}
	e, err := r.d.Wait("T1", time.Minute, 10*time.Minute)
	if err != nil || e.Error == nil || !strings.Contains(e.Text(), "overloaded") {
		t.Fatalf("the wait ends on the failure the send did not see: %+v %v", e, err)
	}
}

// A rejected login Rex alone reports, its row not yet written, is read at the
// wait's own pace, since nothing in the transcript says to look.
func TestASendStillAsksRexOfARejectedLogin(t *testing.T) {
	r := newRig(t, "none")
	c := r.w.Add("T1")
	done(c, "start", "started")
	c.Edit(func(c *testkit.Claude) {
		c.Reply = func(c *testkit.Claude, _ string) {
			r.w.Clock.At(r.w.Clock.Now().Add(time.Second), func() { c.Set("blocked", "auth", "Please run /login") })
		}
	})
	var f *drive.Failed
	if _, err := r.d.Send(r.joins(c, "T1"), drive.Step{Line: "go on"}, drive.SendOptions{}); !errors.As(err, &f) || !f.Login {
		t.Fatalf("a login Rex reads as rejected fails the send: %v", err)
	}
}

// A session's first prompt creates its transcript, so there is no file to
// watch until it lands; and a step queued behind a turn has no answer to wait
// for.
func TestASendReturnsOnceItsPromptLands(t *testing.T) {
	r := newRig(t, "none")
	var landed time.Time
	r.w.OnOpen = func(c *testkit.Claude) {
		c.WriteLag = 700 * time.Millisecond
		c.Reply = func(c *testkit.Claude, _ string) { c.Say("on it"); landed = r.w.Clock.Now() }
	}
	if _, err := r.d.Open("N1", drive.Step{Line: "start here"}, drive.OpenOptions{Dir: filepath.Join(r.w.Root, "work")}); err != nil {
		t.Fatal(err)
	}
	if late := r.w.Clock.Now().Sub(landed); landed.IsZero() || late > soon {
		t.Errorf("an open returned %s after its first step was answered", late)
	}

	c := r.w.Add("T1")
	done(c, "start", "started")
	r.joins(c, "T1")
	c.Busy("work")
	start := r.w.Clock.Now()
	sent, err := r.d.Send(r.view("T1"), drive.Step{Line: "and the docs"}, drive.SendOptions{Queue: true})
	if err != nil || sent.Outcome != "queued" {
		t.Fatalf("queued: %+v %v", sent, err)
	}
	if took := r.w.Clock.Now().Sub(start); took > time.Second+soon { // the second between the line and its Enter
		t.Errorf("a queued step took %s to confirm", took)
	}
}

// An interrupt is over once its row lands, and a transcript that cannot be
// read is not read again at every glance.
func TestAnInterruptReturnsOnceItLands(t *testing.T) {
	r := newRig(t, "none")
	c := r.w.Add("T1")
	done(c, "start", "started")
	r.joins(c, "T1")
	c.Busy("work")
	start := r.w.Clock.Now()
	res, err := r.d.Respond(r.view("T1"), "interrupt")
	if err != nil || res.After != drive.Interrupted {
		t.Fatalf("interrupted: %+v %v", res, err)
	}
	if took := r.w.Clock.Now().Sub(start); took > soon {
		t.Errorf("the interrupt took %s to confirm", took)
	}
}

func TestAnUnreadableTranscriptIsNotReadAtEveryGlance(t *testing.T) {
	r := newRig(t, "none")
	c := r.w.Add("T1")
	done(c, "start", "started")
	view := r.joins(c, "T1")
	c.Edit(func(c *testkit.Claude) {
		c.Reply = func(c *testkit.Claude, _ string) { _ = os.Chmod(c.Transcript(), 0) }
	})
	defer os.Chmod(c.Transcript(), 0o644)
	start := r.w.Clock.Now()
	sent, err := r.d.Send(view, drive.Step{Line: "go on"}, drive.SendOptions{})
	if err == nil || sent.Outcome != "unknown" {
		t.Fatalf("what cannot be read is unknown: %+v %v", sent, err)
	}
	if took := r.w.Clock.Now().Sub(start); took < time.Minute {
		t.Errorf("gave up after %s", took)
	}
}
