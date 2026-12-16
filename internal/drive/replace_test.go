package drive_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/testkit"
)

// approved says whether a session's permission prompt was answered: Enter
// on it approves the call, whatever was typed.
func approved(c *testkit.Claude) (yes bool) {
	c.Edit(func(c *testkit.Claude) { yes = c.Activity != "waiting" })
	return yes
}

// A prompt can come up while a queued step clears a working session's box:
// the box is gone then, and what was about to be typed and entered would
// answer the prompt. The step stops where the box went, saying what it did
// (review r1, F1).
func TestAPromptThatComesUpWhileTheBoxIsClearedIsNeverAnswered(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.Busy("build it")
	c.Edit(func(c *testkit.Claude) { c.Input = "half a thought" })
	v := r.view("T1")
	// The prompt comes up once the draft is gone.
	var ask func()
	ask = func() {
		var cleared bool
		c.Edit(func(c *testkit.Claude) { cleared = c.Input == "" })
		if !cleared {
			r.w.OnCapture = ask
			return
		}
		c.AskQuietly("make build")
	}
	r.w.OnCapture = ask
	_, err := r.d.Send(v, drive.Step{Line: "also run the linter"}, drive.SendOptions{Queue: true})
	var f *drive.Failed
	if !errors.As(err, &f) || !strings.Contains(f.Next, "drive --batch b1 read T1 --screen") {
		t.Fatalf("the step stops, saying what it did and where to look: %v", err)
	}
	if approved(c) {
		t.Fatal("the prompt was answered")
	}
}

// A prompt that comes up after the line is typed and before Enter would be
// answered by the Enter (review r1, F1).
func TestAPromptThatComesUpBeforeEnterIsNeverAnswered(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.Busy("build it")
	gate := make(chan struct{})
	c.Edit(func(c *testkit.Claude) { c.TypeGate = gate })
	v := r.view("T1")
	sent := make(chan error, 1)
	go func() {
		_, err := r.d.Send(v, drive.Step{Line: "also run the linter"}, drive.SendOptions{Queue: true})
		sent <- err
	}()
	admitted(r, "T1", "also run the linter")
	c.AskQuietly("make build")
	close(gate)
	err := <-sent
	var f *drive.Failed
	if !errors.As(err, &f) || !strings.Contains(f.What, "Enter was not pressed") {
		t.Fatalf("the line is not entered into the prompt: %v", err)
	}
	if approved(c) {
		t.Fatal("the prompt was answered")
	}
}

// Claude Code draws a draft's further lines on rows of their own, and a line
// whose start typing lost comes back as a line break where it was, leaving
// the box's first row empty. The step replaces the whole draft (review r1,
// F2).
func TestAStepReplacesADraftOfSeveralLines(t *testing.T) {
	for name, draft := range map[string]string{
		"its first line empty": "\nview the patch",
		"two lines":            "line one\nline two",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "none")
			c := adopted(t, r, "T1")
			var got string
			c.Edit(func(c *testkit.Claude) {
				c.Input = draft
				c.Reply = func(c *testkit.Claude, prompt string) { got = prompt; c.Done("ok") }
			})
			sent, err := r.d.Send(r.view("T1"), drive.Step{Line: "review the patch"}, drive.SendOptions{})
			if err != nil || got != "review the patch" || sent.Showed != draft {
				t.Fatalf("the draft goes whole, and the send says what it was: %q %+v %v", got, sent, err)
			}
		})
	}
}

// The check that takes back an i typed into a box already in INSERT mode
// compares the box before and after; cells an earlier drawing left on the
// line made them differ, and the step arrived as "i/review" (review r1, F3).
// A step's box is emptied after the i, which takes it with the rest.
func TestAStepArrivesWholeOverWhatAnEarlierDrawingLeft(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.VimMode()
	var got string
	c.Edit(func(c *testkit.Claude) {
		c.HideMode, c.Smear = true, "?2026l"
		c.Reply = func(c *testkit.Claude, prompt string) { got = prompt; c.Done("ok") }
	})
	if _, err := r.d.Send(r.view("T1"), drive.Step{Line: "/review 12"}, drive.SendOptions{}); err != nil || got != "/review 12" {
		t.Fatalf("the step arrives as written: %q %v", got, err)
	}
}

