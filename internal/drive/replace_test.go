package drive_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/testkit"
)

// whenCaptured runs act at the first screen capture at which the session
// stands as ready says, before that capture is drawn.
func whenCaptured(r *rig, c *testkit.Claude, ready func(c *testkit.Claude) bool, act func()) {
	var hook func()
	hook = func() {
		var now bool
		c.Edit(func(c *testkit.Claude) { now = ready(c) })
		if !now {
			r.w.OnCapture = hook
			return
		}
		act()
	}
	r.w.OnCapture = hook
}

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
	whenCaptured(r, c, func(c *testkit.Claude) bool { return c.Input == "" }, func() { c.AskQuietly("make build") })
	_, err := r.d.Send(v, drive.Step{Line: "also run the linter"}, drive.SendOptions{Queue: true})
	var f *drive.Failed
	if !errors.As(err, &f) || !strings.Contains(f.Next, "drive --batch b1 read T1 --screen") {
		t.Fatalf("the step stops, saying what it did and where to look: %v", err)
	}
	if approved(c) {
		t.Fatal("the prompt was answered")
	}
	if typed, _ := c.Seen(); contains(typed, "also run the linter") {
		t.Fatalf("nothing is typed into the prompt: %q", typed)
	}
}

// A prompt that comes up after the line is typed and before Enter would be
// answered by the Enter, and a screen that cannot be read then may show one
// (review r1, F1; r2, F23).
func TestAPromptThatComesUpBeforeEnterIsNeverAnswered(t *testing.T) {
	for name, unread := range map[string]bool{"drawn": false, "unread": true} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "none")
			c := adopted(t, r, "T1")
			c.Busy("build it")
			v := r.view("T1")
			whenCaptured(r, c, func(c *testkit.Claude) bool { return c.Input == "also run the linter" }, func() {
				c.AskQuietly("make build")
				if unread {
					r.w.CaptureFails = 1
				}
			})
			_, err := r.d.Send(v, drive.Step{Line: "also run the linter"}, drive.SendOptions{Queue: true})
			var f *drive.Failed
			if !errors.As(err, &f) || !strings.Contains(f.What, "Enter was not pressed") {
				t.Fatalf("the line is not entered into the prompt: %v", err)
			}
			if approved(c) {
				t.Fatal("the prompt was answered")
			}
		})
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

// A step replaces a draft on every harness, and in a queued step too, a
// draft of many lines and one with blank lines or a line of rules among them
// included: a press that empties a blank line or a rule changes what the box
// draws, whatever its harness's reading of the text leaves out (review r1,
// F12; r2, F19).
func TestEveryStepReplacesTheDraft(t *testing.T) {
	long := "secret"
	for i := range 10 {
		long += fmt.Sprintf("\nline %d", i+2)
	}
	claude := func(r *rig) (*testkit.Claude, drive.SendOptions) { return adopted(t, r, "T1"), drive.SendOptions{} }
	codex := func(r *rig) (*testkit.Claude, drive.SendOptions) {
		c := r.w.AddCodex("tab")
		c.Prompt("review the plan")
		c.Done("Two findings.")
		r.joins(c, "T1")
		return c, drive.SendOptions{}
	}
	agy := func(r *rig) (*testkit.Claude, drive.SendOptions) {
		c := r.w.AddAgy("tab")
		c.Prompt("audit this")
		c.Done("ok")
		r.joins(c, "T1")
		return c, drive.SendOptions{}
	}
	for _, tc := range []struct {
		name  string
		add   func(r *rig) (*testkit.Claude, drive.SendOptions)
		draft string
	}{
		{"queued", func(r *rig) (*testkit.Claude, drive.SendOptions) {
			c := adopted(t, r, "T1")
			c.Busy("build it")
			return c, drive.SendOptions{Queue: true}
		}, "secret"},
		{"claude, eleven lines", claude, long},
		{"claude, a line of rules", claude, "secret\n────\nmore"},
		{"codex", codex, "secret"},
		{"codex, a blank line", codex, "secret\n\nline3"},
		{"agy", agy, "secret"},
		{"agy, three lines", agy, "secret\nline2\nline3"},
		{"codex, a line of rules", codex, "secret\n────\nmore"},
		{"agy, a line of rules", agy, "secret\n────\nmore"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, "none")
			c, opt := tc.add(r)
			c.Edit(func(c *testkit.Claude) { c.Input = tc.draft })
			sent, err := r.d.Send(r.view("T1"), drive.Step{Line: "fix the build"}, opt)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(tc.name, "agy") && sent.Showed != tc.draft {
				t.Fatalf("an agy draft is read whole (review r3, F39): %q", sent.Showed)
			}
			raw, _ := os.ReadFile(c.Transcript())
			if tr := string(raw); !strings.Contains(tr, "fix the build") || strings.Contains(tr, "secret") {
				t.Fatalf("the step arrives without the draft:\n%s", tr)
			}
		})
	}
}

