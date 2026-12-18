package drive

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/rex"
	"github.com/qiushiyan/drive/internal/session"
	"github.com/qiushiyan/drive/internal/turn"
)

// An action is one change a driver makes to a session: the batch it runs
// in, fixed for the whole run, and the session it owns from the read its
// decision rests on to the record of how it went. A second driver acting on
// the session meanwhile is refused, never queued behind the first: whatever
// it decided, it decided on what the first is changing.
type action struct {
	d       *Driver
	b       *batch.Batch // nil for a session outside any batch
	label   string
	block   string
	release func()
	o       *Observation  // the session as the action read it
	evs     []batch.Event // the batch's log as of that read
	touched bool          // the action typed or pressed into the session, or opened it: its wake is armed
	keyed   bool          // a key the action sent reached the session
	showed  string        // what the input box showed before a step emptied it
	again   string        // the command that asked, for a stop before any key
	prompts []string      // the prompts its typing put in the session, by id
	skill   string        // the skill its line is typed to start, as Codex's $-mention
}

// driverHere follows the running conversation across reopened tabs. An
// unreadable block leaves the caller to decide whether to trust its record.
func (d *Driver) driverHere(block string) (*batch.Batch, error) {
	live, err := d.Store.Live()
	if err != nil || !slices.ContainsFunc(live, func(b *batch.Batch) bool { return b.Meta.Wake == batch.WakeSession }) {
		return nil, err
	}
	s, err := session.Locate(d.Term, d.Host, block)
	if err != nil {
		return nil, err
	}
	if s.ID == "" {
		return nil, session.ErrNoSession
	}
	return drivenBy(live, s.ID), nil
}

// CurrentBatch is the live batch driven from block, or nil when no
// driver can be identified there. A shortcut never guesses from a tab's
// previous occupant or leaves a trace of the driver hearing a wake.
func (d *Driver) CurrentBatch(block string) (*batch.Batch, error) {
	b, err := d.driverHere(block)
	if errors.Is(err, session.ErrNoSession) || errors.Is(err, rex.ErrNoBlock) {
		return nil, nil
	}
	if _, unknown := errors.AsType[*session.CodexUnknown](err); unknown {
		return nil, nil
	}
	return b, err
}

// purpose is what a command takes a session for, which decides the members
// it may take. It has no zero value, so a new command says which it is.
type purpose int

const (
	_       purpose = iota
	toAct           // type into it, answer it, park it, close it or arm its wake: a member its driver has
	toJoin          // bring it to its driver: adopt, whoever has it
	toYield         // hand it to its owner
	toEnd           // put on record that it ended, which its owner may have done while they had it
)

