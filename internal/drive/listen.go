package drive

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/progress"
	"github.com/qiushiyan/drive/internal/rex"
	"github.com/qiushiyan/drive/internal/session"
	"github.com/qiushiyan/drive/internal/turn"
)

// A session batch's driver is a Claude Code session in Rex. drive decides
// when it is told exactly as it decides for a chat driver (pace.go), and
// leaves each wake in the log (leave); the driver keeps one listener running
// in the background, which takes every wake left since the last it took,
// prints where each session stands now, and exits, so Claude Code starts the
// driver's next turn. Three facts stay apart, as for a webhook: a wake was
// left (delivered), the listener took it (taken), and a later command of the
// driver's own session ran (heard). When wakes wait and no listener runs, as
// after a Rex restart ended it or a turn that forgot to start it again, the
// watchdog types one line into the driver's own block (Doorbell).

// A new driver can listen while the old driver's listener is winding
// down. Keep the original name until a different conversation takes over.
func listenName(b *batch.Batch, reg batch.Registration) string {
	name := "drive-" + safeName(b.Meta.Name) + "-listen"
	if reg.Handoffs != 0 {
		name += fmt.Sprintf(".%d", reg.Handoffs)
	}
	return name
}

// Taken is what a listener took: each wake left since the last take, read
// as it stands now.
type Taken struct {
	Batch string
	At    time.Time
	Zone  *time.Location
	Woken []Woken // what each wake was about, in the order left, a session once
	Brief string  // the file a driver reads again once its context lost it, "" when there is none
	Ended string  // why this listener is no longer needed
	// Running says a listener already ran, so this one started nothing and
	// took nothing.
	Running bool
	Next    string
	// resumed is the sessions it found working again and kept watching,
	// showing nothing of them.
	resumed []string
}

// Woken is one thing a wake was about: a session whose turn is over, or a
// line that says it all, as a timer's note does.
type Woken struct {
	Line    string
	Ending  *Ending // nil when Line says it all; its reply is whole
	SID     string
	Harness string // "" / "claude", "agy" or "codex"
	Goal    string // what the session sets out to do, as recorded
	// Summary is what claude-steps shows of the session, beside the reply
	// that tells its own story; nil when nothing reads it here.
	Summary *progress.SummaryRead
	working *batch.Member // confirmed working when read
}

// Listen waits for wakes left for the batch's driver and takes them. Only
// the driver's own session listens, and one listener at a time.
func (d *Driver) Listen() (*Taken, error) {
	b, err := d.Batch()
	if err != nil {
		return nil, err
	}
	switch b.Meta.Wake {
	case batch.WakeSession:
	case batch.WakeWebhook:
		return nil, &Refused{Reason: fmt.Sprintf("batch %s wakes its chat driver by webhook; only a batch a Claude Code session drives has a listener", b.Meta.Name)}
	default:
		return nil, &Refused{Reason: fmt.Sprintf("batch %s wakes no one (wake: %s)", b.Meta.Name, b.Meta.Wake),
			Next: "wait for a session yourself, in the background: " + d.run("wait", "LABEL")}
	}
	reg, claimed, err := d.claimListener(b)
	if err != nil {
		return nil, err
	}
	if !claimed {
		// Nothing to do, and no failure: a driver starts one at the end of
		// every turn, and a turn its owner began finds the last still running.
		return &Taken{Batch: b.Meta.Name, At: d.now(), Zone: b.Zone(), Running: true}, nil
	}
	defer d.Watches.Retire(listenName(b, reg))
	stillDriving := func(evs []batch.Event) bool {
		now, ok := batch.Driving(evs)
		return ok && now.SID == reg.SID && now.Handoffs == reg.Handoffs
	}
	for {
		if ended := d.endedWhy(b); ended != "" {
			return &Taken{Batch: b.Meta.Name, At: d.now(), Zone: b.Zone(), Ended: ended}, nil
		}
		evs, err := b.Events()
		if err != nil {
			return nil, err
		}
		if !stillDriving(evs) {
			return &Taken{Batch: b.Meta.Name, At: d.now(), Zone: b.Zone(),
				Ended: fmt.Sprintf("another session took over batch %s. This listener stopped. You no longer drive this batch, so do not restart the listener here", b.Meta.Name)}, nil
		}
		if left := batch.Untaken(evs); len(left) > 0 {
			// Every session is read before the take goes on record, so a
			// listener killed while it reads has taken nothing: a timer's wake
			// is never posted again. A wake left meanwhile is read too.
			t := d.taken(b, evs, left, reg)
			took := false
			err := b.Locked(func(evs []batch.Event) error {
				if took = stillDriving(evs) && len(batch.Untaken(evs)) == len(left); !took {
					return nil
				}
				take := batch.Event{At: d.now(), Kind: batch.KindTaken, Resumed: t.resumed}
				for _, w := range left {
					if w.Kind == batch.KindReply {
						take.Ref = w.ID // the newest reply this take printed
					}
				}
				if len(t.Woken) == 0 {
					take.Outcome = batch.TakenResumed
				}
				return b.Append(take)
			})
			if err != nil || took && len(t.Woken) > 0 {
				return t, err
			}
			continue
		}
		d.sleep(d.poll())
	}
}

