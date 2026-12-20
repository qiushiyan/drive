package drive_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/testkit"
	"github.com/qiushiyan/drive/internal/turn"
)

// A Codex session opens through cx, reads idle with no id until its first
// prompt writes its rollout, and then reads as any session does; what Codex
// does not take (an account, a queued step) is refused with a next that runs.
func TestOpenCodexAndCapabilities(t *testing.T) {
	r := newRig(t, "none")
	work := filepath.Join(r.w.Root, "work")

	if _, err := r.d.Open("c-bad", drive.Step{Line: "hi"}, drive.OpenOptions{CLI: "codex", Dir: work, Account: "work"}); !isRefused(err) || !strings.Contains(err.Error(), "--account") || !strings.Contains(err.Error(), "open c-bad --cli codex") || strings.Contains(err.Error(), "--account work") {
		t.Fatalf("expected --account refusal with a runnable next on codex, got %v", err)
	}

	opened, err := r.d.Open("c1", drive.Step{}, drive.OpenOptions{CLI: "cx", Dir: work, Model: "gpt-6.3-astra", Effort: "high"})
	if err != nil {
		t.Fatalf("open codex without a step: %v", err)
	}
	if opened.Harness != harness.Codex || opened.Session != "" {
		t.Fatalf("opened = %+v, want harness=codex and no session before its first prompt", opened)
	}
	c := r.w.Session(opened.Block)
	if c.Model != "gpt-6.3-astra" || c.Effort != "high" {
		t.Fatalf("launched on model %q effort %q", c.Model, c.Effort)
	}
	if !strings.Contains(opened.Text(), "opened c1 in block "+opened.Block[len(opened.Block)-6:]+" on codex") {
		t.Fatalf("open text: %s", opened.Text())
	}

	rd, err := r.d.Read("c1", drive.ReadLast, 1)
	if err != nil || rd.State != drive.Idle || rd.Harness != harness.Codex {
		t.Fatalf("idle codex: err=%v reading=%+v", err, rd)
	}
	if rd.Input != "suggestion" {
		t.Fatalf("codex's dim placeholder reads as %q, want a suggestion", rd.Input)
	}
	if _, err := r.d.Send(rd.View.String(), drive.Step{Line: "audit this"}, drive.SendOptions{}); err != nil {
		t.Fatalf("first send to codex: %v", err)
	}
	rd, err = r.d.Read("c1", drive.ReadLast, 1)
	if err != nil || rd.SID == "" || rd.State != drive.Done || rd.Body != "ok" {
		t.Fatalf("after the first send: err=%v reading=%+v", err, rd)
	}
	if !strings.Contains(rd.Text(), "c1 is done on codex (session "+rd.SID+")") {
		t.Fatalf("read text: %s", rd.Text())
	}
	// The id found at the first prompt is on record, for a resume to name.
	if evs := r.events("open"); evs[len(evs)-1].SID != rd.SID || evs[len(evs)-1].Harness != harness.Codex {
		t.Fatalf("the newest open event = %+v, want sid %s on codex", evs[len(evs)-1], rd.SID)
	}

	st, err := r.d.Status(false)
	if err != nil {
		t.Fatal(err)
	}
	if text := st.Text(r.w.Clock.Now()); !strings.Contains(text, " · codex · ") {
		t.Fatalf("status does not name codex:\n%s", text)
	}

	if _, err := r.d.Send(rd.View.String(), drive.Step{Line: "next"}, drive.SendOptions{Queue: true}); !isRefused(err) || !strings.Contains(err.Error(), "send it without --queue") {
		t.Fatalf("expected a send-without-queue refusal on a done codex, got %v", err)
	}
}