// The i that puts a hidden-INSERT box in INSERT mode is drawn a moment after
// it is typed: the box read at once still shows the suggestion, and the step
// went in behind the i (review r2, F20).
func TestAStepWaitsForTheIToBeDrawn(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.VimMode()
	var got string
	c.Edit(func(c *testkit.Claude) {
		c.HideMode, c.Suggestion, c.RedrawLag = true, `Try "refactor main.go"`, 100*time.Millisecond
		c.Reply = func(c *testkit.Claude, prompt string) { got = prompt; c.Done("ok") }
	})
	if _, err := r.d.Send(r.view("T1"), drive.Step{Line: "review"}, drive.SendOptions{}); err != nil || got != "review" {
		t.Fatalf("the step arrives as written: %q %v", got, err)
	}
}

// A screen that cannot be read says nothing of the box's mode: in NORMAL
// mode a step's letters are commands, so nothing is typed (review r2, F21).
func TestAnUnreadScreenTypesNothing(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.VimMode()
	c.Edit(func(c *testkit.Claude) { c.Normal, c.Input = true, "private" })
	v := r.view("T1")
	captures := 0
	whenCaptured(r, c, func(*testkit.Claude) bool { captures++; return captures == 2 }, func() { r.w.CaptureFails = 1 })
	_, keys := c.Seen()
	if _, err := r.d.Send(v, drive.Step{Line: "review"}, drive.SendOptions{}); !isRefused(err) {
		t.Fatalf("a step whose box cannot be read is refused: %v", err)
	}
	c.Edit(func(c *testkit.Claude) {
		if c.Input != "private" || !c.Normal || len(c.Keys) != len(keys) {
			t.Fatalf("nothing reached it: %q normal %t %v", c.Input, c.Normal, c.Keys[len(keys):])
		}
	})
}

// A session drive opens is watched as one it typed into, but no key reached
// it until one did: a first step stopped before its first key says the
// session opened, and nothing of keys (review r2, F22).
func TestAFirstStepStoppedBeforeAnyKeySaysSo(t *testing.T) {
	r := newRig(t, "none")
	r.w.OnOpen = func(c *testkit.Claude) { c.Input = "draft" }
	r.w.KeyFails = 1
	_, err := r.d.Open("J1", drive.Step{Line: "judge the release"}, drive.OpenOptions{Dir: filepath.Join(r.w.Root, "work")})
	var f *drive.Failed
	if !errors.As(err, &f) || !strings.Contains(f.What, "J1 opened, and its first step was not sent") || !strings.Contains(f.What, "no key reached it") ||
		!strings.HasPrefix(f.Next, "send the step again: drive --batch b1 send J1@") {
		t.Fatalf("a failure: the session opened, no key reached it, and its step goes again (review r3, F32): %v", err)
	}
	if refused := r.events(batch.KindRefused); len(refused) != 0 {
		t.Fatalf("the open happened, so nothing is a refusal: %+v", refused)
	}
}