func (d *Driver) claimListener(b *batch.Batch) (reg batch.Registration, claimed bool, err error) {
	// Claim checks and writes one pidfile. Serialize those two operations
	// with other listeners and with a wake being left for this one.
	var registered bool
	err = b.Locked(func(evs []batch.Event) error {
		reg, registered = batch.Driving(evs)
		if !registered || d.Caller.SID != reg.SID {
			return nil
		}
		if d.Watches == nil {
			return fmt.Errorf("this driver runs no watches")
		}
		var err error
		claimed, err = d.Watches.Claim(listenName(b, reg))
		if err == nil && claimed && len(batch.Untaken(evs)) == 0 {
			// Restarting answers the last take. A listener started with
			// wakes waiting has read none of them yet.
			d.seen(b, evs)
		}
		return err
	})
	if err != nil {
		return reg, false, err
	}
	switch {
	case !registered:
		return reg, false, &Refused{Reason: fmt.Sprintf("no Claude Code session is on record as batch %s's driver", b.Meta.Name),
			Next: "make the session that drives it its driver, from that session: " + d.runIn("", "batch", "use", b.Meta.Name)}
	case d.Caller.SID != reg.SID:
		where := "which runs nowhere"
		if at, runs := d.driverAt(reg); runs {
			where = "in block " + rex.Short(at)
		}
		return reg, false, &Refused{Reason: fmt.Sprintf("only batch %s's driver listens for its wakes: Claude Code session %s, %s", b.Meta.Name, reg.SID, where),
			Next: "listen from that session; or, if this session drives the batch from now on, make it the driver: " + d.runIn("", "batch", "use", b.Meta.Name)}
	}
	return reg, claimed, nil
}

// endedWhy says why b stopped being live, "" while it is.
func (d *Driver) endedWhy(b *batch.Batch) string {
	live, err := d.Store.Live()
	if err != nil {
		return ""
	}
	for _, l := range live {
		if l.Meta.Name == b.Meta.Name {
			return ""
		}
	}
	return fmt.Sprintf("batch %s is no longer live: it ended, or a new batch of its driver's replaced it; no listener is needed for it", b.Meta.Name)
}

