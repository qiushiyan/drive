package drive

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/rex"
	"github.com/qiushiyan/drive/internal/session"
	"github.com/qiushiyan/drive/internal/turn"
)

// Responded reports an answer to a prompt.
type Responded struct {
	Label   string
	Action  string
	Call    string // the tool call the prompt asked about
	After   State  // the state the session reached
	Watched bool   // its wake is armed
	// Redrawn says a clear found the box empty once the screen was drawn
	// again: what read as typed text was left from an earlier drawing.
	Redrawn bool
}

// Respond answers what a session waits on, decided on view: approve or deny
// a permission prompt (or a held message), interrupt a working turn, or
// clear text left in the input box.
func (d *Driver) Respond(view, response string) (res *Responded, err error) {
	v, err := turn.ParseView(view)
	if err != nil {
		return nil, &Refused{Reason: err.Error()}
	}
	doing := map[string]string{"approve": "approving %s's prompt", "deny": "denying %s's prompt", "interrupt": "interrupting %s",
		"clear": "clearing %s's input box"}[response]
	if doing == "" {
		return nil, &Refused{Reason: fmt.Sprintf("unknown response %q: approve, deny, interrupt or clear", response)}
	}
	again := d.run("respond", view, response)
	b, err := d.inBatch()
	if err != nil {
		return nil, unsent(err, again)
	}
	a, err := d.onView(b, v, func(label string) string { return fmt.Sprintf(doing, label) }, response == "interrupt", again)
	if err != nil {
		return nil, err
	}
	defer func() {
		if watched := a.finish(&err); res != nil {
			res.Watched = watched
		}
	}()
	o := a.o
	before := o.State()
	block := o.Session.Block
	call := ""
	if p := o.Frontier.Pending; p != nil {
		call = p.Name + ": " + clip(p.Input, 300)
	}
	var keys []string
	switch response {
	case "approve", "deny":
		if !before.onPrompt() {
			return nil, &Refused{Reason: fmt.Sprintf("%s is %s, not waiting on a prompt", o.Label, before)}
		}
		keys = []string{map[string]string{"approve": "enter", "deny": "escape"}[response]}
	case "interrupt":
		if before != Working {
			r := &Refused{Reason: fmt.Sprintf("%s is %s; there is no turn to interrupt", o.Label, before)}
			if jobs := d.jobs(o.Session); len(jobs) > 0 {
				r.Reason += fmt.Sprintf(", but a background job of its runs: %s", clip(jobs[0].Command, 120))
				r.Next = "an interrupt stops a turn, not a job; if the job should have ended, have the session stop it: " + d.stopJob(o.View.String(), jobs[0])
			}
			return nil, r
		}
		// Claude: ctrl+c once (a second quits); Agy: escape twice; Codex: by its vim mode.
		if keys, err = a.interruptKeys(); err != nil {
			return nil, unsent(err, again)
		}
	case "clear":
		if before.onPrompt() {
			// A prompt draws its options behind the box's ❯, which reads as typed text.
			return nil, &Refused{Reason: fmt.Sprintf("%s waits on a %s prompt: what reads as typed text is the prompt's options", o.Label, before.promptKind()),
				Next: d.answerNext(o, o.View.String(), before)}
		}
		if o.Input != turn.InputTyped && a.redrew == "" {
			return nil, &Refused{Reason: fmt.Sprintf("%s's input box holds nothing typed", o.Label)}
		}
	}
	var uncleared *Failed
	// What a redraw removed was never in the box, so there is nothing to delete.
	redrawn := response == "clear" && a.redrew != ""
	if response == "clear" && !redrawn {
		kind, typed, err := a.clearBox(again)
		if err != nil {
			return nil, err
		}
		// Cleared only once the box is seen empty.
		if kind != turn.InputEmpty && kind != turn.InputSuggestion {
			what := "its screen shows no input box"
			if kind == turn.InputTyped {
				what = fmt.Sprintf("its input box still holds %q", clip(typed, 80))
			}
			uncleared = &Failed{What: fmt.Sprintf("had %s redraw its screen, then pressed ctrl+u, and %s", o.Label, what),
				Next: "look at its screen: " + d.run("read", o.Label, "--screen")}
		}
	} else if response != "clear" {
		if err := a.press(keys...); err != nil {
			return nil, unsent(err, again) // its one key, which Rex did not press
		}
	}
	// Rex hears nothing of a deny or an interrupt, so the session's own record
	// says whether it moved: its turn state, or a new entry in its transcript.
	out := &Responded{Label: o.Label, Action: response, Call: call, After: before, Redrawn: redrawn}
	moved := response == "clear"
	for end := d.now().Add(10 * time.Second); !moved && d.now().Before(end); {
		d.sleep(d.poll() / 2)
		s, err := session.Locate(d.Term, d.Host, block, o.Session.ID)
		if err != nil {
			continue
		}
		f, err := s.Frontier()
		if err != nil {
			continue
		}
		out.After = turnState(s, f)
		moved = out.After != before || turn.ViewOf(o.Label, s.ID, f) != o.View
		if response == "interrupt" {
			// A turn still working that wrote more was not stopped; a new
			// prompt is a queued one the interrupt let in.
			moved = out.After != Working || newestID(f) != newestID(o.Frontier)
		}
	}
	if b != nil {
		_ = b.Append(batch.Event{At: d.now(), Kind: batch.KindRespond, Session: o.Label, Action: response, Call: call, View: v.String(), Outcome: string(out.After)})
	}
	if uncleared != nil {
		return out, uncleared
	}
	if !moved {
		f := &Failed{What: fmt.Sprintf("pressed %s in %s, and it still reads %s with nothing new in its transcript", strings.Join(keys, " "), o.Label, out.After),
			Next: "look at its screen: " + d.run("read", o.Label, "--screen")}
		if response == "approve" {
			f.What += "; an approved command that runs long leaves it so until the command ends"
			f.Next = fmt.Sprintf("approving again does nothing; %s tells when it moves on", d.run("wait", o.Label))
			if webhook, _ := d.wakes(o); webhook {
				f.Next = "approving again does nothing; its wake comes when it moves on"
			}
		}
		return out, f
	}
	return out, nil
}

