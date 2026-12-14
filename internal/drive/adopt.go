package drive

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/rex"
	"github.com/qiushiyan/drive/internal/session"
	"github.com/qiushiyan/drive/internal/turn"
)

// A session changes hands by two commands, and by nothing else. Adopt brings
// one to its driver: a session drive did not open joins the batch, one its
// owner has comes back, one whose conversation runs in another block now is
// found there. Yield hands one to its owner. Neither types anything.

// AdoptOptions shape an adopt.
type AdoptOptions struct {
	Label string  // what a session that joins is called in the batch
	Goal  *string // what it sets out to do, for the owner; nil leaves the label's goal as it was
}

// Adopted is a session brought to its driver: how, and what it was told that
// its driver has not been shown.
type Adopted struct {
	Label   string
	Block   string
	Harness string // "" / "claude", "agy" or "codex"
	Account string
	Dir     string
	From    batch.Stand   // how a member stood until then; its custody is Yielded for one its owner had
	Was     string        // the block a member's conversation ran in before
	Joined  bool          // it was no member of the batch, or had been closed
	Prompts []turn.Prompt // what it was told: all of it as it joins, else what drive did not send since the last step that did
	Watched bool
	Wait    string // what to run to hear its turn end, in a batch that wakes no one
	woken   Woken
	zone    *time.Location
	now     time.Time
}