// taken reads what each wake is about, as it stands now: a session's turn,
// its reply and what claude-steps shows of it, a timer's note, the watchdog's
// lines. A session woken twice is read once.
func (d *Driver) taken(b *batch.Batch, evs, wakes []batch.Event, reg batch.Registration) *Taken {
	t := &Taken{Batch: b.Meta.Name, At: d.now(), Zone: b.Zone(), Brief: d.sessionBrief(),
		Next: "act on each, then listen again, in the background: " + d.run("listen")}
	members := batch.Members(evs)
	seen := map[string]bool{}
	var sids []string
	// The owner's replies come first and together: what they decided bears
	// on every session's step below.
	if rs := slices.DeleteFunc(slices.Clone(wakes), func(w batch.Event) bool { return w.Kind != batch.KindReply }); len(rs) > 0 {
		t.Woken = append(t.Woken, Woken{Line: d.repliesText(b, evs, rs)})
	}
	for _, w := range wakes {
		switch {
		case w.Kind == batch.KindReply:
		case w.Session == "" && strings.HasPrefix(w.Note, watchdogNote):
			t.Woken = append(t.Woken, Woken{Line: w.Note})
		case w.Session == "":
			t.Woken = append(t.Woken, Woken{Line: "timer done: " + w.Note})
		case !seen[w.Session]:
			seen[w.Session] = true
			woken := d.sessionNow(b, members, w.Session)
			if m := woken.working; m != nil && m.Stand.Wakes() {
				if err := d.watchResumed(b, m, reg); err == nil {
					t.resumed = append(t.resumed, m.Label)
					continue
				} else {
					woken.Line = fmt.Sprintf("%s resumed but its watch could not be confirmed (%v). Check %s", m.Label, err, d.run("watch", m.Label))
				}
			}
			if woken.stands() && harness.Lookup(woken.Harness).SupportsStages {
				sids = append(sids, woken.SID)
			}
			t.Woken = append(t.Woken, woken)
		}
	}
	read := d.summaries(sids)
	for i := range t.Woken {
		if s, ok := read[t.Woken[i].SID]; ok {
			t.Woken[i].Summary = &s
		}
	}
	return t
}

// A watch retires before posting. If the session resumed in the meantime,
// restore its watch under the same ownership lock as a send before taking
// the wake. A carried session may still have its own watch.
func (d *Driver) watchResumed(b *batch.Batch, m *batch.Member, reg batch.Registration) error {
	release, err := d.admit(b, m.Label, m.Block, "watching "+m.Label+" again", toAct)
	if err != nil {
		return err
	}
	defer release()
	return b.Locked(func(evs []batch.Event) error {
		now, ok := batch.Driving(evs)
		current := batch.Find(batch.Members(evs), m.Label)
		if !ok || now.SID != reg.SID || now.Handoffs != reg.Handoffs || current == nil ||
			current.Closed || !current.Stand.Wakes() || current.Block != m.Block || current.SID != m.SID {
			return fmt.Errorf("the driver or session changed")
		}
		// A carried watch can be about to retire on its previous view.
		// Renew its responsibility in log order, even when it is alive.
		// Notify checks that order under this same lock before retiring.
		if current.Wake.PostedSinceArmed() && d.Watches.Alive(watchName(b, m.Block)) {
			return b.Append(batch.Event{At: d.now(), Kind: batch.KindWatch, Session: m.Label, Block: m.Block})
		}
		return d.arm(b, m.Label, m.Block)
	})
}

// sessionNow is a woken session as it stands now, with what to run.
func (d *Driver) sessionNow(b *batch.Batch, members []*batch.Member, label string) Woken {
	if m := batch.Find(members, label); m != nil && m.Closed {
		return Woken{Line: label + ": closed since its wake"}
	}
	if m := batch.Find(members, label); m != nil && !m.Stand.Acts() {
		return Woken{Line: fmt.Sprintf("%s: its owner has it since %s, so it needs nothing of you", label, m.Stand.At.In(b.Zone()).Format("15:04"))}
	}
	o, err := d.observe(b, members, label)
	if err != nil {
		why, next := explain(err)
		line := fmt.Sprintf("%s: cannot be read: %s", label, why)
		if next != "" {
			line += "; next: " + next
		}
		return Woken{Line: line}
	}
	t := d.turnNow(o)
	if !t.Over {
		line := fmt.Sprintf("%s: working at %s", label, o.View)
		w := Woken{Line: line}
		if t.State == Working && o.Member != nil && o.Member.Stand.Wakes() {
			w.working = o.Member
			if b.Meta.Wakes() {
				w.Line += "; its wake comes when that turn ends"
			}
		}
		return w
	}
	e := d.endingOf(o, t)
	e.Asks, e.Waiting = openAsksOn(o.in, label), d.waiterLines(b, label)
	if e.State == Interrupted {
		e.Next = "" // where it stopped is in what it wrote, and why is the driver's to judge
	}
	w := Woken{Ending: e, SID: o.Session.ID, Harness: o.Session.HarnessName()}
	if o.Member != nil {
		w.Goal = o.Member.Goal
	}
	return w
}