// Once a key has reached the session, a step that stops is a failure that
// says what happened, never a refusal that says nothing did: the i typed to
// leave NORMAL mode was in the box when the next key failed (review r1, F5).
func TestAStepThatStopsAfterAKeyIsAFailure(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.VimMode()
	c.Edit(func(c *testkit.Claude) { c.HideMode, c.Input = true, "draft" })
	r.w.KeyFails = 1
	_, err := r.d.Send(r.view("T1"), drive.Step{Line: "go on"}, drive.SendOptions{})
	var f *drive.Failed
	if !errors.As(err, &f) || isRefused(err) {
		t.Fatalf("a key reached it, so this is a failure: %v", err)
	}
	if refused := r.events("refused"); len(refused) != 0 {
		t.Fatalf("and no refusal is on record: %+v", refused)
	}
}

// A send refused at admission, here over a hold another session's step
// took, touches nothing, the draft in its box included (review r1, F10).
func TestARefusedStepLeavesTheDraftAsItWas(t *testing.T) {
	r := newRig(t, "none")
	a := adopted(t, r, "T5")
	b := adopted(t, r, "T3")
	a.Edit(func(c *testkit.Claude) { c.Reply = func(*testkit.Claude, string) {} }) // its turn runs on
	if _, err := r.d.Send(r.view("T5"), drive.Step{Line: "release"}, drive.SendOptions{Hold: "release"}); err != nil {
		t.Fatal(err)
	}
	var keys int
	b.Edit(func(c *testkit.Claude) { c.Input, keys = "half a thought", len(c.Keys) })
	if _, err := r.d.Send(r.view("T3"), drive.Step{Line: "release"}, drive.SendOptions{Hold: "release"}); !isRefused(err) {
		t.Fatalf("the hold refuses it: %v", err)
	}
	b.Edit(func(c *testkit.Claude) {
		if c.Input != "half a thought" || len(c.Keys) != keys {
			t.Fatalf("nothing reached it: %q %v", c.Input, c.Keys[keys:])
		}
	})
}

// A step replaces a draft on every harness, and in a queued step too
// (review r1, F12).
func TestEveryStepReplacesTheDraft(t *testing.T) {
	for name, add := range map[string]func(r *rig) (*testkit.Claude, drive.SendOptions){
		"queued": func(r *rig) (*testkit.Claude, drive.SendOptions) {
			c := adopted(t, r, "T1")
			c.Busy("build it")
			return c, drive.SendOptions{Queue: true}
		},
		"codex": func(r *rig) (*testkit.Claude, drive.SendOptions) {
			c := r.w.AddCodex("tab")
			c.Prompt("review the plan")
			c.Done("Two findings.")
			r.joins(c, "T1")
			return c, drive.SendOptions{}
		},
		"agy": func(r *rig) (*testkit.Claude, drive.SendOptions) {
			c := r.w.AddAgy("tab")
			c.Prompt("audit this")
			c.Done("ok")
			r.joins(c, "T1")
			return c, drive.SendOptions{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "none")
			c, opt := add(r)
			c.Edit(func(c *testkit.Claude) { c.Input = "half a thought" })
			if _, err := r.d.Send(r.view("T1"), drive.Step{Line: "fix the build"}, opt); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(c.Transcript())
			if tr := string(raw); !strings.Contains(tr, "fix the build") || strings.Contains(tr, "half a thought") {
				t.Fatalf("the step arrives without the draft:\n%s", tr)
			}
		})
	}
}

// A send whose line never shows says whether it still stands in the box,
// and the next run checks it arrived before sending it again (review r1,
// F7, F15).
func TestAnUnknownStepSaysWhatItsBoxHolds(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.Edit(func(c *testkit.Claude) { c.LoseEnter = true })
	_, err := r.d.Send(r.view("T1"), drive.Step{Line: "go on"}, drive.SendOptions{})
	var f *drive.Failed
	if !errors.As(err, &f) || !strings.Contains(f.What, `its input box holds "go on", so Enter may not have reached it`) ||
		!strings.HasPrefix(f.Next, "see whether it arrived (drive --batch b1 read T1 --user shows the newest prompt it received)") {
		t.Fatalf("the failure says what the box holds and to check before sending again: %v", err)
	}
}

// An older drive's clear of a session's input box, still on record, started
// no turn: it leaves no turn unwatched (review r1, F16).
func TestAnOlderDrivesClearStartedNoTurn(t *testing.T) {
	r := newRig(t, "webhook")
	hook(t, r)
	adopted(t, r, "T1")
	before, err := r.d.Metrics()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindRespond, Session: "T1", Action: "clear", Outcome: "done"}); err != nil {
		t.Fatal(err)
	}
	if after, err := r.d.Metrics(); err != nil || after.Unwatched != before.Unwatched {
		t.Fatalf("a clear on record is no unwatched turn: %d then %d (%v)", before.Unwatched, after.Unwatched, err)
	}
}
