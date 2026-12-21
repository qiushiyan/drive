package drive_test

import (
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/testkit"
)

// A step replaces whatever the input box holds. Its refusals over "typed
// text nobody sent" were every one of them over something else (2026-10-28
// to 12-15): drive's own line whose Enter was lost, the tail of a terminal
// sequence, cells an earlier drawing left ("?2026l", the end of a line sent
// an hour before, which no key removes), a suggestion Claude Code drew in
// no dim (P1F under NO_COLOR, every new tab on 2.1.348), and each stalled
// its session until someone cleared it by hand.
func TestAStepReplacesWhateverTheBoxHolds(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.VimMode()
	var got string
	c.Edit(func(c *testkit.Claude) {
		c.Reply = func(c *testkit.Claude, prompt string) { got = prompt; c.Done("ok") }
	})
	const step = "Then write the changelog for the release."
	if _, err := r.d.Send(r.view("T1"), drive.Step{Line: step}, drive.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, typed := range []string{step, "?25h", "half a thought of the owner's"} {
		c.Edit(func(c *testkit.Claude) { c.Input = typed })
		says := `input box shows text nobody sent: "` + typed + `", which the next step replaces`
		rd, err := r.d.Read("T1", drive.ReadLast, 0)
		if err != nil || !strings.Contains(rd.Text(), "its "+says) {
			t.Fatalf("a read says what the box shows and what a step does: %v\n%s", err, rd.Text())
		}
		if doc, _ := json.Marshal(rd.JSON()); !strings.Contains(string(doc), `"input_text":`+strconv.Quote(typed)) {
			t.Fatalf("and its document gives the text: %s", doc)
		}
		st, err := r.d.Status(false)
		if err != nil || !strings.Contains(st.Text(r.w.Clock.Now()), "T1's "+says) {
			t.Fatalf("status says it too: %v", err)
		}
		if doc, _ := json.Marshal(st.JSON()); !strings.Contains(string(doc), `"input_text":`+strconv.Quote(typed)) {
			t.Fatalf("and its document: %s", doc)
		}
		sent, err := r.d.Send(r.view("T1"), drive.Step{Line: "Now cut the release."}, drive.SendOptions{})
		if err != nil || sent.Outcome != "arrived" || got != "Now cut the release." || sent.Showed != typed {
			t.Fatalf("%q goes, and the step arrives as written: %q %+v %v", typed, got, sent, err)
		}
		if want := `before the step was typed, its input box showed "` + typed + `"`; !strings.Contains(sent.Text(), want) {
			t.Fatalf("the send says what it replaced: %s", sent.Text())
		}
	}
	// What no key removes holds nothing the step is typed behind.
	c.Edit(func(c *testkit.Claude) { c.Smear = "?2026l" })
	if sent, err := r.d.Send(r.view("T1"), drive.Step{Line: "Then tag it."}, drive.SendOptions{}); err != nil || got != "Then tag it." {
		t.Fatalf("the step arrives over cells an earlier drawing left: %q %+v %v", got, sent, err)
	}
}

// The fake draws Claude Code's suggestion as 2.1.348 does, grey, so the
// suite runs on the drawing drive meets (review r1, F18).
func TestTheFakeDrawsASuggestionGrey(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.Edit(func(c *testkit.Claude) { c.Suggestion = `Try "refactor main.go"` })
	screen, err := r.w.Capture(c.Block, true)
	if err != nil || !strings.Contains(screen, "\x1b[38;2;107;108;102m"+`Try "refactor main.go"`) || strings.Contains(screen, "\x1b[2m") {
		t.Fatalf("a suggestion is drawn grey: %q %v", screen, err)
	}
}

// What a send found in the box is said with the failure of a step whose
// Enter Rex refused, the box emptied by then (review r1, F6).
func TestAFailedStepSaysWhatItsBoxShowed(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.Edit(func(c *testkit.Claude) { c.Input = "half a thought" })
	// Rex refuses the Enter: the key after the line is typed.
	var typedIn func()
	typedIn = func() {
		var typed bool
		c.Edit(func(c *testkit.Claude) { typed = c.Input == "go on" })
		if !typed {
			r.w.OnCapture = typedIn
			return
		}
		r.w.KeyFails = 1
	}
	r.w.OnCapture = typedIn
	_, err := r.d.Send(r.view("T1"), drive.Step{Line: "go on"}, drive.SendOptions{})
	var f *drive.Failed
	if !errors.As(err, &f) || !strings.Contains(err.Error(), `before the step was typed, its input box showed "half a thought"`) {
		t.Fatalf("the failure says what the box showed: %v", err)
	}
	for _, e := range r.events("failure") {
		if strings.Contains(e.Reason, "half a thought") {
			t.Fatalf("the record keeps no draft, which may be the owner's words: %q", e.Reason)
		}
	}
}

// A screen Rex could not give says nothing of whether it shows a box: the
// send says it could not read it, never that there is no box.
func TestAnUnreadScreenIsNotABoxGone(t *testing.T) {
	r := newRig(t, "none")
	adopted(t, r, "T1")
	v := r.view("T1")
	r.w.CaptureFails = 1
	_, err := r.d.Send(v, drive.Step{Line: "go on"}, drive.SendOptions{})
	if !isRefused(err) || !strings.Contains(err.Error(), "screen could not be read") || !strings.Contains(nextOf(err), "try it again: drive --batch b1 send T1@") {
		t.Fatalf("an unread screen is refused as unread, to try again: %v", err)
	}
	if m, err := r.d.Metrics(); err != nil || m.Refusals["screen unread"] != 1 {
		t.Fatalf("and counted as its own kind: %v %v", m.Refusals, err)
	}
}

// Claude Code's box is the ❯ row under a rule. A dialog's chosen option is
// drawn behind a ❯ too, and a step typed there would pick an option: a new
// folder's trust dialog (whose Enter on "No, exit" ends Claude Code), a
// usage limit's choices. The send finds no box, and types nothing.
func TestAStepIsNeverTypedIntoADialog(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	var typed, keys int
	c.Edit(func(c *testkit.Claude) {
		typed, keys = len(c.Typed), len(c.Keys)
		c.Screen = " Accessing workspace:\r\n\r\n /work\r\n\r\n \x1b[0m\x1b[38;2;177;185;249m❯\x1b[1CNo,\x1b[1Cexit\x1b[0m\r\n   Yes, I trust this folder\r\n\r\n enter to confirm · esc to cancel"
	})
	_, err := r.d.Send(r.view("T1"), drive.Step{Line: "Write the spec."}, drive.SendOptions{})
	if !isRefused(err) || !strings.Contains(err.Error(), "shows no input box") {
		t.Fatalf("a dialog is no box to type into: %v", err)
	}
	if m, err := r.d.Metrics(); err != nil || m.Refusals["no input box on screen"] != 1 {
		t.Fatalf("a screen with no box is a refusal of its own kind: %v %v", m.Refusals, err)
	}
	c.Edit(func(c *testkit.Claude) {
		if len(c.Typed) != typed || len(c.Keys) != keys {
			t.Fatalf("nothing reached it: %q %v", c.Typed[typed:], c.Keys[keys:])
		}
	})
}

// On 2026-11-15 three steps reached one session as "iGo with option C: …":
// its box was in INSERT mode with nothing on the status line saying so, and
// the i typed to leave NORMAL mode went in as text. The i is taken back
// before the step is typed.
func TestAStepNeverArrivesBehindTheITypedToLeaveNormalMode(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	c.VimMode()
	c.Edit(func(c *testkit.Claude) { c.HideMode = true })
	var got string
	c.Edit(func(c *testkit.Claude) {
		c.Reply = func(c *testkit.Claude, prompt string) { got = prompt; c.Done("ok") }
	})
	sent, err := r.d.Send(r.view("T1"), drive.Step{Line: "Go with option C."}, drive.SendOptions{})
	if err != nil || sent.Outcome != "arrived" || got != "Go with option C." {
		t.Fatalf("the step arrives as written: %q %+v %v", got, sent, err)
	}
}

// On 2026-12-01 and 12-02 three strategic-review openings arrived as
// "i/strategic-review …": a freshly opened vim-mode box showed a dimmed
// suggestion with no INSERT status line, typing i replaced the suggestion
// instead of appending to it, and the take-back check compared against the
// suggestion's text. Both INSERT (with mode hidden) and NORMAL deliver the
// step whole.
func TestAStepNeverArrivesBehindTheITypedOverASuggestion(t *testing.T) {
	for _, normal := range []bool{false, true} {
		name := "insert_hidden"
		if normal {
			name = "normal"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "none")
			c := adopted(t, r, "T1")
			c.VimMode()
			var got string
			c.Edit(func(c *testkit.Claude) {
				c.HideMode = !normal
				c.Normal = normal
				c.Suggestion = `Try "refactor main.go"`
				c.Reply = func(c *testkit.Claude, prompt string) { got = prompt; c.Done("ok") }
			})
			sent, err := r.d.Send(r.view("T1"), drive.Step{Line: "/strategic-review 12941"}, drive.SendOptions{})
			if err != nil || sent.Outcome != "arrived" || got != "/strategic-review 12941" {
				t.Fatalf("the step arrives as written: %q %+v %v", got, sent, err)
			}
		})
	}
}