// wrote is the reply the ended turn wrote, "" for none: one cut short before
// it wrote leaves an earlier turn's newest, which would read as its word on
// what it was never asked. A turn that finished answered its prompt, so its
// newest reply stands whatever row started it.
func (w Woken) wrote() string {
	if w.Ending == nil || w.Ending.Earlier && w.Ending.State != Done {
		return ""
	}
	return w.Ending.Reply
}

// stands says where the session stands is the driver's to judge, so what its
// transcript shows belongs beside it. A prompt, an API error and a rejected
// login are decided from themselves, and a local command's output, when the
// turn is that command's, claims nothing to check.
func (w Woken) stands() bool {
	e := w.Ending
	return e != nil && !e.State.onPrompt() && !e.State.failed() && (!e.Local || e.Earlier)
}

// openAsksOn names the asks still open on a session, "" when none is: what
// waits for the owner stays theirs, whatever the session's reply says.
func openAsksOn(b *batch.Batch, label string) string {
	if b == nil {
		return ""
	}
	evs, err := b.Events()
	if err != nil {
		return ""
	}
	_, asks, _ := batch.Records(evs)
	var open, replied []string
	for _, a := range asks {
		switch {
		case a.Session != label || a.Answer != nil:
		case a.Said != nil:
			replied = append(replied, fmt.Sprintf("%s (%s; the owner: %s)", a.ID, clip(a.Question, 80), clip(oneLine(saidWords(a.Said.Said)), 120)))
		default:
			open = append(open, fmt.Sprintf("%s (%s)", a.ID, clip(a.Question, 80)))
		}
	}
	var out []string
	if len(open) > 0 {
		out = append(out, "open asks, still the owner's: "+strings.Join(open, ", "))
	}
	if len(replied) > 0 {
		out = append(out, "open asks the owner replied to on the page, yours to settle: "+strings.Join(replied, ", "))
	}
	return strings.Join(out, "; ")
}

// sessionBrief is the file an Antigravity CLI driver reads again once its
// context no longer holds it, "" while it does not exist. A Claude Code
// driver is told by its own SessionStart hook, straight after a compaction:
// this line, on every wake, was not followed (drive-session's EVIDENCE.md,
// 2026-12-25).
func (d *Driver) sessionBrief() string {
	if d.Cfg.SessionBrief == "" || d.Caller.Harness != harness.Agy {
		return ""
	}
	if _, err := os.Stat(d.Cfg.SessionBrief); err != nil {
		return ""
	}
	return d.Cfg.SessionBrief
}

// Text renders what a listener took.
func (t *Taken) Text() string {
	if t.Running {
		return fmt.Sprintf("a listener already runs for batch %s, so none was started: it ends with the next wake and prints it\n", t.Batch)
	}
	if t.Ended != "" {
		return t.Ended + "\n"
	}
	var out strings.Builder
	for _, w := range t.Woken {
		out.WriteString(w.text(t.Zone, t.At))
	}
	if t.Brief != "" {
		fmt.Fprintf(&out, "Read %s and the skill beside it again first if they are no longer in your context.\n", t.Brief)
	}
	fmt.Fprintf(&out, "next: %s\n", t.Next)
	return counted(fmt.Sprintf("batch %s, taken %s", t.Batch, t.At.In(t.Zone).Format("15:04")), out.String())
}

// counted is body under a first line that counts it, and names the parts to
// read it in when one command cannot show it all: a driver cuts what it reads
// with head or tail by habit, and plans its own way through what it is shown
// a preview of, past a question. What it prints to is the only copy of what
// was said at the views it names.
func counted(first, body string) string {
	how := fmt.Sprintf("read all %d lines below", strings.Count(body, "\n"))
	if parts := partsOf(body); len(parts) > 1 {
		how += ", in these parts, as one command shows less: lines " + strings.Join(parts, ", ")
	}
	return first + "; " + how + ":\n" + body
}

// promptsText is prompts whole, each under when it came, between lines that
// name them, so nothing in them reads as drive's own.
func promptsText(name string, ps []turn.Prompt, zone *time.Location) string {
	var b strings.Builder
	fmt.Fprintf(&b, "--- %s ---\n", name)
	for _, p := range ps {
		queued := ""
		if p.Queued {
			queued = " (queued)"
		}
		fmt.Fprintf(&b, "[%s%s]\n%s\n", p.At.In(zone).Format("01-02 15:04"), queued, strings.TrimRight(promptText(p), "\n"))
	}
	b.WriteString("--- end ---\n")
	return b.String()
}