// An open's first step replaces a draft its box holds (review r2, F28).
func TestAFirstStepReplacesADraft(t *testing.T) {
	r := newRig(t, "none")
	var c *testkit.Claude
	r.w.OnOpen = func(o *testkit.Claude) { c, o.Input = o, "secret" }
	if _, err := r.d.Open("J1", drive.Step{Line: "judge the release"}, drive.OpenOptions{Dir: filepath.Join(r.w.Root, "work")}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(c.Transcript())
	if tr := string(raw); !strings.Contains(tr, "judge the release") || strings.Contains(tr, "secret") {
		t.Fatalf("the first step arrives without the draft:\n%s", tr)
	}
}

// What a send found in the box is printed once: a result with an outcome
// prints it, and its failure does not again (review r2, F24).
func TestWhatTheBoxShowedIsSaidOnce(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.Edit(func(c *testkit.Claude) { c.Input, c.DropHead = "half a thought", 3 })
	sent, err := r.d.Send(r.view("T1"), drive.Step{Line: "update the changelog"}, drive.SendOptions{})
	if err == nil || sent == nil || sent.Outcome == "" {
		t.Fatalf("a garbled step the session finished is a failure with an outcome: %+v %v", sent, err)
	}
	if n := strings.Count(sent.Text()+err.Error(), "half a thought"); n != 1 {
		t.Fatalf("the draft is said once, not %d times:\n%s%v", n, sent.Text(), err)
	}
}

// Before the first key reaches the session its step's intent is on record,
// and a step that stops after one leaves one failure, which settles it and
// takes no hold, and the session's wake armed (review r2, F27).
func TestAStepThatStopsIsSettledOnRecord(t *testing.T) {
	r := newRig(t, "webhook")
	hook(t, r)
	c := adopted(t, r, "T1")
	c.VimMode()
	c.Edit(func(c *testkit.Claude) { c.HideMode, c.Input = true, "draft" })
	woken(r, c) // the wake its first step armed has done its work
	intents := len(r.events(batch.KindSendIntent))
	first := ""
	r.d.Term = &keyedTerm{World: r.w, key: func() {
		if first == "" {
			first = fmt.Sprint(len(r.events(batch.KindSendIntent)) > intents)
		}
	}}
	failures := len(r.events(batch.KindFailure))
	r.w.KeyFails = 1 // the i goes in; the press that empties the box fails
	_, err := r.d.Send(r.view("T1"), drive.Step{Line: "release"}, drive.SendOptions{Hold: "release"})
	var f *drive.Failed
	if !errors.As(err, &f) || first != "true" {
		t.Fatalf("its first key reached it with its intent on record (review r3, F34: %q), and the stop is a failure: %v", first, err)
	}
	if got := len(r.events(batch.KindFailure)) - failures; got != 1 || len(r.events(batch.KindRefused)) != 0 {
		t.Fatalf("one failure on record, no refusal: %d", got)
	}
	evs, _ := r.b.Events()
	if holds := batch.Holds(evs); len(holds) != 0 {
		t.Fatalf("the stopped step holds nothing: %+v", holds)
	}
	if !r.watches.Alive(watchOf(c)) {
		t.Fatal("its wake is armed, as a key reached it")
	}
}

// keyedTerm calls key before every key or line it sends a session.
type keyedTerm struct {
	*testkit.World
	key func()
}

func (k *keyedTerm) Type(block, text string) error {
	k.key()
	return k.World.Type(block, text)
}

func (k *keyedTerm) Key(block string, keys ...string) error {
	k.key()
	return k.World.Key(block, keys...)
}

// A step garbled in typing is taken back and typed again over whatever the
// interrupt left in the box (review r2, F28).
func TestAStepTypedAgainReplacesWhatTheInterruptLeft(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	var got []string
	c.Edit(func(c *testkit.Claude) {
		c.DropHead = 3
		c.Reply = func(c *testkit.Claude, prompt string) {
			got = append(got, prompt)
			if len(got) == 1 {
				c.Edit(func(c *testkit.Claude) { c.Input = "left over" }) // it works on, and the box holds a line
				return
			}
			c.Done("ok")
		}
	})
	sent, err := r.d.Send(r.view("T1"), drive.Step{Line: "update the changelog"}, drive.SendOptions{})
	if err != nil || sent.Outcome != "recovered" || len(got) != 2 || strings.Contains(got[1], "left over") {
		t.Fatalf("the step is typed again, alone: %q %+v %v", got, sent, err)
	}
}

// Rex failing to type the line after the box was emptied is a failure that
// says so, and the draft a send's line left in the box never reaches the
// record (review r2, F29).
func TestATypingFailureAfterTheBoxEmptiedIsAFailure(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.Edit(func(c *testkit.Claude) { c.Input = "half a thought" })
	whenCaptured(r, c, func(c *testkit.Claude) bool { return c.Input == "" }, func() { r.w.TypeFails = 1 })
	_, err := r.d.Send(r.view("T1"), drive.Step{Line: "go on"}, drive.SendOptions{})
	var f *drive.Failed
	if !errors.As(err, &f) || !strings.Contains(f.What, "Rex did not type the line into T1") ||
		!strings.Contains(err.Error(), `before the step was typed, its input box showed "half a thought"`) {
		t.Fatalf("a failure saying what happened and what the box showed (review r3, F38): %v", err)
	}
	c.Edit(func(c *testkit.Claude) { c.LoseEnter = true })
	if _, err := r.d.Send(r.view("T1"), drive.Step{Line: "go on"}, drive.SendOptions{}); err == nil {
		t.Fatal("a lost Enter is no arrival")
	}
	for _, e := range r.events(batch.KindFailure) {
		if strings.Contains(e.Reason, "half a thought") || strings.Contains(e.Reason, "its input box holds") {
			t.Fatalf("what a box held stays off the record: %q", e.Reason)
		}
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
	if !errors.As(err, &f) || !strings.Contains(err.Error(), `its input box holds "go on", so Enter may not have reached it`) ||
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

// A box that a prompt takes the place of points at the screen, never at the
// same send again: the prompt still waits for an answer (review r3, F33).
func TestABoxGoneSaysToLookAtTheScreen(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.Busy("build it")
	c.Edit(func(c *testkit.Claude) { c.Input = "half a thought" })
	v := r.view("T1")
	captures := 0
	whenCaptured(r, c, func(*testkit.Claude) bool { captures++; return captures == 2 }, func() { c.AskQuietly("make build") })
	_, err := r.d.Send(v, drive.Step{Line: "review"}, drive.SendOptions{Queue: true})
	if !isRefused(err) || nextOf(err) != "look at what its screen shows: drive --batch b1 read T1 --screen" {
		t.Fatalf("nothing was typed, and the screen says what waits: %v", err)
	}
}

// A screen that cannot be read at any point before the step is typed leaves
// the step undelivered or delivered whole: in NORMAL mode, never its letters
// taken as commands (review r3, F36).
func TestAnUnreadScreenBeforeTypingNeverGarblesTheStep(t *testing.T) {
	for n := 2; n <= 6; n++ {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			r := newRig(t, "none")
			c := adopted(t, r, "T1")
			c.VimMode()
			var got []string
			c.Edit(func(c *testkit.Claude) {
				c.Normal, c.Input = true, "private"
				c.Reply = func(c *testkit.Claude, prompt string) { got = append(got, prompt); c.Done("ok") }
			})
			v := r.view("T1")
			captures := 0
			whenCaptured(r, c, func(*testkit.Claude) bool { captures++; return captures == n }, func() { r.w.CaptureFails = 1 })
			_, err := r.d.Send(v, drive.Step{Line: "review"}, drive.SendOptions{})
			if len(got) > 1 || len(got) == 1 && got[0] != "review" || err == nil && len(got) != 1 {
				t.Fatalf("capture %d failing: the step went whole or not at all: %q %v", n, got, err)
			}
		})
	}
}

// A box still changing after the most presses drive gives it stops the step
// before anything is typed, its wake armed and its intent settled, and the
// draft it held kept off the record (review r3, F31, F37).
func TestADraftTooLongToEmptyStopsTheStep(t *testing.T) {
	r := newRig(t, "webhook")
	hook(t, r)
	c := adopted(t, r, "T1")
	long := "private"
	for i := range 59 {
		long += fmt.Sprintf("\nline %d", i+2)
	}
	c.Edit(func(c *testkit.Claude) { c.Input = long })
	woken(r, c)
	var got []string
	c.Edit(func(c *testkit.Claude) {
		c.Reply = func(c *testkit.Claude, prompt string) { got = append(got, prompt); c.Done("ok") }
	})
	_, err := r.d.Send(r.view("T1"), drive.Step{Line: "review"}, drive.SendOptions{})
	var f *drive.Failed
	if !errors.As(err, &f) || !strings.Contains(f.What, "still held text, so nothing was typed") || len(got) != 0 {
		t.Fatalf("the step stops before typing: %q %v", got, err)
	}
	if !strings.Contains(err.Error(), `it holds "… line 4`) {
		t.Fatalf("the driver hears what it held: %v", err)
	}
	for _, e := range r.events(batch.KindFailure) {
		if strings.Contains(e.Reason, "line 4") || strings.Contains(e.Reason, "line 54") {
			t.Fatalf("the record keeps no draft: %q", e.Reason)
		}
	}
	evs, _ := r.b.Events()
	if pending := batch.Unresolved(evs, "T1"); len(pending) != 0 {
		t.Fatalf("its intent is settled: %+v", pending)
	}
	if !r.watches.Alive(watchOf(c)) {
		t.Fatal("its wake is armed, as keys reached it")
	}
}