// Codex's composer runs vim mode: a first Esc leaves INSERT, so an
// interrupt takes two from there, and leaves the composer in NORMAL, where
// letters are commands; the next step goes in behind an i.
func TestCodexInterruptAndVimMode(t *testing.T) {
	r := newRig(t, "none")
	opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
	if err != nil {
		t.Fatal(err)
	}
	c := r.w.Session(opened.Block)
	c.Reply = func(*testkit.Claude, string) {} // stays working
	if _, err := r.d.Send(r.view("c1"), drive.Step{Line: "long task"}, drive.SendOptions{}); err != nil {
		t.Fatalf("send: %v", err)
	}
	v := r.view("c1")
	if _, err := r.d.Send(v, drive.Step{Line: "mid-turn"}, drive.SendOptions{}); !isRefused(err) || strings.Contains(err.Error(), "--queue") {
		t.Fatalf("a send to a working codex must be refused without suggesting --queue, got %v", err)
	}
	if _, err := r.d.Respond(v, "interrupt"); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	_, keys := c.Seen()
	if got := keys[len(keys)-2:]; !slices.Equal(got, []string{"escape", "escape"}) || slices.Contains(keys, "ctrl+c") {
		t.Fatalf("an interrupt from INSERT presses escape twice, never ctrl+c: keys=%v", keys)
	}
	rd, err := r.d.Read("c1", drive.ReadLast, 1)
	if err != nil || rd.State != drive.Interrupted {
		t.Fatalf("after the interrupt: err=%v reading=%+v", err, rd)
	}

	c.Reply = nil
	if _, err := r.d.Send(rd.View.String(), drive.Step{Line: "go on"}, drive.SendOptions{}); err != nil {
		t.Fatalf("send after the interrupt: %v", err)
	}
	typed, _ := c.Seen()
	if got := typed[len(typed)-2:]; !slices.Equal(got, []string{"i", "go on"}) {
		t.Fatalf("a step into NORMAL mode goes in behind an i: typed=%v", typed)
	}
	if rd, _ := r.d.Read("c1", drive.ReadLast, 1); rd.State != drive.Done || rd.Body != "ok" {
		t.Fatalf("after the step: %+v", rd)
	}

	// From NORMAL, one Esc interrupts.
	c.Reply = func(*testkit.Claude, string) {}
	if _, err := r.d.Send(r.view("c1"), drive.Step{Line: "long again"}, drive.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	c.Edit(func(c *testkit.Claude) { c.Normal = true })
	_, before := c.Seen()
	if _, err := r.d.Respond(r.view("c1"), "interrupt"); err != nil {
		t.Fatalf("interrupt from NORMAL: %v", err)
	}
	if _, keys := c.Seen(); !slices.Equal(keys[len(before):], []string{"escape"}) {
		t.Fatalf("an interrupt from NORMAL presses escape once: %v", keys[len(before):])
	}
}

// A slash names only Codex's own commands, and a skill starts by a
// $-mention: a line that opens with a skill the session has is typed so, and
// The driver can see the answer and send the next step even when the
// daemon restarts or the context fills before Codex records the prompt.
func TestCodexContinuesTheSamePrompt(t *testing.T) {
	for _, scenario := range []string{"restart", "compact before prompt"} {
		t.Run(scenario, func(t *testing.T) {
			r, _ := sessionRig(t)
			opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
			if err != nil {
				t.Fatal(err)
			}
			c := r.w.Session(opened.Block)
			c.CompactBeforePrompt = scenario == "compact before prompt"
			c.Reply = func(*testkit.Claude, string) {}
			if _, err := r.d.Send(r.view("c1"), drive.Step{Line: "build"}, drive.SendOptions{}); err != nil {
				t.Fatal(err)
			}
			if scenario == "restart" {
				c.RecoverCodex()
			}
			f, err := turn.ReadFile(c.Transcript())
			if err != nil || len(f.Prompts) != 2 || f.Answered() || f.Newest().Text != "build" {
				t.Fatalf("pending build: err=%v prompts=%+v answered=%v", err, f.Prompts, f.Answered())
			}
			c.Done("build complete")
			leftWake(t, r, c, "c1")
			if wake := listened(t, r); !strings.Contains(wake, "build complete") {
				t.Fatalf("completion missing from wake: %s", wake)
			}
			rd, err := r.d.Read("c1", drive.ReadLast, 1)
			if err != nil || rd.State != drive.Done || rd.Body != "build complete" {
				t.Fatalf("after completion: err=%v read=%+v", err, rd)
			}
			if _, err := r.d.Send(rd.View.String(), drive.Step{Line: "verify"}, drive.SendOptions{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Codex's /compact stays a command, which reads as its own turn.
func TestCodexSkillsAndCompact(t *testing.T) {
	r := newRig(t, "none")
	opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
	if err != nil {
		t.Fatal(err)
	}
	c := r.w.Session(opened.Block)
	c.Skill("strategic-review", false)
	sent, err := r.d.Send(r.view("c1"), drive.Step{Line: "/strategic-review 9531"}, drive.SendOptions{})
	if err != nil || sent.Typed != "$strategic-review 9531" || sent.Outcome != "arrived" {
		t.Fatalf("skill line: err=%v sent=%+v", err, sent)
	}
	sent, err = r.d.Send(r.view("c1"), drive.Step{Line: "/compact"}, drive.SendOptions{})
	if err != nil || sent.Typed != "/compact" || sent.Outcome != "arrived" {
		t.Fatalf("/compact: err=%v sent=%+v", err, sent)
	}
	rd, err := r.d.Read("c1", drive.ReadLast, 1)
	if err != nil || rd.State != drive.Done || !strings.Contains(rd.Body, "Context compacted") {
		t.Fatalf("after /compact: err=%v reading=%+v", err, rd)
	}
}

// A Codex TUI its owner started joins by adopt, and reads as it stands.
func TestAdoptCodex(t *testing.T) {
	r := newRig(t, "none")
	c := r.w.AddCodex("owner-tab")
	c.Prompt("review the plan")
	c.Done("Two findings.")
	if _, err := r.d.Adopt(c.Block[len(c.Block)-6:], drive.AdoptOptions{Label: "review"}); err != nil {
		t.Fatalf("adopt codex: %v", err)
	}
	rd, err := r.d.Read("review", drive.ReadLast, 1)
	if err != nil || rd.State != drive.Done || rd.Body != "Two findings." || rd.SID != c.SID || rd.Harness != harness.Codex {
		t.Fatalf("adopted codex reads: err=%v %+v", err, rd)
	}
	if evs := r.events("adopt"); len(evs) != 1 || evs[0].Harness != harness.Codex {
		t.Fatalf("adopt events = %+v", evs)
	}
}

// A block outside the batch whose program drive cannot read never ran a
// session that could end: a wait on it is refused, not ended as gone.
func TestWaitOnABlockRunningNoSessionIsRefused(t *testing.T) {
	r := newRig(t, "none")
	c := r.w.Add("editor")
	c.Edit(func(c *testkit.Claude) { c.Running, c.Front = false, "nvim" })
	done := make(chan error, 1)
	go func() {
		_, err := r.d.Wait(c.Block, time.Second, time.Minute)
		done <- err
	}()
	select {
	case err := <-done:
		if !isRefused(err) || !strings.Contains(err.Error(), "runs no Claude Code, Antigravity CLI or Codex session") {
			t.Fatalf("wait on a block running no session: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("wait did not return")
	}
}

// A Codex session names its conversation only once its first prompt lands;
// the batch records it once, whoever sent that prompt (review r1, F6).
func TestACodexConversationIsBoundOnce(t *testing.T) {
	r := newRig(t, "none")
	work := filepath.Join(r.w.Root, "work")
	sid := func(label string) []string {
		var sids []string
		for _, e := range r.events("open") {
			if e.Session == label && e.SID != "" {
				sids = append(sids, e.SID)
			}
		}
		return sids
	}
	opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: work})
	if err != nil {
		t.Fatal(err)
	}
	if got := sid("c1"); len(got) != 1 || got[0] != opened.Session || opened.Session == "" {
		t.Fatalf("drive's first prompt bound %v, opened %q", got, opened.Session)
	}

	// Opened with no step, the owner types its first prompt: the next action
	// on it puts its conversation on record.
	opened, err = r.d.Open("c2", drive.Step{}, drive.OpenOptions{CLI: "codex", Dir: work})
	if err != nil {
		t.Fatal(err)
	}
	c := r.w.Session(opened.Block)
	c.Prompt("the owner's words")
	c.Done("ok")
	if got := sid("c2"); len(got) != 0 {
		t.Fatalf("bound before any action: %v", got)
	}
	if _, err := r.d.Send(r.view("c2"), drive.Step{Line: "go on"}, drive.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := sid("c2"); len(got) != 1 || got[0] != c.SID {
		t.Fatalf("after the owner's prompt and a send: bound %v, want %s once", got, c.SID)
	}
}

// Two Codex TUIs started together in one directory cannot be told apart by
// when their threads were created: drive refuses to read or adopt one as
// either's, and its screen stays readable (review r1, F1, F3).
func TestACodexThreadThatCannotBeToldIsNeverGuessed(t *testing.T) {
	r := newRig(t, "none")
	c := r.w.AddCodex("owner-tab")
	c.Prompt("review the plan")
	c.Done("Two findings.")
	c.Edit(func(c *testkit.Claude) { c.Untellable = true })
	short := c.Block[len(c.Block)-6:]
	if _, err := r.d.Adopt(short, drive.AdoptOptions{Label: "review"}); !isRefused(err) || !strings.Contains(err.Error(), "cannot be told") || !strings.Contains(err.Error(), "read "+short+" --screen") {
		t.Fatalf("adopting an untellable codex: %v", err)
	}
	if _, err := r.d.Read(short, drive.ReadLast, 1); !isRefused(err) || !strings.Contains(err.Error(), "cannot be told") {
		t.Fatalf("reading an untellable codex: %v", err)
	}
	rd, err := r.d.Read(short, drive.ReadScreen, 1)
	if err != nil || !strings.Contains(rd.Body, "›") || rd.State != drive.Unread {
		t.Fatalf("its screen: err=%v %+v", err, rd)
	}

	// Once bound, the batch's record says which it is, whatever timing says.
	c.Edit(func(c *testkit.Claude) { c.Untellable = false })
	if _, err := r.d.Adopt(short, drive.AdoptOptions{Label: "review"}); err != nil {
		t.Fatal(err)
	}
	c.Edit(func(c *testkit.Claude) { c.Untellable = true })
	if rd, err := r.d.Read("review", drive.ReadLast, 1); err != nil || rd.Body != "Two findings." {
		t.Fatalf("a bound codex reads by its record: err=%v %+v", err, rd)
	}
}

// A Codex TUI that has taken no prompt has no conversation, so there is
// nothing to adopt yet, and drive says so rather than that nothing runs.
func TestAnUnpromptedCodexIsNotAdopted(t *testing.T) {
	r := newRig(t, "none")
	c := r.w.AddCodex("owner-tab")
	if _, err := r.d.Adopt(c.Block[len(c.Block)-6:], drive.AdoptOptions{Label: "fresh"}); !isRefused(err) || !strings.Contains(err.Error(), "has taken no prompt yet") {
		t.Fatalf("adopting an unprompted codex: %v", err)
	}
}

// A CLI that comes up on a dialog takes no first step typed into it: Enter
// would answer the dialog (review r1, F8).
func TestAFirstStepWaitsForAnInputBox(t *testing.T) {
	r := newRig(t, "none")
	r.w.OnOpen = func(c *testkit.Claude) {
		c.Screen = "Do you trust the files in this folder?\r\n› 1. Yes, continue\r\n  2. No, quit"
	}
	opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
	var failed *drive.Failed
	if !errors.As(err, &failed) || !strings.Contains(err.Error(), "first step was not sent") || !strings.Contains(err.Error(), "no input box") || opened == nil {
		t.Fatalf("a first step into a dialog: opened=%+v err=%v", opened, err)
	}
	if typed, _ := r.w.Session(opened.Block).Seen(); len(typed) != 0 {
		t.Fatalf("typed into the dialog: %v", typed)
	}
}

// An interrupted Codex command runs on in Codex's daemon as a background
// terminal, which only its screen counts: the step's hold stands and the
// session is not closed while it runs (review r1, F5).
func TestACodexCommandThatOutlivesItsTurnKeepsItsHold(t *testing.T) {
	r := newRig(t, "none")
	work := filepath.Join(r.w.Root, "work")
	opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: work})
	if err != nil {
		t.Fatal(err)
	}
	c := r.w.Session(opened.Block)
	c.Reply = func(c *testkit.Claude, _ string) { c.Edit(func(c *testkit.Claude) { c.Terminals = 1 }) } // the release runs
	if _, err := r.d.Send(r.view("c1"), drive.Step{Line: "release it"}, drive.SendOptions{Hold: "release"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Respond(r.view("c1"), "interrupt"); err != nil {
		t.Fatal(err)
	}
	rd, err := r.d.Read("c1", drive.ReadLast, 1)
	if err != nil || rd.State != drive.Interrupted || len(rd.Jobs) != 1 {
		t.Fatalf("after the interrupt: err=%v %+v", err, rd)
	}
	if err := r.d.Close(rd.View.String()); !isRefused(err) || !strings.Contains(err.Error(), "background") {
		t.Fatalf("closing while its command runs: %v", err)
	}
	other, err := r.d.Open("c2", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: work})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Send(r.view("c2"), drive.Step{Line: "release too"}, drive.SendOptions{Hold: "release"}); !isRefused(err) || !strings.Contains(err.Error(), "held by c1") {
		t.Fatalf("the hold while c1's command runs: %v", err)
	}
	_ = other
	c.Edit(func(c *testkit.Claude) { c.Terminals = 0 })
	if err := r.d.Close(r.view("c1")); err != nil {
		t.Fatalf("closing once it ended: %v", err)
	}
}

// A skill is resolved once, where the session looks for it: Codex under a
// repository's .agents/skills too, Claude Code under .claude/skills only;
// Codex's own /compact stays its command whatever skills there are; a line
// Codex cannot start as a skill, or has no command for, is said to be so
// rather than delivered; and a file is asked to be read, as Codex attaches
// no @-mention (review r1, F9, F10, F18).
func TestCodexStepsAreTypedAsCodexTakesThem(t *testing.T) {
	r := newRig(t, "none")
	repo := filepath.Join(r.w.Root, "work")
	nested := filepath.Join(repo, "app", "src")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	skillAt := func(dir, name string) {
		path := filepath.Join(dir, name, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("---\nname: "+name+"\n---\nbody\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	skillAt(filepath.Join(repo, ".agents", "skills"), "strategic-review")
	skillAt(filepath.Join(repo, ".agents", "skills"), "compact")
	skillAt(filepath.Join(r.d.Cfg.Home, ".claude", "skills"), "only-drive-sees")

	if _, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: nested}); err != nil {
		t.Fatal(err)
	}
	sent, err := r.d.Send(r.view("c1"), drive.Step{Line: "/strategic-review 9531"}, drive.SendOptions{})
	if err != nil || sent.Typed != "$strategic-review 9531" {
		t.Fatalf("an .agents skill from a nested directory: err=%v sent=%+v", err, sent)
	}
	if intents := r.events("send-intent"); intents[len(intents)-1].Text != "$strategic-review 9531" {
		t.Fatalf("the intent records %q, not what was typed", intents[len(intents)-1].Text)
	}
	if sent, err := r.d.Send(r.view("c1"), drive.Step{Line: "/compact"}, drive.SendOptions{}); err != nil || sent.Typed != "/compact" {
		t.Fatalf("/compact beside a compact skill: err=%v sent=%+v", err, sent)
	}
	body := filepath.Join(r.w.Root, "step.md")
	if err := os.WriteFile(body, []byte("Do two things.\n\n1. One.\n2. Two.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if sent, err := r.d.Send(r.view("c1"), drive.Step{File: body}, drive.SendOptions{}); err != nil || !strings.HasPrefix(sent.Typed, "Read ") || !strings.HasSuffix(sent.Typed, " and do what it asks.") {
		t.Fatalf("a file step to codex: err=%v sent=%+v", err, sent)
	}
	if _, err := r.d.Send(r.view("c1"), drive.Step{Line: "/only-drive-sees now"}, drive.SendOptions{}); err == nil || !strings.Contains(err.Error(), "Codex found no skill named only-drive-sees") {
		t.Fatalf("a skill Codex does not resolve: %v", err)
	}
	if _, err := r.d.Send(r.view("c1"), drive.Step{Line: "go on"}, drive.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Send(r.view("c1"), drive.Step{Line: "/nosuch thing"}, drive.SendOptions{}); err == nil || !strings.Contains(err.Error(), "Codex has no command /nosuch") ||
		!strings.Contains(nextOf(err), "the next step replaces the line, sent on the view drive --batch b1 read c1 gives") {
		t.Fatalf("a command Codex lacks, which the next step replaces: %v", err)
	}

	// Claude Code looks under .claude/skills only: the same .agents skill is
	// none of a Claude session's.
	c := r.w.Add("claude")
	c.Edit(func(c *testkit.Claude) { c.Cwd = nested })
	done(c, "onboard", "ready")
	file := filepath.Join(r.w.Root, "review.md")
	if err := os.WriteFile(file, []byte("/strategic-review 9531\n\nThe rest.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sent, err = r.d.Send(r.joins(c, "cl"), drive.Step{File: file}, drive.SendOptions{})
	if err != nil || strings.HasPrefix(sent.Typed, "/strategic-review") || !strings.Contains(sent.AsFile, "a skill this session does not have") {
		t.Fatalf("a Claude session's file naming an .agents-only skill: err=%v sent=%+v", err, sent)
	}
}

// An interrupt is done only once the turn stops: a Codex turn that took
// the Esc as leaving INSERT works on, and what it writes meanwhile is no
// sign it stopped. A screen that cannot be read says nothing of which keys
// stop it, so none are pressed (review r1, F11).
func TestACodexInterruptCountsOnlyAStoppedTurn(t *testing.T) {
	r := newRig(t, "none")
	opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
	if err != nil {
		t.Fatal(err)
	}
	c := r.w.Session(opened.Block)
	c.Reply = func(*testkit.Claude, string) {}
	if _, err := r.d.Send(r.view("c1"), drive.Step{Line: "long task"}, drive.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	v := r.view("c1")
	_, before := c.Seen()
	r.w.CaptureFails = 100
	if _, err := r.d.Respond(v, "interrupt"); err == nil || !strings.Contains(err.Error(), "could not be read") {
		t.Fatalf("an interrupt with no screen to read: %v", err)
	}
	r.w.CaptureFails = 0
	if _, keys := c.Seen(); len(keys) != len(before) {
		t.Fatalf("pressed %v with its mode unread", keys[len(before):])
	}

	// Its footer reads NORMAL while the box is in INSERT: one Esc only
	// leaves INSERT, and the turn writes on.
	c.Edit(func(c *testkit.Claude) { c.FooterSays = "NORMAL" })
	r.w.Clock.At(r.w.Clock.Now().Add(time.Second), func() { c.Say("still counting") })
	if _, err := r.d.Respond(v, "interrupt"); err == nil || !strings.Contains(err.Error(), "still reads working") {
		t.Fatalf("an interrupt that did not stop the turn: %v", err)
	}
}

// What drive tells a driver to run about a Codex session waiting on a
// prompt, or on a rejected login, runs on Codex: its transcript names no
// pending call, and drive relaunches only Claude Code on another account
// (review r1, F12).
func TestCodexRecoveryNextsRunOnCodex(t *testing.T) {
	r := newRig(t, "none")
	opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
	if err != nil {
		t.Fatal(err)
	}
	c := r.w.Session(opened.Block)
	c.Set("blocked", "permission", "Codex asks to run a command")
	// Only Claude Code's box, read by the rule above it, reads as no box
	// under a prompt: Codex's no-box reading stays as read (review r2, F30).
	if rd, err := r.d.Read("c1", drive.ReadLast, 0); err != nil || rd.Input != turn.InputUnknown {
		t.Fatalf("a codex prompt's box reads as read: %v %q", err, rd.Input)
	}
	_, err = r.d.Send(r.view("c1"), drive.Step{Line: "go on"}, drive.SendOptions{})
	if !isRefused(err) || !strings.Contains(err.Error(), "read c1 --screen") || strings.Contains(err.Error(), "--pending") {
		t.Fatalf("a codex prompt's next: %v", err)
	}
	c.Set("blocked", "auth", "Login expired")
	_, err = r.d.Send(r.view("c1"), drive.Step{Line: "go on"}, drive.SendOptions{})
	if !isRefused(err) || !strings.Contains(err.Error(), "tell the owner, who logs c1 in again") || strings.Contains(err.Error(), "--account") {
		t.Fatalf("a codex login's next: %v", err)
	}
}

// claude-steps reads Claude Code's transcripts only: a Codex session's
// leftovers are judged by the branch its rollout names, and its progress is
// never counted unread for want of a reading claude-steps cannot give
// (review r1, F13).
func TestACodexSessionIsJudgedWithoutClaudeSteps(t *testing.T) {
	r := newRig(t, "webhook")
	w := &cleanupWorld{prs: prs{}, merged: map[string]bool{"done-x": true}, stepsErr: errors.New("claude-steps: no session found")}
	r.d.Progress = w
	opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
	if err != nil {
		t.Fatal(err)
	}
	r.w.Session(opened.Block).Write(map[string]any{"type": "session_meta", "payload": map[string]any{"git": map[string]any{"branch": "done-x"}}})
	if err := r.d.Close(r.view("c1")); err != nil {
		t.Fatal(err)
	}
	m, err := r.d.Metrics()
	if err != nil || m.Unread != 0 || len(m.Merged) != 1 || m.Merged[0].Branch != "done-x" {
		t.Fatalf("metrics judge its work by its branch (review r2, R7): err=%v unread=%d merged=%+v", err, m.Unread, m.Merged)
	}
	if _, err := r.d.Cleanup(""); err != nil {
		t.Fatal(err)
	}
	if len(w.removed) != 1 || w.removed[0] != "done-x" {
		t.Fatalf("removed %q, want its merged branch", w.removed)
	}
}

// A Codex session's life end to end: woken through a driver's listener,
// closed, read as it ended, and brought back on its own conversation
// without naming its CLI again (review r1, F17).
func TestACodexSessionsLife(t *testing.T) {
	r := newRig(t, "none")
	drv := r.w.Add("driver")
	done(drv, "drive", "ready")
	r.d.Caller = drive.Caller{SID: drv.SID, Block: drv.Block, Config: drv.Config}
	r.d.BatchName = ""
	if _, err := r.d.StartBatch(drive.BatchOptions{Name: "codex-batch", Wake: "session"}); err != nil {
		t.Fatal(err)
	}
	opened, err := r.d.Open("c1", drive.Step{Line: "review it"}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
	if err != nil {
		t.Fatal(err)
	}
	c := r.w.Session(opened.Block)
	if _, err := r.d.Notify(watchOf(c), "c1", time.Second); err != nil {
		t.Fatal(err)
	}
	taken, err := r.d.Listen()
	if err != nil {
		t.Fatal(err)
	}
	if out := taken.Text(); !strings.Contains(out, "c1 runs on codex (no claude-steps stage reading)") || !strings.Contains(out, "ok") {
		t.Fatalf("the wake:\n%s", out)
	}
	if err := r.d.Close(r.view("c1")); err != nil {
		t.Fatal(err)
	}
	rd, err := r.d.Read("c1", drive.ReadLast, 1)
	if err != nil || rd.Body != "ok" || rd.SID != opened.Session {
		t.Fatalf("read once closed: err=%v %+v", err, rd)
	}
	back, err := r.d.Open("c1", drive.Step{}, drive.OpenOptions{Resume: opened.Session, Dir: filepath.Join(r.w.Root, "work")})
	if err != nil || back.Harness != harness.Codex || back.Session != opened.Session || !strings.Contains(back.AsWas, "on codex") {
		t.Fatalf("resumed: err=%v %+v", err, back)
	}
	if rd, err := r.d.Read("c1", drive.ReadLast, 1); err != nil || rd.Body != "ok" {
		t.Fatalf("read once resumed: err=%v %+v", err, rd)
	}
}

// A Codex that never starts is named as the CLI asked for.
func TestACodexThatNeverStartsIsNamed(t *testing.T) {
	r := newRig(t, "none")
	r.w.NoStart = map[string]bool{"c1": true}
	_, err := r.d.Open("c1", drive.Step{}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
	if err == nil || !strings.Contains(err.Error(), "Codex (cx) did not start in block") {
		t.Fatalf("%v", err)
	}
}

// A session outside the batch that a wait has read and that then goes is
// gone, as before; only one never read is refused (review r1, F21).
func TestAWaitOnASessionThatGoesEndsGone(t *testing.T) {
	r := newRig(t, "none")
	c := r.w.Add("outside")
	c.Busy("work")
	r.w.Clock.At(r.w.Clock.Now().Add(3*time.Second), func() { _ = r.w.Close(c.Block) })
	e, err := r.d.Wait(c.Block, time.Second, time.Minute)
	if err != nil || e.State != drive.Gone {
		t.Fatalf("wait: err=%v ending=%+v", err, e)
	}
}

// A Codex step that reaches nothing in its rollout says which Codex wrote
// the rollout and what was read last there, beside the Codex drive reads:
// a Codex update that writes what drive does not read looks just so. An
// adopted Codex is named by its CLI, as it runs on no account drive names.
func TestACodexSendThatReachesNothingNamesTheCodexThatWroteIt(t *testing.T) {
	r := newRig(t, "none")
	opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
	if err != nil {
		t.Fatal(err)
	}
	r.w.Session(opened.Block).Edit(func(c *testkit.Claude) { c.LoseEnter = true })
	_, err = r.d.Send(r.view("c1"), drive.Step{Line: "go on"}, drive.SendOptions{})
	if err == nil || !strings.Contains(err.Error(), "written by Codex 0.177.4, and the last row read there was event_msg/task_complete") || !strings.Contains(err.Error(), "drive reads Codex as "+harness.CodexRead) {
		t.Fatalf("%v", err)
	}

	c := r.w.AddCodex("owner-tab")
	c.Prompt("review the plan")
	c.Done("Two findings.")
	adopted, err := r.d.Adopt(c.Block[len(c.Block)-6:], drive.AdoptOptions{Label: "review"})
	if err != nil || !strings.Contains(adopted.Text(), "on codex") || strings.Contains(adopted.Text(), "account -") {
		t.Fatalf("adopted: err=%v\n%s", err, adopted.Text())
	}
}

// A first prompt binds the thread it opened: one whose first prompt came
// before drive typed it is another session's that was sent the same line,
// even when this TUI's own prompt never arrived (review r2, R1).
func TestACodexFirstPromptBindsOnlyTheThreadItOpened(t *testing.T) {
	r := newRig(t, "none")
	work := filepath.Join(r.w.Root, "work")
	a, err := r.d.Open("a", drive.Step{}, drive.OpenOptions{CLI: "codex", Dir: work})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Open("b", drive.Step{Line: "onboard"}, drive.OpenOptions{CLI: "codex", Dir: work}); err != nil {
		t.Fatal(err)
	}
	r.w.Clock.Sleep(10 * time.Second)
	r.w.Session(a.Block).Edit(func(c *testkit.Claude) { c.LoseEnter = true })
	if _, err := r.d.Send(r.view("a"), drive.Step{Line: "onboard"}, drive.SendOptions{}); err == nil {
		t.Fatal("a send whose Enter was lost was taken as delivered")
	}
	for _, e := range r.events("open") {
		if e.Session == "a" && e.SID != "" {
			t.Fatalf("a was bound to %s, b's thread", e.SID)
		}
	}
}

// A TUI Rex reads idle soon after it started may have taken a prompt that
// an interrupt cut short: its thread is still looked for (review r2, R2).
func TestACodexInterruptedInItsFirstSecondsIsAdopted(t *testing.T) {
	r := newRig(t, "none")
	c := r.w.AddCodex("owner-tab")
	c.Busy("look around")
	if err := r.w.Key(c.Block, "escape", "escape"); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.w.Status(c.Block); st == nil || st.State != "idle" {
		t.Fatalf("the interrupt left it %+v", st)
	}
	if _, err := r.d.Adopt(c.Block[len(c.Block)-6:], drive.AdoptOptions{Label: "early"}); err != nil {
		t.Fatalf("adopting a codex interrupted in its first seconds: %v", err)
	}
}

// Only Codex's screen counts the commands it runs on, so a screen that
// cannot be read, or that shows no box to find the count by, is no count
// of none: the session is not closed on it (review r2, R3).
func TestACodexJobCountUnreadKeepsTheSessionOpen(t *testing.T) {
	r := newRig(t, "none")
	opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
	if err != nil {
		t.Fatal(err)
	}
	c := r.w.Session(opened.Block)
	view := r.view("c1")
	c.Edit(func(c *testkit.Claude) { c.Terminals = 1 })
	r.w.CaptureFails = 100
	if err := r.d.Close(view); err == nil || !c.Running {
		t.Fatalf("closed on an unread screen: err=%v running=%v", err, c.Running)
	}
	r.w.CaptureFails = 0
	c.Edit(func(c *testkit.Claude) { c.Screen = "Select a model\r\n› 1. gpt-6.3-astra\r\n  2. gpt-6.2-sol" })
	if err := r.d.Close(view); !isRefused(err) || !strings.Contains(err.Error(), "no box to count the commands it runs on by") || !c.Running {
		t.Fatalf("closed with no box on screen: err=%v running=%v", err, c.Running)
	}
}

// A wait reads the binding an action records while it waits, so a session
// that becomes untellable by timing afterwards, a neighbour starting beside
// it, is still read as its own; one that cannot be told at all is no
// session gone, and the wait says so (review r2, R4).
func TestAWaitOnACodexReadsTheBindingRecordedMeanwhile(t *testing.T) {
	r := newRig(t, "none")
	opened, err := r.d.Open("c1", drive.Step{}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
	if err != nil {
		t.Fatal(err)
	}
	c := r.w.Session(opened.Block)
	c.Busy("the owner's words")
	start := r.w.Clock.Now()
	r.w.Clock.At(start.Add(3*time.Second), func() {
		if err := r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindOpen, Session: "c1", Block: c.Block, SID: c.SID, Harness: "codex"}); err != nil {
			t.Error(err)
		}
	})
	r.w.Clock.At(start.Add(6*time.Second), func() { c.Edit(func(c *testkit.Claude) { c.Untellable = true }) })
	r.w.Clock.At(start.Add(20*time.Second), func() { c.Done("ok") })
	e, err := r.d.Wait("c1", time.Second, time.Minute)
	if err != nil || e == nil || e.State != drive.Done {
		t.Fatalf("wait: err=%v ending=%+v", err, e)
	}

	other, err := r.d.Open("c2", drive.Step{}, drive.OpenOptions{CLI: "codex", Dir: filepath.Join(r.w.Root, "work")})
	if err != nil {
		t.Fatal(err)
	}
	o := r.w.Session(other.Block)
	o.Busy("the owner's words")
	o.Edit(func(c *testkit.Claude) { c.Untellable = true })
	if e, err := r.d.Wait("c2", time.Second, time.Minute); !isRefused(err) || !strings.Contains(err.Error(), "cannot be told") {
		t.Fatalf("a wait on a member that cannot be told: err=%v ending=%+v", err, e)
	}
}

// A conversation already running is found by its own id wherever timing
// cannot tell which thread a TUI shows: a second process is never started
// on it (review r2, R5).
func TestACodexConversationRunningUntoldIsNotResumedTwice(t *testing.T) {
	r := newRig(t, "none")
	work := filepath.Join(r.w.Root, "work")
	opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: work})
	if err != nil {
		t.Fatal(err)
	}
	r.w.Session(opened.Block).Edit(func(c *testkit.Claude) { c.Untellable = true })
	if _, err := r.d.Open("c9", drive.Step{}, drive.OpenOptions{Resume: opened.Session, Dir: work}); !isRefused(err) || !strings.Contains(err.Error(), "already runs") {
		t.Fatalf("resuming a conversation that runs: %v", err)
	}
}

// An agy turn cut short in a tool step leaves no answer by design, and an
// interrupt is what ended it: a step goes to it as to any stopped session
// (review r2, R6).
func TestAnInterruptedAgyTakesAStep(t *testing.T) {
	r := newRig(t, "none")
	a := r.w.AddAgy("tab")
	a.Prompt("run the tool")
	a.Set("idle", "", "")
	view := r.joins(a, "ag")
	if rd, err := r.d.Read("ag", drive.ReadLast, 1); err != nil || rd.State != drive.Interrupted {
		t.Fatalf("read: err=%v %+v", err, rd)
	}
	if _, err := r.d.Send(view, drive.Step{Line: "go on"}, drive.SendOptions{}); err != nil {
		t.Fatalf("a step to an interrupted agy: %v", err)
	}
}

// A long Codex skill line keeps its $-mention typed, the rest in the file,
// as Codex starts a skill only from that; a $-mention typed as Codex takes
// it is checked as resolved like a translated one (review r2, R8).
func TestALongCodexSkillLineKeepsItsMention(t *testing.T) {
	r := newRig(t, "none")
	repo := filepath.Join(r.w.Root, "work")
	path := filepath.Join(repo, ".agents", "skills", "strategic-review", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nname: strategic-review\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ghost := filepath.Join(r.d.Cfg.Home, ".claude", "skills", "only-drive-sees", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(ghost), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ghost, []byte("---\nname: only-drive-sees\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: repo}); err != nil {
		t.Fatal(err)
	}
	long := "/strategic-review 9531 " + strings.Repeat("and weigh this too ", 30)
	sent, err := r.d.Send(r.view("c1"), drive.Step{Line: long}, drive.SendOptions{})
	if err != nil || !strings.HasPrefix(sent.Typed, "$strategic-review ") || !strings.Contains(sent.Typed, "Read ") {
		t.Fatalf("a long skill line: err=%v typed=%q", err, sent.Typed)
	}
	if _, err := r.d.Send(r.view("c1"), drive.Step{Line: "$only-drive-sees now"}, drive.SendOptions{}); err == nil || !strings.Contains(err.Error(), "Codex found no skill named only-drive-sees") {
		t.Fatalf("a typed $-mention Codex does not resolve: %v", err)
	}
}

// The screen of a Codex whose conversation cannot be told is read outside
// any batch too, where nothing records a zone (review r2, R9).
func TestAnUntoldCodexScreenIsReadWithoutABatch(t *testing.T) {
	r := newRig(t, "none")
	r.d.Store = batch.Store{Dir: filepath.Join(r.w.Root, "no-batches")}
	c := r.w.AddCodex("owner-tab")
	c.Prompt("review the plan")
	c.Done("Two findings.")
	c.Edit(func(c *testkit.Claude) { c.Untellable = true })
	rd, err := r.d.Read(c.Block[len(c.Block)-6:], drive.ReadScreen, 1)
	if err != nil || rd.State != drive.Unread || !strings.Contains(rd.Text(), "›") {
		t.Fatalf("its screen without a batch: err=%v %+v", err, rd)
	}
}

// Cleanup takes no merged branch from under a session standing in it: a
// Codex tab whose conversation cannot be told names no branch of its own,
// so the one checked out where it runs is taken as its (review r2, R5).
func TestCleanupSparesTheBranchAnUntoldCodexStandsIn(t *testing.T) {
	r := newRig(t, "webhook")
	w := &cleanupWorld{prs: prs{}, merged: map[string]bool{"done-x": true}, stepsErr: errors.New("claude-steps: no session found")}
	r.d.Progress = w
	work := filepath.Join(r.w.Root, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "done-x"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", work}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	opened, err := r.d.Open("c1", drive.Step{Line: "start"}, drive.OpenOptions{CLI: "codex", Dir: work})
	if err != nil {
		t.Fatal(err)
	}
	r.w.Session(opened.Block).Write(map[string]any{"type": "session_meta", "payload": map[string]any{"git": map[string]any{"branch": "done-x"}}})
	if err := r.d.Close(r.view("c1")); err != nil {
		t.Fatal(err)
	}
	owner := r.w.AddCodex("owner-tab")
	owner.Edit(func(c *testkit.Claude) { c.Cwd = work })
	owner.Prompt("keep going")
	owner.Edit(func(c *testkit.Claude) { c.Untellable = true })
	if _, err := r.d.Cleanup(""); err != nil {
		t.Fatal(err)
	}
	if len(w.removed) != 0 {
		t.Fatalf("removed %q from under a session standing in it", w.removed)
	}
}