// Adopt brings the session ref names, a block or a member's label, to the
// batch's driver.
func (d *Driver) Adopt(ref string, opt AdoptOptions) (out *Adopted, err error) {
	b, err := d.Batch()
	if err != nil {
		return nil, err
	}
	again := d.adoptAgain(ref, opt)
	var goal string
	if opt.Goal != nil {
		if goal, err = goalText(*opt.Goal); err != nil {
			return nil, err
		}
	}
	evs, err := b.Events()
	if err != nil {
		return nil, unsent(err, again)
	}
	members := batch.Members(evs)
	name, block, err := d.target(members, ref)
	if err != nil {
		return nil, unsent(err, again)
	}
	if m := batch.Find(members, ref); m != nil && m.Label == ref {
		// A label names a conversation, wherever it runs now.
		if at, runs := d.runsIn(m.SID); runs {
			block = at
		}
	}
	a, err := d.take(b, name, block, "adopting "+name, toJoin)
	if err != nil {
		return nil, err
	}
	defer func() {
		if watched := a.finish(&err); out != nil {
			out.Watched = watched
		}
	}()
	known := ""
	if m := batch.Find(members, ref); m != nil && m.Block == block {
		known = m.SID
	}
	s, err := session.Locate(d.Term, d.Host, block, known)
	var unknown *session.CodexUnknown
	switch {
	case err == nil && s.ID == "" && s.Spec().PromptBeforeID:
		// A session is its conversation, and this one has none until its
		// first prompt lands.
		return nil, &Refused{Reason: fmt.Sprintf("block %s runs %s, which has taken no prompt yet, so it has no conversation to join", rex.Short(block), s.Spec().Title),
			Next: "once its owner has sent it its first prompt, adopt it: " + again}
	case err == nil && s.ID == "":
		err = session.ErrNoSession // it has not registered, so nothing says whose conversation it is
	}
	switch {
	case errors.Is(err, rex.ErrNoServer):
		return nil, serverDown(d.again())
	case errors.As(err, &unknown):
		return nil, &Refused{Reason: fmt.Sprintf("block %s runs Codex, and %v", rex.Short(block), err),
			Next: "ask the owner which conversation it is; its screen says what it works on: " + d.run("read", rex.Short(block), "--screen")}
	case gone(err):
		r := &Refused{Reason: fmt.Sprintf("block %s runs no %s session to adopt", rex.Short(block), harness.Known), Next: d.run("status") + " lists the sessions that run"}
		if m := batch.Find(members, ref); m != nil && !m.Closed {
			r.Reason, r.Next = fmt.Sprintf("%s's conversation runs nowhere", m.Label), d.goneNext(b, m, nil, err)
		}
		return nil, r
	case err != nil:
		return nil, unsent(err, again)
	}
	if e, err := d.drivenElsewhere(b, block, s.ID); err != nil {
		return nil, unsent(err, again)
	} else if e != nil {
		return nil, &Refused{Reason: fmt.Sprintf("%s is %s; only that driver acts on it", rex.Short(block), e)}
	}
	if m := conversation(members, s.ID); m != nil && !m.Closed {
		// What an earlier driver left it is settled before anyone reads it.
		if err := d.settle(b, m.Label, block); err != nil {
			return nil, unsent(err, again)
		}
	}
	f, err := s.Frontier()
	if err != nil {
		return nil, unsent(err, again)
	}
	f.Error = liveError(s, f)
	out = &Adopted{Block: block, Harness: s.HarnessName(), Account: s.Account, Dir: s.Dir, zone: b.Zone(), now: d.now()}
	err = b.Locked(func(evs []batch.Event) error {
		members := batch.Members(evs)
		e := batch.Event{At: d.now(), Kind: batch.KindAdopt, Block: block, SID: s.ID, Account: s.Account, Dir: s.Dir, Harness: harnessField(s.HarnessName())}
		m := conversation(members, s.ID)
		if refused := d.adoptable(b, members, m, s, opt, again); refused != nil {
			return refused
		}
		if m == nil {
			out.Label, out.Joined, out.Prompts = opt.Label, true, told(f, time.Time{})
		} else {
			out.Label, out.From, out.Joined = m.Label, m.Stand, m.Closed
			out.Prompts = foreign(evs, m, f)
			if m.Closed {
				out.Prompts = told(f, time.Time{})
			}
			if m.Block != block || m.Closed {
				e.Ref, out.Was = s.ID, m.Block
			}
		}
		e.Session = out.Label
		t := d.turnOf(s, f, promptAt(f))
		if t.Over {
			// What it is shown now a wake would only say again.
			e.View, e.Jobs = turn.ViewOf(out.Label, s.ID, f).String(), t.Shells+t.Orphans
		}
		rows := []batch.Event{e}
		if goal != "" {
			rows = append(rows, batch.Event{At: d.now(), Kind: batch.KindGoal, Session: out.Label, Goal: goal})
		}
		if err := b.Append(rows...); err != nil {
			return err
		}
		stays := m != nil && !m.Closed && m.Stand.Custody == batch.Parked
		// A turn that ended needs no wake, and a parked one's are stopped.
		a.touched = !stays && (!t.Over || t.Shells+t.Orphans > 0)
		return nil
	})
	if err != nil {
		return nil, unsent(err, again)
	}
	a.label = out.Label
	if out.Was != "" && out.Was != block && d.Watches != nil {
		_ = d.Watches.Stop(watchName(b, out.Was))
	}
	if !b.Meta.Wakes() {
		out.Wait = d.run("wait", out.Label)
	}
	if evs, err := b.Events(); err == nil {
		out.woken = d.sessionNow(b, batch.Members(evs), out.Label)
		if e := out.woken.Ending; e != nil {
			e.Foreign = nil // what it was told stands above, whole
		}
		if s.Spec().SupportsStages {
			if read, ok := d.summaries([]string{s.ID})[s.ID]; ok {
				out.woken.Summary = &read
			}
		}
	}
	return out, nil
}

// adoptAgain is the adopt as it was asked for.
func (d *Driver) adoptAgain(ref string, opt AdoptOptions) string {
	words := []any{"adopt", ref}
	if opt.Label != "" {
		words = append(words, "--as", opt.Label)
	}
	if opt.Goal != nil {
		words = append(words, "--goal", *opt.Goal)
	}
	return d.run(words...)
}

