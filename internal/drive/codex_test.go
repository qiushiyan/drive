package drive_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/testkit"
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
	c.Set("done", "", "")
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