func newestID(f turn.Frontier) string {
	if p := f.Newest(); p != nil {
		return p.ID
	}
	return ""
}

// Park stops waking the driver for a session and records why. Something on
// record has to end the park, since a driver keeps nothing between runs: an
// open ask about the session, a hold it waits for, or until, the time to
// look at it again, which the watchdog tells the driver of once it comes. It
// is decided on a view like any action, so a park decided before another
// driver's send never silences the wake that send armed.
func (d *Driver) Park(view, reason string, until time.Time) (err error) {
	v, err := turn.ParseView(view)
	if err != nil {
		return &Refused{Reason: err.Error()}
	}
	if strings.TrimSpace(reason) == "" {
		return &Refused{Reason: "say why it is parked; the report and the next driver read it"}
	}
	words := []any{"park", view}
	if !until.IsZero() {
		words = append(words, "--until", until.Format("2006-01-02 15:04"))
	}
	again := d.run(append(words, text(reason))...)
	if !until.IsZero() && !until.After(d.now()) {
		return &Refused{Reason: fmt.Sprintf("--until %s has passed", until.Format("2006-01-02 15:04")),
			Next: "give the time you should look at it again, later than now"}
	}
	b, err := d.inBatch()
	if err != nil {
		return unsent(err, again)
	}
	a, err := d.onView(b, v, func(label string) string { return "parking " + label }, true, again)
	if err != nil {
		return err
	}
	defer a.finish(&err)
	o := a.o
	if b == nil {
		return &Refused{Reason: fmt.Sprintf("%s is in no batch, so nothing wakes anyone for it and there is nothing to park", o.Label)}
	}
	evs, err := b.Events()
	if err != nil {
		return err
	}
	if endOf(evs, o.Member, until).none() {
		return d.unended(o.Label, view, reason)
	}
	if d.Watches != nil {
		_ = d.Watches.Stop(watchName(b, o.Session.Block))
	}
	if err := b.Append(batch.Event{At: d.now(), Kind: batch.KindPark, Session: o.Label, Reason: reason, View: v.String(), Due: until}); err != nil {
		return &Failed{What: fmt.Sprintf("stopped %s's wake, but the park was not recorded: %v", o.Label, err), Next: "park it again: " + again}
	}
	return nil
}

// Close closes a session's block once its last step has run, decided on
// view: refused while it works, waits on a prompt, runs a background job,
// or holds typed text. A session that is gone has no view, and CloseGone
// closes it by its label.
func (d *Driver) Close(view string) error {
	_, err := d.CloseTo(view, "")
	return err
}