// foreignLine is, on one line, what a session was told since the last step
// drive sent it, not by drive; "" for nothing.
func foreignLine(ps []turn.Prompt, zone *time.Location) string {
	if len(ps) == 0 {
		return ""
	}
	var said []string
	for _, p := range ps {
		said = append(said, fmt.Sprintf("%s %q", p.At.In(zone).Format("15:04"), clip(promptText(p), 200)))
	}
	return "typed in its window since your last step, not by drive: " + strings.Join(said, "; ") + "\n"
}

// partRoom is what one command shows of a listener's output: Claude Code shows
// 30,000 characters of a command's and past that a preview, and the rest of
// the line that reads a part takes some.
const partRoom = 24_000

// partsOf is body in parts of at most partRoom, each the lines of it in the
// file a listener writes, after the first line: "2-180". A line longer than
// that is a part of its own, since a driver reads by line.
func partsOf(body string) []string {
	var parts []string
	start, size, n := 2, 0, 1
	cut := func() {
		if n >= start {
			parts = append(parts, fmt.Sprintf("%d-%d", start, n))
		}
		start, size = n+1, 0
	}
	for line := range strings.Lines(body) {
		if size > 0 && size+len(line) > partRoom {
			cut()
		}
		n, size = n+1, size+len(line)
	}
	cut()
	return parts
}

// text is what a listener prints of one thing woken: the facts of its ending,
// the reply between lines that name it, so nothing in it reads as drive's
// own, then its transcript's side and what to run, last.
func (w Woken) text(zone *time.Location, now time.Time) string {
	if w.Ending == nil {
		return "- " + w.Line + "\n"
	}
	e := w.Ending
	var b strings.Builder
	fmt.Fprintf(&b, "- %s: %s at %s", e.Label, e.State, e.View)
	if e.Asks != "" {
		b.WriteString("; " + e.Asks)
	}
	b.WriteString("\n")
	if w.Goal != "" {
		b.WriteString("  goal: " + w.Goal + "\n")
	}
	b.WriteString(indented(e.facts()))
	if len(e.Foreign) > 0 {
		b.WriteString(promptsText("typed in "+e.Label+"'s window since your last step, not by drive", e.Foreign, zone))
	}
	if reply := w.wrote(); reply != "" {
		fmt.Fprintf(&b, "--- %s's reply, %d characters ---\n%s\n--- end of %s's reply ---\n", e.Label, utf8.RuneCountInString(reply), reply, e.Label)
	} else if w.stands() {
		b.WriteString("  it wrote nothing this turn\n")
	}
	if e.Screen != "" {
		fmt.Fprintf(&b, "--- %s's screen (end) ---\n%s\n--- end of %s's screen ---\n", e.Label, e.Screen, e.Label)
	}
	b.WriteString(w.transcript(e.Label, zone, now))
	b.WriteString(indented(e.Waiting))
	// Its step is the driver's to write, who knows the commands; the view it
	// goes on stands a whole reply further up.
	fmt.Fprintf(&b, "  next for %s: %s\n", e.Label, cmp.Or(e.Next, "decide its step from the above, on "+e.View.String()))
	return b.String()
}

// transcript is what label's transcript shows beside what it says, "" when
// it was not asked.
func (w Woken) transcript(label string, zone *time.Location, now time.Time) string {
	if w.Harness != "" && !harness.Lookup(w.Harness).SupportsStages && w.stands() {
		return fmt.Sprintf("  %s runs on %s (no claude-steps stage reading)\n", label, w.Harness)
	}
	switch s := w.Summary; {
	case s == nil:
		return ""
	case s.Err != nil:
		return fmt.Sprintf("  what its transcript shows could not be read: %s\n", firstLine(s.Err.Error()))
	default:
		return fmt.Sprintf("  %s's transcript shows, by claude-steps (a subagent's work and some commits go unseen):\n%s",
			label, indented(indented(strings.Join(transcriptLines(s.Summary, zone, now), "\n"))))
	}
}

// indented is lines each set in by two spaces, "" for none.
func indented(lines string) string {
	lines = strings.TrimRight(lines, "\n")
	if lines == "" {
		return ""
	}
	return "  " + strings.ReplaceAll(lines, "\n", "\n  ") + "\n"
}