// adoptable refuses an adopt of s, whose conversation is m's (nil for no
// member's): one its driver has already, one that runs in two blocks, one
// given another label than it has, one with no label or a label another
// session has, or one in a block whose own session has not been closed.
func (d *Driver) adoptable(b *batch.Batch, members []*batch.Member, m *batch.Member, s *session.Session, opt AdoptOptions, again string) error {
	short := rex.Short(s.Block)
	if m != nil {
		if opt.Label != "" && opt.Label != m.Label {
			return &Refused{Reason: fmt.Sprintf("block %s runs %s's conversation, which keeps its label and its record", short, m.Label),
				Next: "bring it in as that: " + d.run("adopt", short)}
		}
		if m.Block == s.Block && !m.Closed && m.Stand.Custody != batch.Yielded {
			r := &Refused{Reason: fmt.Sprintf("%s is already in batch %s, and you have it", m.Label, b.Meta.Name), Next: "read it: " + d.run("read", m.Label)}
			if m.Stand.Custody == batch.Parked {
				r.Reason += ", parked: " + m.Stand.Why
			}
			return r
		}
		if was, err := session.Locate(d.Term, d.Host, m.Block, m.SID); m.Block != s.Block && err == nil && was.ID == s.ID {
			return &Refused{Reason: fmt.Sprintf("%s's conversation runs in two blocks, %s and %s, each writing over the other's turns", m.Label, rex.Short(m.Block), short),
				Next: "tell the owner, who opened the second; once one is closed, " + again}
		}
	} else {
		switch label := strings.TrimSpace(opt.Label); {
		case label == "" || strings.ContainsFunc(label, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '@' }):
			return &Refused{Reason: "a session that joins needs a label: one word for its work, such as search",
				Next: d.run("adopt", short, "--as", "LABEL")}
		}
		if other := batch.Find(members, opt.Label); other != nil && !other.Closed {
			r := &Refused{Reason: fmt.Sprintf("the label %s already names another conversation, in block %s", opt.Label, rex.Short(other.Block)),
				Next: "give this one a label of its own"}
			return r
		}
	}
	for _, other := range members {
		if other.Block == s.Block && !other.Closed && other.SID != s.ID {
			return &Refused{Reason: fmt.Sprintf("block %s is %s's, whose own conversation no longer runs there", short, other.Label),
				Next: fmt.Sprintf("settle %s first: %s", other.Label, d.goneNext(b, other, nil, errOther))}
		}
	}
	return nil
}

// promptAt is when a session's newest prompt came, zero for none.
func promptAt(f turn.Frontier) time.Time {
	if p := f.Newest(); p != nil {
		return p.At
	}
	return time.Time{}
}

// told is every prompt a session received after since, the queued one last.
func told(f turn.Frontier, since time.Time) []turn.Prompt {
	var out []turn.Prompt
	for _, p := range f.Prompts {
		if p.At.After(since) {
			out = append(out, p)
		}
	}
	if q := f.Queued; q != nil && q.At.After(since) {
		out = append(out, *q)
	}
	return out
}

// foreign is the prompts m's session received that drive did not send, since
// the last step drive sent reached it, or since its driver was last shown
// what it was told. A prompt drive sent is known by the row its send
// confirmed; a queued one, whose row comes later, and one an older drive
// sent, by its text. Who typed the rest the transcript does not say. A turn
// another session's message or a task's end started has no prompt.
func foreign(evs []batch.Event, m *batch.Member, f turn.Frontier) []turn.Prompt {
	ids, texts := map[string]bool{}, map[string]bool{}
	known := map[string]bool{} // intents whose prompts are known by id
	for _, e := range evs {
		if e.Session == m.Label && e.Kind == batch.KindSend && len(e.Prompts) > 0 {
			known[e.Intent] = true
			for _, id := range e.Prompts {
				ids[id] = true
			}
		}
	}
	for _, e := range evs {
		if e.Session == m.Label && e.Kind == batch.KindSendIntent && !known[e.Intent] {
			texts[strings.TrimSpace(e.Text)] = true
		}
	}
	var out []turn.Prompt
	for _, p := range told(f, m.Shown) {
		if ids[p.ID] || ids[p.First] || p.Known && texts[strings.TrimSpace(p.Text)] {
			out = nil // a step drive sent: what came before it is behind that step
			continue
		}
		out = append(out, p)
	}
	return out
}