// A session whose worktree its closeout removed stands in a directory that
// is no checkout any more, and a project's key resolved to nothing there
// (2026-11-13: "no snippet merge-when-ready for …/.worktrees/.trash/…/1").
// Its key resolves where the session was opened, and the send says so.
func TestAKeyResolvesWhereTheSessionWasOpenedOnceItsWorktreeIsGone(t *testing.T) {
	r := newRig(t, "none")
	c := adopted(t, r, "T1")
	opened := c.Cwd
	if out, err := exec.Command("git", "-C", opened, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(opened, ".tabtype.toml"), []byte("[[snippets]]\nkey = \"merge-when-ready\"\nexpand = \"Merge it once its checks pass.\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	trash := filepath.Join(r.w.Root, ".trash", "1")
	c.Edit(func(c *testkit.Claude) { c.Cwd = trash })
	sent, err := r.d.Send(r.view("T1"), drive.Step{Key: "merge-when-ready"}, drive.SendOptions{})
	if err != nil || !strings.Contains(sent.Text(), ".tabtype.toml, read for "+opened+", where it was opened, since its own directory "+trash+" is no longer a checkout") {
		t.Fatalf("the key resolves in the directory it was opened in, and says so: %v %+v", err, sent)
	}
}

// A resume of a label's own conversation that names less than drive's own
// reopen line opens as that line would: where the session last stood, on
// the model it was opened on. Written by hand on 2026-11-13, one reopen
// brought a session back on the main checkout and another brought a review
// session back off its model.
func TestAResumeOfALabelsOwnConversationOpensAsItWas(t *testing.T) {
	r := newRig(t, "none")
	var launched []string
	r.d.Term = &recordingTerm{World: r.w, run: func(cmd []string) { launched = cmd }}
	work := filepath.Join(r.w.Root, "work")
	o, err := r.d.Open("sr-search", drive.Step{}, drive.OpenOptions{Dir: work, Model: "fable", Effort: "xhigh"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.d.Close(r.view("sr-search")); err != nil {
		t.Fatal(err)
	}
	again, err := r.d.Open("sr-search", drive.Step{}, drive.OpenOptions{Dir: r.w.Root, AnyDir: true, Resume: o.Session})
	if err != nil || len(launched) != 3 || !strings.Contains(launched[2], "--model fable --effort xhigh --resume "+o.Session) {
		t.Fatalf("it resumes on its model and effort: %v %q", err, launched)
	}
	if !strings.Contains(again.Text(), "it is sr-search's own conversation, so it opened as it was: in "+work+", where it last stood, on fable, the model it was opened on, at effort xhigh") {
		t.Fatalf("and says what it took from the record: %s", again.Text())
	}
	// Another conversation under the label is opened as the command says.
	if err := r.d.Close(r.view("sr-search")); err != nil {
		t.Fatal(err)
	}
	if other, err := r.d.Open("sr-search", drive.Step{}, drive.OpenOptions{Dir: r.w.Root, AnyDir: true, Resume: "some-other-session"}); err == nil && other.AsWas != "" {
		t.Fatalf("only its own conversation opens as it was: %+v", other)
	}
}