// doorbellLine is what the watchdog types into a session driver's block when
// wakes wait and no listener runs.
func (d *Driver) doorbellLine(b *batch.Batch) string {
	return fmt.Sprintf("[drive] Wakes wait for you in batch %s and no listener runs: start one in the background (%s), then act on what it prints.", b.Meta.Name, d.runIn(b.Meta.Name, "listen"))
}

// doorbellAfter is how long a wake waits untaken before the doorbell rings:
// a driver's turn that ends starts its listener within a minute.
const doorbellAfter = 2 * time.Minute

// Doorbell types one line into a session batch's driver when wakes wait for
// it and no listener runs, once, and again only once a driver's trace shows
// it answered or repostAfter passes with none. It types only into the
// driver's own session, idle, with nothing typed in its box. It says what it
// rang, "" when it rang nothing.
func (d *Driver) Doorbell(b *batch.Batch) (string, error) {
	if b.Meta.Wake != batch.WakeSession || d.Watches == nil {
		return "", nil
	}
	evs, err := b.Events()
	if err != nil {
		return "", err
	}
	reg, ok := d.needsRing(b, evs)
	if !ok {
		return "", nil
	}
	for _, e := range slices.Backward(evs) {
		if batch.Heard(e) {
			break // the driver ran since the last ring
		}
		if e.Kind == batch.KindTold && e.Outcome == batch.NoticeDoorbell && e.Reason == "" && d.now().Sub(e.At) < repostAfter {
			return "", nil
		}
		if e.Kind == batch.KindTold && e.Outcome == batch.NoticeDoorbell && e.Reason != "" {
			break // the last ring failed: try again
		}
	}
	block, runs := d.driverAt(reg)
	if !runs {
		return "", nil // the driver is not there to ring
	}
	release, err := d.Store.Own(block, b.Meta.Name, "ringing the driver's doorbell")
	if err != nil {
		return "", nil // someone acts on the block; the next watchdog run looks again
	}
	a := &action{d: d, b: b, block: block, release: release, label: "driver " + rex.Short(block)}
	defer a.release()
	o, err := d.observeBlock(nil, nil, a.label, block)
	line := d.doorbellLine(b)
	if err != nil || o.Session.ID != reg.SID || !ringable(o, line) {
		return "", nil
	}
	a.o = o
	// On record before the typing, as the driver can answer before it returns.
	if err := b.Append(batch.Event{At: d.now(), Kind: batch.KindTold, Outcome: batch.NoticeDoorbell, Block: block}); err != nil {
		return "", err
	}
	if o.Input == turn.InputTyped {
		// A ring whose Enter was lost left its own line in the box.
		err = a.submitRing(line)
		line = "pressed Enter on the line a ring left unsent"
	} else {
		err = a.typeRing(line)
	}
	if err != nil {
		_ = b.Append(batch.Event{At: d.now(), Kind: batch.KindTold, Outcome: batch.NoticeDoorbell, Block: block, Reason: clip(firstLine(recorded(err)), 200)})
		return "", err
	}
	return line, nil
}

// typeRing never clears a draft or interrupts a turn to recover a lost
// prefix. Where a retry would be padded, protect the first attempt instead.
func (a *action) typeRing(line string) error {
	screen, kind, _, err := a.box()
	if err != nil {
		return err
	}
	if kind == turn.InputTyped {
		return a.stop("the driver has a draft, so the doorbell was not typed")
	}
	if err := a.insert(screen, true); err != nil {
		return a.stop(err.Error())
	}
	typed := line
	if a.o.Session.Spec().PadOnRetry {
		typed = pad + line
	}
	outcome, got, err := a.typeAndConfirm(typed, func() error { return a.submitRing(line) })
	if err != nil || got == nil {
		return err
	}
	if outcome == batch.SendOther {
		return &Failed{What: "the driver received something other than the doorbell line",
			Next: "check the driver's window before sending anything"}
	}
	return &Failed{What: "the driver received the doorbell line without its start",
		Next: "check the driver's window before sending anything"}
}