// CloseTo closes a session as Close does and then moves its open asks to
// the session asksTo, which holds its change from here; moved says which.
// The close and the move are one step: a close that is refused has moved
// nothing, since asks moved off a builder that then stays open would have
// their answers' steps sent to a session that does not hold the work yet.
func (d *Driver) CloseTo(view, asksTo string) (moved []string, err error) {
	v, err := turn.ParseView(view)
	if err != nil {
		return nil, &Refused{Reason: err.Error()}
	}
	again := d.run("close", view)
	b, err := d.inBatch()
	if err != nil {
		return nil, unsent(err, again)
	}
	a, err := d.onView(b, v, func(label string) string { return "closing " + label }, false, again)
	if err != nil {
		return nil, err
	}
	defer a.finish(&err)
	o := a.o
	if err := d.asksCanGo(b, asksTo); err != nil {
		return nil, err
	}
	if err := d.closable(o, view); err != nil {
		return nil, err
	}
	if err := d.Term.Close(o.Session.Block); err != nil {
		return nil, &Refused{Reason: fmt.Sprintf("Rex did not close %s's block: %v", o.Label, err), Next: "try it again: " + d.run("close", view)}
	}
	if d.Watches != nil && b != nil {
		_ = d.Watches.Stop(watchName(b, o.Session.Block))
	}
	if b != nil {
		_ = b.Append(batch.Event{At: d.now(), Kind: batch.KindClose, Session: o.Label, Block: o.Session.Block, View: v.String()})
	}
	return d.handAsks(o.Label, asksTo)
}

// asksCanGo refuses, before a close changes anything, a session to move the
// closed one's asks to that no step could reach.
func (d *Driver) asksCanGo(b *batch.Batch, to string) error {
	if to == "" {
		return nil
	}
	if b == nil {
		_, err := d.Batch()
		return err
	}
	evs, err := b.Events()
	if err != nil {
		return err
	}
	if refused := d.takesAsks(evs, to); refused != nil {
		return refused
	}
	return nil
}

// handAsks moves a closed session's open asks to the session to. The close
// has happened by now, so a move that fails says both.
func (d *Driver) handAsks(from, to string) ([]string, error) {
	if to == "" {
		return nil, nil
	}
	moved, err := d.MoveAsks(from, to)
	if err != nil {
		return nil, &Failed{What: fmt.Sprintf("closed %s, but its open asks did not move to %s: %v", from, to, err),
			Next: "move each of them: " + d.run("record", "restate", "ID", "--session", to)}
	}
	return moved, nil
}

// closable refuses the close of a session that works, waits on a prompt,
// holds a line someone typed, or runs a background job.
func (d *Driver) closable(o *Observation, view string) error {
	state := o.State()
	// A session left open is left untouched, so no wake of its own comes:
	// one that waits on something is parked with why, and with what ends it.
	park := func(why string) string { return d.run("park", view, text(why)) }
	parkUntil := func(why string) string { return d.run("park", view, "--until", "WHEN", text(why)) }
	switch {
	case state == Working:
		return &Refused{Reason: fmt.Sprintf("%s is working", o.Label),
			Next: d.whenTurnEnds(o) + "; close it then, on the view that comes with it"}
	case state.onPrompt():
		return &Refused{Reason: fmt.Sprintf("%s waits on a %s prompt: its turn has not ended", o.Label, state.promptKind()),
			Next: d.answerNext(o, view, state)}
	case o.Input == turn.InputTyped:
		// The owner's word, or a step of the driver's own that never went out,
		// lets the line go: a clear leaves the view as it was.
		return &Refused{Reason: fmt.Sprintf("%s's input box holds an unsent line: %q", o.Label, clip(o.Typed, 80)),
			Next: "leave the block, as the line may be the owner's: ask them about it (" + d.askAbout(o.Label, o.Label+"'s input box holds a line nobody sent; is it yours?", "the line stays unsent") +
				"), then park it: " + park("an unsent line in its input box") +
				"; once they say it can go, or if it is a step of yours that never went out, clear it and close: " + d.run("respond", view, "clear") + ", then " + d.run("close", view)}
	case jobsUnread(o.Session):
		return &Refused{Reason: fmt.Sprintf("%s's screen shows no box to count the commands it runs on by, so whether one still runs cannot be told", o.Label),
			Next: "look at what it shows: " + d.run("read", o.Label, "--screen") + "; close it once its box is back"}
	case len(d.jobs(o.Session)) > 0:
		job := d.jobs(o.Session)[0]
		next := "if the job should have ended, have the session stop it, and close it once that turn ends: " + d.stopJob(view, job) +
			"; if it should run on, park the session until you should look at it again, as nothing wakes you when the job ends: " + parkUntil("a background job still runs")
		if webhook, _ := d.wakes(o); !webhook {
			next = "if the job should have ended, have the session stop it, and close it once that turn ends: " + d.stopJob(view, job) +
				fmt.Sprintf("; if it should run on, wait for it (%s) and close the session then", d.run("wait", o.Label))
		}
		return &Refused{Reason: fmt.Sprintf("%s still runs a background job: %s", o.Label, clip(job.Command, 120)), Next: next}
	}
	return nil
}

