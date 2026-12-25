package drive_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/testkit"
)

func TestOpenAgyAndCapabilities(t *testing.T) {
	r := newRig(t, "none")
	work := filepath.Join(r.w.Root, "work")

	// --account is refused on agy/neon, with a runnable next command without --account.
	if _, err := r.d.Open("n-bad", drive.Step{Line: "hi"}, drive.OpenOptions{CLI: "neon", Dir: work, Account: "work"}); !isRefused(err) || !strings.Contains(err.Error(), "--account") || !strings.Contains(err.Error(), "open n-bad --cli neon") || strings.Contains(err.Error(), "--account work") {
		t.Fatalf("expected --account refusal with runnable next on neon, got %v", err)
	}

	// Open an agy session without a first step: PromptBeforeID allows idle ready with empty SID.
	opened, err := r.d.Open("n1", drive.Step{}, drive.OpenOptions{CLI: "neon", Dir: work})
	if err != nil {
		t.Fatalf("open agy without step: %v", err)
	}
	if opened.Harness != harness.Agy || opened.Session != "" {
		t.Fatalf("opened = %+v, want harness=agy empty session before first prompt", opened)
	}

	// First send delivers and persists the newly allocated conversation id.
	rd, err := r.d.Read("n1", drive.ReadLast, 1)
	if err != nil {
		t.Fatalf("read idle agy: %v", err)
	}
	if rd.State != drive.Idle || rd.Harness != harness.Agy {
		t.Fatalf("idle agy reading = %+v", rd)
	}
	if _, err := r.d.Send(rd.View.String(), drive.Step{Line: "audit this"}, drive.SendOptions{}); err != nil {
		t.Fatalf("send to agy: %v", err)
	}
	rd, err = r.d.Read("n1", drive.ReadLast, 1)
	if err != nil || rd.SID == "" || rd.State != drive.Done || rd.Body != "ok" {
		t.Fatalf("after first send: err=%v rd=%+v", err, rd)
	}

	// Compact status output shows view@hash header and agy badge.
	st, err := r.d.Status(false)
	if err != nil {
		t.Fatal(err)
	}
	text := st.Text(r.w.Clock.Now())
	if !strings.Contains(text, rd.View.String()+"  [") || !strings.Contains(text, " · agy · ") {
		t.Fatalf("compact status missing view/agy badge:\n%s", text)
	}

	// Done agy session with --queue refuses with a send-without-queue next (not a wait).
	if _, err := r.d.Send(rd.View.String(), drive.Step{Line: "next"}, drive.SendOptions{Queue: true}); !isRefused(err) || !strings.Contains(err.Error(), "send it without --queue") {
		t.Fatalf("expected send-without-queue refusal on done agy, got %v", err)
	}

	// Working agy session refuses normal send WITHOUT suggesting --queue, refuses --queue, and interrupts with escape x2.
	c := r.w.Session(opened.Block)
	c.Reply = func(*testkit.Claude, string) {} // stay working
	if _, err := r.d.Send(rd.View.String(), drive.Step{Line: "long task"}, drive.SendOptions{}); err != nil {
		t.Fatalf("send working agy: %v", err)
	}
	rd, _ = r.d.Read("n1", drive.ReadLast, 1)
	if _, err := r.d.Send(rd.View.String(), drive.Step{Line: "mid-turn"}, drive.SendOptions{}); !isRefused(err) || strings.Contains(err.Error(), "--queue") {
		t.Fatalf("working agy send refusal must not suggest --queue, got %v", err)
	}
	if _, err := r.d.Send(rd.View.String(), drive.Step{Line: "mid-turn"}, drive.SendOptions{Queue: true}); !isRefused(err) || !strings.Contains(err.Error(), "does not take mid-turn queued steps") {
		t.Fatalf("expected --queue refusal on agy, got %v", err)
	}
	if _, err := r.d.Respond(rd.View.String(), "interrupt"); err != nil {
		t.Fatalf("interrupt agy: %v", err)
	}
	_, keys := c.Seen()
	if !slices.Contains(keys, "escape") || slices.Contains(keys, "ctrl+c") {
		t.Fatalf("agy interrupt should use escape, not ctrl+c: keys=%v", keys)
	}
}

func TestAgyAsSessionDriverAndListenExplicitNote(t *testing.T) {
	r := newRig(t, "none")
	drv := r.w.AddAgy("driver")
	drv.Prompt("start batch")
	drv.Done("ready")

	r.d.Caller = drive.Caller{SID: drv.SID, Block: drv.Block, Config: drv.Config, Harness: harness.Agy}
	r.d.BatchName = ""
	started, err := r.d.StartBatch(drive.BatchOptions{Name: "agy-batch", Wake: "session"})
	if err != nil {
		t.Fatalf("agy driver batch new: %v", err)
	}
	if started.Batch.Meta.Wake != "session" {
		t.Fatalf("wake = %q", started.Batch.Meta.Wake)
	}

	work := filepath.Join(r.w.Root, "work")
	opened, err := r.d.Open("sr-1", drive.Step{Line: "/strategic-review 1"}, drive.OpenOptions{CLI: "neon", Dir: work})
	if err != nil {
		t.Fatalf("open neon child: %v", err)
	}
	if _, err := r.d.Notify(watchOf(r.w.Session(opened.Block)), "sr-1", time.Second); err != nil {
		t.Fatalf("notify neon child: %v", err)
	}
	brief := filepath.Join(r.w.Root, "SESSION.md")
	if err := os.WriteFile(brief, []byte("# Driving\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.d.Cfg.SessionBrief = brief
	taken, err := r.d.Listen()
	if err != nil {
		t.Fatalf("listen from agy driver: %v", err)
	}
	out := taken.Text()
	if !strings.Contains(out, "Read "+brief) {
		t.Fatalf("no hook tells an agy driver what to read again, so its listener does:\n%s", out)
	}
	if !strings.Contains(out, "sr-1 runs on agy (no claude-steps stage reading)") {
		t.Fatalf("listen output should explicitly note no claude-steps on agy:\n%s", out)
	}
}

func TestAnAgyDriverReceivesTheReminderWithoutClaudePadding(t *testing.T) {
	r := newRig(t, "none")
	drv := r.w.AddAgy("driver")
	drv.Prompt("start batch")
	drv.Done("ready")
	r.d.Caller = drive.Caller{SID: drv.SID, Block: drv.Block, Config: drv.Config, Harness: harness.Agy}
	started, err := r.d.StartBatch(drive.BatchOptions{Name: "agy-batch", Wake: "session"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.d.Ring("", "check the build"); err != nil {
		t.Fatal(err)
	}
	r.w.Clock.Sleep(3 * time.Minute)
	line, err := r.d.Doorbell(started.Batch)
	typed, _ := drv.Seen()
	if err != nil || line == "" || !slices.Contains(typed, line) {
		t.Fatalf("wanted the exact reminder %q, typed %q: %v", line, typed, err)
	}
}