// JoinsByAdopt refuses the --as an older drive joined a session with, giving
// the adopt that brings ref in under label.
func (d *Driver) JoinsByAdopt(ref, label string) error {
	if b, err := d.Batch(); err == nil {
		if evs, err := b.Events(); err == nil {
			if m := batch.Find(batch.Members(evs), ref); m != nil && !m.Closed {
				return &Refused{Reason: fmt.Sprintf("%s is in batch %s already, under that label", m.Label, b.Meta.Name), Next: "leave out --as and send it again"}
			}
		}
	}
	return &Refused{Reason: "a session joins a batch by adopt, which types nothing into it, and send goes to one that has joined",
		Next: "bring it in, then send on the view it prints: " + d.run("adopt", ref, "--as", label)}
}

// Yielded is a session handed to its owner.
type Yielded struct {
	Label string
	Back  string   // the adopt that takes it back
	Freed []string // the holds it took for steps that have ended, free from here
	Holds []string // the holds it still has, each with the free that hands it back
}

// Yield hands the member ref names to its owner, in their words why: its
// wake stops, and nothing is typed into it, until Adopt takes it back. It
// needs no view, as the owner may be typing into it already.
func (d *Driver) Yield(ref, why string) (out *Yielded, err error) {
	why = strings.Join(strings.Fields(why), " ")
	if why == "" {
		return nil, &Refused{Reason: "say why the owner has it, in their words; their page shows it"}
	}
	b, err := d.Batch()
	if err != nil {
		return nil, err
	}
	again := d.run("yield", ref, text(why))
	evs, err := b.Events()
	if err != nil {
		return nil, unsent(err, again)
	}
	m := batch.Find(batch.Members(evs), ref)
	if m == nil || m.Closed {
		return nil, &Refused{Reason: fmt.Sprintf("%s is no open session of batch %s, so its driver does not have it", ref, b.Meta.Name),
			Next: d.run("status") + " lists the sessions it has"}
	}
	a, err := d.take(b, m.Label, m.Block, "yielding "+m.Label, toYield)
	if err != nil {
		return nil, err
	}
	defer a.finish(&err)
	if err := d.settle(b, m.Label, m.Block); err != nil {
		return nil, unsent(err, again)
	}
	if d.Watches != nil {
		_ = d.Watches.Stop(watchName(b, m.Block))
	}
	out = &Yielded{Label: m.Label, Back: d.run("adopt", m.Label)}
	err = b.Locked(func(evs []batch.Event) error {
		members := batch.Members(evs)
		m := batch.Find(members, a.label)
		if m.Stand.Custody == batch.Yielded {
			return &Refused{Reason: fmt.Sprintf("%s's owner already has it, since %s: %s", m.Label, m.Stand.At.In(b.Zone()).Format("01-02 15:04"), m.Stand.Why)}
		}
		var rows []batch.Event
		for _, h := range batch.Holds(evs) {
			if h.Session != m.Label {
				continue
			}
			if by := d.holder(evs, members, h.Name, ""); by.held() {
				out.Holds = append(out.Holds, fmt.Sprintf("%s stays held by %s, %s; once its held work is done: %s", h.Name, m.Label, by.why(), d.run("free", h.Name, text("…"))))
				continue
			}
			out.Freed = append(out.Freed, h.Name)
			rows = append(rows, batch.Event{At: d.now(), Kind: batch.KindFree, Session: m.Label, Hold: h.Name, Intent: h.Intent,
				Reason: fmt.Sprintf("the step that took it had ended when %s went to its owner", m.Label)})
		}
		return b.Append(append(rows, batch.Event{At: d.now(), Kind: batch.KindYield, Session: m.Label, Block: m.Block, Reason: why})...)
	})
	if err != nil {
		return nil, unsent(err, again)
	}
	return out, nil
}