// ClosedGone is what closing a gone session did.
type ClosedGone struct {
	Label string
	Block string   // what became of its block
	Back  string   // the open that brings its conversation back
	Moved []string // its open asks, moved to the session that holds its change
}

// CloseGone puts on record the close of a member whose session is gone: its
// block closed outside drive, most often by the owner ending it, or its
// Claude Code ended. Nothing runs there for a check to keep, so no view is
// asked for, and a session that runs is refused, to be closed on the view
// it is read at. Its wake stops, its park ends and cleanup takes what it
// left. A block left running only a shell, as a restart of Rex's server
// leaves one, is closed with it; one with another program in front is left.
// Its conversation stays, for the open that brings it back.
func (d *Driver) CloseGone(label string) (*ClosedGone, error) { return d.CloseGoneTo(label, "") }

// CloseGoneTo closes a gone session as CloseGone does and then moves its
// open asks to the session asksTo, as CloseTo does.
func (d *Driver) CloseGoneTo(label, asksTo string) (out *ClosedGone, err error) {
	again := d.run("close", label)
	b, err := d.inBatch()
	if err != nil {
		return nil, unsent(err, again)
	}
	var members []*batch.Member
	if b != nil {
		evs, err := b.Events()
		if err != nil {
			return nil, unsent(err, again)
		}
		members = batch.Members(evs)
	}
	m := batch.Find(members, label)
	if m == nil {
		_, err := turn.ParseView(label)
		return nil, &Refused{Reason: err.Error()}
	}
	a, err := d.take(b, m.Label, m.Block, "closing "+m.Label, toEnd)
	if err != nil {
		return nil, err
	}
	defer a.finish(&err)
	if err := d.settle(b, m.Label, m.Block); err != nil {
		return nil, unsent(err, again)
	}
	evs, err := b.Events()
	if err != nil {
		return nil, unsent(err, again)
	}
	members = batch.Members(evs)
	m = batch.Find(members, m.Label)
	switch busy := d.opening(m); {
	case m.Closed:
		return nil, &Refused{Reason: fmt.Sprintf("%s is already closed", m.Label)}
	case busy != nil:
		return nil, &Refused{Reason: fmt.Sprintf("%s is not gone: %s", m.Label, openingWords(busy)),
			Next: fmt.Sprintf("let it finish; once it is done, %s shows where it stands", d.run("read", m.Label))}
	}
	if err := d.asksCanGo(b, asksTo); err != nil {
		return nil, err
	}
	_, read := d.observe(b, members, m.Label)
	switch {
	case read == nil:
		return nil, &Refused{Reason: fmt.Sprintf("%s still runs, so it is closed on the view you read it at", m.Label),
			Next: d.run("read", m.Label) + " prints the view; close that"}
	case !gone(read):
		return nil, unsent(read, again)
	}
	out = &ClosedGone{Label: m.Label, Back: d.reopen(b, m, nil)}
	if at, runs := d.runsIn(m.SID); runs && !m.Starting && at != m.Block {
		out.Back = "bring it back under its label, where its conversation runs: " + d.run("adopt", rex.Short(at))
	}
	closedShell := false
	switch front, ferr := d.Term.Foreground(m.Block); {
	case errors.Is(ferr, rex.ErrNoBlock):
		out.Block = "its block no longer exists"
	case ferr != nil:
		out.Block = fmt.Sprintf("its block is left open, as Rex did not say what runs there: %v", ferr)
	case !isShell(front):
		out.Block = fmt.Sprintf("its block is left open, as %s runs in front there", front)
	default:
		if err := d.Term.Close(m.Block); err != nil {
			return nil, &Refused{Reason: fmt.Sprintf("Rex did not close the shell left in %s's block: %v", m.Label, err), Next: "try it again: " + again}
		}
		closedShell, out.Block = true, "the shell left in its block is closed too"
	}
	if d.Watches != nil {
		_ = d.Watches.Stop(watchName(b, m.Block))
	}
	if err := b.Append(batch.Event{At: d.now(), Kind: batch.KindClose, Session: m.Label, Block: m.Block, Outcome: "gone",
		Note: "it was gone: " + out.Block}); err != nil {
		if closedShell {
			return nil, &Failed{What: fmt.Sprintf("closed the shell left in %s's block, but the close was not recorded: %v", m.Label, err), Next: "record it: " + again}
		}
		return nil, unsent(err, again)
	}
	if out.Moved, err = d.handAsks(m.Label, asksTo); err != nil {
		return nil, err
	}
	return out, nil
}