// needsRing identifies the driver whose wakes still wait for a listener.
func (d *Driver) needsRing(b *batch.Batch, evs []batch.Event) (batch.Registration, bool) {
	left := batch.Untaken(evs)
	reg, ok := batch.Driving(evs)
	return reg, ok && len(left) > 0 && d.now().Sub(left[0].At) >= doorbellAfter && !d.Watches.Alive(listenName(b, reg))
}

// submitRing checks both a new ring and one left unsent. The owner may
// have edited the line, taken a turn or handed the batch to another driver.
func (a *action) submitRing(line string) error {
	const next = "check the driver's window before sending anything"
	evs, err := a.b.Events()
	if err != nil {
		return &Failed{What: fmt.Sprintf("could not check the waiting wakes (%v), so Enter was not pressed", err), Next: next}
	}
	if reg, ok := a.d.needsRing(a.b, evs); !ok || reg.SID != a.o.Session.ID {
		return &Failed{What: "the driver or its waiting wakes changed, so the doorbell line was left unsent", Next: next}
	}
	o, err := a.d.observeBlock(nil, nil, a.label, a.block)
	if err != nil || o.Session.ID != a.o.Session.ID || o.Input != turn.InputTyped || !ringable(o, line) {
		return &Failed{What: "could not confirm the driver was idle with just the doorbell line in its box, so Enter was not pressed", Next: next}
	}
	if err := a.press("enter"); err != nil {
		return &Failed{What: fmt.Sprintf("Rex could not press Enter on the doorbell line (%v)", err), Next: next}
	}
	return nil
}

// A driver stopped by an interrupt or API error may need a ring. A
// rejected login or a usage limit moves only once someone acts on it.
func ringable(o *Observation, line string) bool {
	state := o.State()
	switch {
	case state == Working || state.blocked():
		return false
	case o.Frontier.Error != nil && o.Frontier.Error.Limit:
		return false
	}
	if o.Input == turn.InputTyped {
		// A narrow window wraps the line at a space or inside a word.
		// Only a complete ring for this batch is ours to submit.
		// A lost head can leave a line break before the remaining padding.
		for row := range strings.SplitSeq(strings.TrimLeft(o.Typed, " \n"), "\n") {
			var ok bool
			if line, ok = strings.CutPrefix(line, row); !ok || row == "" {
				return false
			}
			line = strings.TrimPrefix(line, " ")
		}
		return line == ""
	}
	return o.Input == turn.InputEmpty || o.Input == turn.InputSuggestion
}

// listenerLine says a session batch's driver has no listener running, and
// how long wakes have waited for one; "" for any other batch, or while one
// runs.
// stalled keeps only wakes that waited past the doorbell's delay, as the
// owner's page says nothing of a driver between its wake and its listener.
func (d *Driver) listenerLine(b *batch.Batch, evs []batch.Event, zone *time.Location, stalled bool) string {
	if b.Meta.Wake != batch.WakeSession || d.Watches == nil {
		return ""
	}
	reg, _ := batch.Driving(evs)
	if d.Watches.Alive(listenName(b, reg)) {
		return ""
	}
	untaken := batch.Untaken(evs)
	if stalled && (len(untaken) == 0 || d.now().Sub(untaken[0].At) < doorbellAfter || d.driverWorking(evs)) {
		return ""
	}
	if len(untaken) > 0 {
		return fmt.Sprintf("no listener runs, and %d wakes have waited for the driver since %s: start one, in the background: %s",
			len(untaken), untaken[0].At.In(zone).Format("15:04"), d.run("listen"))
	}
	return "no listener runs for the driver: start one, in the background, before its turn ends: " + d.run("listen")
}

// joinLines joins the lines that say something, one to a line.
func joinLines(lines ...string) string { return joinWords("\n", lines...) }

// driverWorking says the session batch's driver is mid-turn, which starts
// its listener when the turn ends: wakes waiting meanwhile are no stall.
func (d *Driver) driverWorking(evs []batch.Event) bool {
	reg, ok := batch.Driving(evs)
	if !ok {
		return false
	}
	block, runs := d.driverAt(reg)
	if !runs {
		return false
	}
	s, err := session.Locate(d.Term, d.Host, block)
	if err != nil || s.ID != reg.SID {
		return false
	}
	f, err := s.Frontier()
	return err == nil && turnState(s, f) == Working
}