// admit owns block, which b calls label, for a command described by what,
// when the command may take it for that purpose: no driver runs there, no
// other live batch drives it, and a command that acts on it acts for the
// driver that has it. It is the one place a command is let at a session, and
// a refusal is returned unrecorded, since a watchdog's run is no driver's.
func (d *Driver) admit(b *batch.Batch, label, block, what string, for_ purpose) (release func(), err error) {
	if for_ == 0 {
		return nil, fmt.Errorf("drive was not told what it takes %s for", label)
	}
	in, err := d.driverHere(block)
	if err != nil {
		// Keep a registered driver's block off limits when Rex cannot
		// confirm what runs there.
		in = d.driverBlock(block)
	}
	if in != nil {
		return nil, &Refused{Reason: fmt.Sprintf("block %s is the Claude Code session that drives batch %s, and drive types nothing into a driver", rex.Short(block), in.Meta.Name),
			Next: "act on the sessions it drives instead: " + d.runIn(in.Meta.Name, "status")}
	}
	if release, err = d.own(b, label, block, what); err != nil {
		return nil, err
	}
	// Under the session's lock, so a driver bringing it into its batch, or
	// handing it to its owner, meanwhile is seen.
	if err = d.ownedHere(b, label, block); err == nil && for_ == toAct {
		err = d.hasIt(b, label, block)
	}
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// hasIt refuses an action on a session the batch's driver does not have: one
// outside the batch, or one its owner has. With no batch there is no one to
// have it.
func (d *Driver) hasIt(b *batch.Batch, label, block string) error {
	if b == nil {
		return nil
	}
	evs, err := b.Events()
	if err != nil {
		return err
	}
	members := batch.Members(evs)
	m := batch.Find(members, label)
	if m == nil {
		m = memberOf(members, block)
	}
	switch {
	case m == nil:
		return &Refused{Reason: fmt.Sprintf("%s is not in batch %s, whose driver acts only on its own sessions", label, b.Meta.Name),
			Next: "bring it in first, which types nothing into it: " + d.run("adopt", rex.Short(block), "--as", "LABEL")}
	case !m.Closed && !m.Stand.Acts():
		return &Refused{Reason: fmt.Sprintf("%s's owner has it since %s: %s", m.Label, m.Stand.At.In(b.Zone()).Format("01-02 15:04"), m.Stand.Why),
			Next: "leave it to them; once they say you may go on, take it back, which prints what was said meanwhile: " + d.run("adopt", m.Label)}
	}
	return nil
}

// take is admit for an action that is a driver's, whose refusal goes on record.
func (d *Driver) take(b *batch.Batch, label, block, what string, for_ purpose) (*action, error) {
	release, err := d.admit(b, label, block, what, for_)
	if err != nil {
		return nil, d.refuse(b, label, err)
	}
	return &action{d: d, b: b, label: label, block: block, release: release}, nil
}

// onView takes the session view v names in b, for an action described by
// what given the session's label, and reads it: what an earlier driver left
// is settled first, and the view is refused once the session has moved
// past it. promptOnly accepts a view whose reply has grown since, as long as
// no prompt came. again is the action's own command, which a read that
// failed before anything was done says to run again. A read that fails
// finishes the action.
func (d *Driver) onView(b *batch.Batch, v turn.View, what func(label string) string, promptOnly bool, again string) (*action, error) {
	var members []*batch.Member
	if b != nil {
		evs, err := b.Events()
		if err != nil {
			return nil, unsent(err, again)
		}
		members = batch.Members(evs)
	}
	label, block, err := d.target(members, v.Session)
	if err != nil {
		return nil, unsent(err, again)
	}
	a, err := d.take(b, label, block, what(label), toAct)
	if err != nil {
		return nil, err
	}
	if err := a.read(v, promptOnly); err != nil {
		err = unsent(err, again)
		a.finish(&err)
		return nil, err
	}
	return a, nil
}

// read settles what an earlier driver of the session left, since settling
// may record what it sent, then reads the session and checks the view.
func (a *action) read(v turn.View, promptOnly bool) error {
	var members []*batch.Member
	if a.b != nil {
		if err := a.d.settle(a.b, a.label, a.block); err != nil {
			return err
		}
		var err error
		if a.evs, err = a.b.Events(); err != nil {
			return err
		}
		members = batch.Members(a.evs)
	}
	o, err := a.d.observe(a.b, members, v.Session)
	if err != nil {
		return err
	}
	if err := a.bind(o); err != nil {
		return err
	}
	a.o = o
	return a.d.checkView(o, v, promptOnly, a.evs)
}

// bind puts on record the conversation a member's block runs, when the
// record lacks it: the open that recorded the block ended while the CLI
// started, or the CLI names its conversation only once its first prompt
// lands (agy, codex), whoever sent that prompt. The caller owns the
// session, and no open of its label is under way, so this is the only
// driver to say it, once; from here the member's conversation is its own,
// to resume if it is ever gone.
func (a *action) bind(o *Observation) error {
	m := o.Member
	if a.b == nil || m == nil || o.Session.ID == "" || m.Block != o.Session.Block || !m.Starting && m.SID != "" {
		return nil
	}
	if m.Starting && a.d.Store.Busy("open:"+m.Label) != nil {
		return nil
	}
	e := batch.Event{At: a.d.now(), Kind: batch.KindOpen, Session: m.Label, Block: m.Block, SID: o.Session.ID,
		Account: o.Session.Account, Dir: o.Session.Dir, Model: m.Model, Effort: m.Effort, Harness: harnessField(o.Session.HarnessName()), Ref: m.Ref}
	if m.Starting {
		e.Outcome, e.Note = "settled", "its driver ended before "+o.Session.Spec().Title+" started"
	}
	if err := a.b.Append(e); err != nil {
		return err
	}
	evs, err := a.b.Events()
	if err != nil {
		return err
	}
	a.evs, o.Member = evs, batch.Find(batch.Members(evs), m.Label)
	return nil
}

// typeInto and press are how an action reaches the session's keyboard;
// finish arms the wake of whatever they reached. What Rex did not take
// touched nothing.
func (a *action) typeInto(text string) error {
	if err := a.d.Term.Type(a.block, text); err != nil {
		return err
	}
	a.touched, a.keyed = true, true
	return nil
}

// insert puts a vim-mode input box in INSERT mode before keys meant as
// text, as screen shows it. In NORMAL mode a typed
// line's letters are commands until one inserts, which turned "Reply with
// the word ok." into "th the word ok.", and ctrl+u deletes only part of a
// line (seen live, 2.1.312), so a screen that cannot be read types nothing.
// A box in INSERT mode with nothing on its status line saying so takes
// Claude Code's i as text, drawn a moment later; takeBack takes it back,
// which a step whose box is emptied next leaves to the emptying.
func (a *action) insert(screen string, takeBack bool) error {
	o := a.o
	glyph := o.Session.Spec().PromptGlyph
	switch o.Session.HarnessName() {
	case harness.Agy:
		if !strings.Contains(screen, "-- NORMAL --") {
			return nil
		}
		return a.typeInto("i")
	case harness.Codex:
		// Codex's footer says which mode its composer is in; an Esc, an
		// interrupt's included, leaves it in NORMAL (0.177.4).
		if turn.CodexMode(screen) != "NORMAL" {
			return nil
		}
		return a.typeInto("i")
	}
	if !session.Vim(o.Session.Config) || turn.VimInsert(screen) {
		return nil
	}
	kind, before := turn.InputBoxFor(screen, glyph)
	if !kind.Box() {
		return nil
	}
	// A suggestion is not typed text; typing replaces it rather than
	// appending to it.
	if kind == turn.InputSuggestion {
		before = ""
	}
	if err := a.typeInto("i"); err != nil {
		return err
	}
	a.d.sleep(a.d.poll() / 4)
	if !takeBack {
		return nil
	}
	if after, err := a.d.Term.Capture(o.Session.Block, true); err == nil {
		if afterKind, typed := turn.InputBoxFor(after, glyph); afterKind == turn.InputTyped && typed == before+"i" {
			return a.press("backspace")
		}
	}
	return nil
}

// maxPresses bounds the emptying of a box: a draft of fifty lines takes a
// hundred presses.
const maxPresses = 100

// prepare readies the session's box for a line: in INSERT mode, and, for a
// step, which replaces whatever its box holds, emptied. Anything else typed
// (the doorbell) goes only into a box someone may be writing in, so it is
// typed after what stands there and empties nothing. It puts on the action
// what the box showed first, and again, the command that asked, for a stop
// before any key.
//
// ctrl+u deletes what stands before the cursor, so the box is emptied from
// a line's end, a line at a time: on an empty line it takes the line break
// before it, and a "?25h" left with the cursor at its start outlived two
// clears on 10-28. Whether a press did anything is read off the rows the
// box stands on, blank ones included, which a harness's reading of its text
// can leave out. What no key removes, a suggestion drawn with no colours or
// cells an earlier drawing left on the line, holds nothing a step is typed
// behind, so the emptying stops once two presses change none of those rows.
// A box still changing after maxPresses stops the step before anything is
// typed into it. A prompt or a dialog that comes up in the box's place
// stops it too: a line typed and entered into it would answer it.
func (a *action) prepare(replace bool, again string) error {
	a.again = again
	glyph := a.o.Session.Spec().PromptGlyph
	screen, err := a.d.Term.Capture(a.o.Session.Block, true)
	if err != nil {
		return a.stop(fmt.Sprintf("%s's screen could not be read: %v", a.o.Label, err))
	}
	kind, text := turn.InputBoxFor(screen, glyph)
	switch {
	case !kind.Box():
		return a.gone()
	case !replace && kind == turn.InputTyped:
		return a.stop("the driver has a draft, so the doorbell was not typed")
	case kind == turn.InputTyped && a.showed == "":
		a.showed = text
	}
	if err := a.insert(screen, !replace); err != nil {
		return a.stop(err.Error())
	}
	if !replace {
		return nil
	}
	last, still := "", 0
	for presses := 0; ; presses++ {
		screen, err := a.d.Term.Capture(a.o.Session.Block, true)
		if err != nil {
			return a.stop(fmt.Sprintf("%s's screen could not be read: %v", a.o.Label, err))
		}
		kind, text := turn.InputBoxFor(screen, glyph)
		rows := turn.BoxRows(screen, glyph)
		switch {
		case !kind.Box():
			return a.gone()
		case kind != turn.InputTyped:
			return nil
		case presses > 0 && rows == last:
			if still++; still == 2 {
				return nil
			}
		default:
			still = 0
		}
		if presses == maxPresses {
			err := a.stop(fmt.Sprintf("pressed ctrl+u %d times in %s, and its input box still held text, so nothing was typed", maxPresses, a.o.Label))
			if f, ok := errors.AsType[*Failed](err); ok {
				f.private = fmt.Sprintf("; it holds %q", clip(text, 80)) // the owner's words, maybe: off the record
			}
			return err
		}
		last = rows
		if err := a.press("end", "ctrl+u"); err != nil {
			return a.stop(fmt.Sprintf("Rex did not press ctrl+u in %s: %v", a.o.Label, err))
		}
		a.d.sleep(a.d.poll() / 4)
	}
}

// gone stops a step whose box a prompt or a dialog took the place of: what
// to do next is on the screen, whatever came before.
func (a *action) gone() error {
	return a.halt(fmt.Sprintf("a prompt or a dialog came up in %s's screen where its input box was", a.o.Label), a.look())
}

// stop ends a step that cannot go on, with what to do next as halt gives it.
func (a *action) stop(what string) error { return a.halt(what, "") }

// halt ends a step that cannot go on. While no key has reached the session
// it is a refusal, which the command that asked tries again as it was. Once
// one has, it is a failure saying so, as the box may hold what the keys
// left. A session the action opened and typed nothing into is a failure
// too, since the open happened, whose step goes again on its own. next,
// when given, is what to do instead.
func (a *action) halt(what, next string) error {
	switch {
	case a.keyed:
		return &Failed{What: what + ", after keys had reached it", Next: cmp.Or(next, a.look())}
	case a.touched && a.again != "":
		return &Failed{What: fmt.Sprintf("%s opened, and its first step was not sent: %s; no key reached it", a.o.Label, what),
			Next: cmp.Or(next, "send the step again: "+a.again)}
	case next != "":
		return &Refused{Reason: what, Next: next}
	case a.again == "":
		return &Refused{Reason: what, Next: a.look()}
	}
	return &Refused{Reason: what, Next: "nothing was done; try it again: " + a.again}
}

// look is the read that shows what the session's screen shows.
func (a *action) look() string {
	return "look at what its screen shows: " + a.d.run("read", a.o.Label, "--screen")
}

// interruptKeys are the keys that stop the session's working turn. Codex
// in vim mode takes a first Esc to leave INSERT, so its footer decides
// whether one more is needed: one in NORMAL mode or with vim mode off, two
// in INSERT.
func (a *action) interruptKeys() ([]string, error) {
	o := a.o
	if o.Session.HarnessName() != harness.Codex {
		return o.Session.Spec().InterruptKeys, nil
	}
	// Unread, the mode is no guess: one Esc too few leaves the turn running,
	// one too many on an idle box primes editing an earlier message.
	screen, err := a.d.Term.Capture(o.Session.Block, true)
	if err != nil {
		return nil, fmt.Errorf("its screen, which says whether one Esc or two stop its turn, could not be read: %w", err)
	}
	if turn.CodexMode(screen) == "INSERT" {
		return o.Session.Spec().InterruptKeys, nil
	}
	return []string{"escape"}, nil
}

func (a *action) press(keys ...string) error {
	if err := a.d.Term.Key(a.block, keys...); err != nil {
		return err
	}
	a.touched, a.keyed = true, true
	return nil
}

// finish ends the action. A refusal it ends on is recorded once, while the
// session is still owned, so the log has it before another driver acts.
// Then the session is released, and in a batch that wakes its driver the
// wake of a session the action touched is armed first, whatever came of it:
// a turn it started, a prompt it answered, a line it lost, each ends in a
// wake. A wake that did not start is the action's failure when nothing else
// was. It says whether the session is watched.
func (a *action) finish(err *error) (watched bool) {
	defer a.release()
	label := a.label
	if a.o != nil {
		label = a.o.Label
	}
	*err = a.d.refuse(a.b, label, *err)
	if !a.touched || a.b == nil || !a.b.Meta.Wakes() {
		return false
	}
	evs, werr := a.b.Events()
	if werr == nil {
		m := batch.Find(batch.Members(evs), a.block)
		if m == nil {
			return false // not the batch's to wake for
		}
		label, werr = m.Label, a.d.arm(a.b, m.Label, m.Block)
	}
	if werr != nil {
		if *err == nil {
			*err = a.d.wakeFailed(label, werr)
		}
		return false
	}
	return true
}

// refuse records a refusal in the batch, a hold's with the step it refused
// so the holder's wake can name it, and returns it; any other error passes
// through unrecorded.
func (d *Driver) refuse(b *batch.Batch, label string, err error) error {
	if b == nil {
		return err
	}
	if h, ok := errors.AsType[*holdRefused](err); ok {
		e := batch.Event{At: d.now(), Kind: batch.KindRefused, Session: label, Reason: h.Reason, Hold: h.hold,
			Key: h.step.Key, Text: h.step.Line, Path: h.step.File}
		if h.step.Key != "" {
			e.Text = h.step.Text
		}
		if h.open != "" {
			e.Mode, e.Key, e.Text, e.Path = "open", "", h.open, ""
		}
		_ = b.Append(e)
		return &h.Refused
	}
	if r, ok := errors.AsType[*Refused](err); ok {
		_ = b.Append(batch.Event{At: d.now(), Kind: batch.KindRefused, Session: label, Reason: r.Reason, Account: r.account})
	}
	return err
}

// unsent is an error met before anything reached the session, such as a
// transcript or the batch's log that could not be read, as the refusal it
// is: nothing was done, so the action can be tried again as it was.
func unsent(err error, again string) error {
	var r *Refused
	var f *Failed
	if err == nil || errors.As(err, &r) || errors.As(err, &f) {
		return err
	}
	return &Refused{Reason: err.Error(), Next: "nothing was done; try it again: " + again}
}

// wakeFailed is an action that did what it was asked whose wake did not start.
func (d *Driver) wakeFailed(label string, err error) *Failed {
	f := &Failed{What: fmt.Sprintf("%s's wake did not start: %v", label, err), Next: "start it: " + d.run("watch", label)}
	if nw, ok := errors.AsType[*noWebhook](err); ok {
		f.Next = nw.next(d.run("watch", label))
	}
	return f
}
