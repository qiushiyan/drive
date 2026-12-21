package drive

import (
	"errors"
	"slices"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/progress"
	"github.com/qiushiyan/drive/internal/rex"
)

// Overview is the batch as its owner reads it on the page drive page serves:
// what each session sets out to do, where it stands, the pull requests it
// opened or named and their state, and what waits on the owner. What was
// read live and what the record holds stay apart, so a park says when the
// driver parked the session and why, beside what has happened since.
type Overview struct {
	askMembers   []*batch.Member // the decision list may be newer than the session cards
	recordUnread bool            // its log could not be read, so its questions are as last read
	lastRead     time.Time       // with recordUnread: when the read shown began; zero when there was none
	Batch        *batch.Meta     // nil when there is no current batch
	Zone         *time.Location
	At           time.Time    // when the reads began
	Live         string       // why the sessions were not read live; "" when they were
	Reading      bool         // with Live: a read of them is under way, so what it will say is pending rather than unknown
	Wakes        bool         // the batch wakes its driver, so a session with no wake armed goes unheard
	Asks         []*batch.Ask // questions put to the owner with no answer yet
	Groups       []Group      // the sessions, by where each stands, in the order the page shows them
	Holds        []string
	// Unheard says the batch's driver is not answering its wakes, and what
	// that holds back.
	Unheard string
	// TimersHeld are timers due and held for a driver that is not answering.
	TimersHeld []string
	// Leftovers are what closed sessions left and what becomes of each.
	Leftovers []string

	Answered []*batch.Ask  // questions the owner answered, or that stopped mattering, in the order asked
	Grants   []batch.Event // authority the owner handed over
	Notes    []batch.Event // notes on no one session: the driver's, and drive's own
	// Acted is the newest thing a driver did to a session (batch.Acted).
	// Watches and the scheduled watchdog never count, so a driver that has
	// gone reads as gone.
	Acted *batch.Event
}

// Group is sessions that stand alike. Closed is a group of its own, apart
// from any claim that a session's work is done, which no record makes.
type Group struct {
	Title string
	Cards []Card
}

// The groups, in the order the page shows them.
const (
	GroupPrompt  = "Waiting on a prompt"
	GroupNext    = "Waiting for its next step"
	GroupParked  = "Parked"
	GroupOwner   = "With you"
	GroupWorking = "Working"
	GroupUnread  = "Not read live"
	GroupClosed  = "Closed"
)

var groupOrder = []string{GroupPrompt, GroupNext, GroupOwner, GroupParked, GroupWorking, GroupUnread, GroupClosed}

// custodyGroups are the groups of the sessions that wait on something else
// than their turn: every custody but its driver's has one.
var custodyGroups = map[batch.Custody]string{batch.Parked: GroupParked, batch.Yielded: GroupOwner}

// Card is one session of the batch.
type Card struct {
	Member  *batch.Member
	Row     *Row                 // as read live; nil for a closed session, or one not read live
	Summary progress.SummaryRead // its stages and pull requests; its newest one's merge may overtake an ask about it
	PRs     []PRView             // every pull request it opened or named
	Asks    []string             // the open asks that name it
	Unread  string               // what of it could not be read
	// History is what the record holds of it for its owner, oldest first:
	// its opens, the steps sent, prompts answered, parks and close, the
	// asks put about it and their answers, the driver's notes on it, and
	// its wakes. An answer is filed under its ask's session.
	History []batch.Event
}

// PRView is a pull request a session opened or named, with its state as read.
type PRView struct {
	progress.PRRef
	PR  *progress.PR // nil when it could not be read
	Err string
}

// Overview reads the current batch, or the one --batch pins, for its owner.
func (d *Driver) Overview(live bool) (*Overview, error) {
	b, err := d.Batch()
	if errors.Is(err, batch.ErrNoBatch) {
		return &Overview{Zone: time.Local, At: d.now()}, nil
	}
	if err != nil {
		return nil, err
	}
	return d.overviewOf(b, live)
}

// overviewOf reads b's record once, then, when live is set, every open
// session, the stages and pull requests of every closed one, and the state
// of every pull request named, each once. A live read that fails leaves
// what the record holds and says what could not be read; without live,
// nothing but the record is read.
func (d *Driver) overviewOf(b *batch.Batch, live bool) (*Overview, error) {
	ov := &Overview{Batch: &b.Meta, Zone: zoneOf(b), At: d.now(), Wakes: b.Meta.Wakes()}
	evs, err := b.Events()
	if err != nil {
		return nil, err
	}
	members := batch.Members(evs)
	hearing := batch.Hearings(evs, d.now())
	if ov.Wakes {
		ov.Unheard = joinLines(unheardLine(hearing, ov.Zone), d.listenerLine(b, evs, ov.Zone, true))
	}
	ov.TimersHeld, ov.Leftovers = d.timersHeld(b, evs), d.leftoverLines(b)
	grants, asks, notes := batch.Records(evs)
	ov.Asks, ov.Answered = splitAsks(asks)
	ov.Grants = grants
	for _, n := range notes {
		if n.Session == "" {
			ov.Notes = append(ov.Notes, n)
		}
	}
	histories := map[string][]batch.Event{}
	for _, e := range evs {
		if batch.Acted(e) {
			ov.Acted = &e
		}
		if e.Kind == batch.KindAnswer || e.Kind == batch.KindRestate {
			// An answer or a restate names its ask; the ask names the session.
			for _, a := range asks {
				if a.ID == e.Ref {
					e.Session = a.Session
				}
			}
		}
		if e.Session != "" && forOwner(e) {
			histories[e.Session] = append(histories[e.Session], e)
		}
	}
	rows := map[string]*Row{}
	read := map[string]progress.SummaryRead{}
	if !live {
		ov.Live = "only the batch's record was read"
	}
	if live {
		// A Rex session that ended, as on a server restart, leaves its
		// sessions to read as gone.
		switch _, err := d.Term.Blocks(b.Meta.RexSession); {
		case errors.Is(err, rex.ErrNoServer):
			ov.Live = "the sessions could not be read: Rex's server is not running"
		case err != nil && !errors.Is(err, rex.ErrNoSession):
			ov.Live = "the sessions could not be read: " + firstLine(err.Error())
		default:
			holds := d.holdsNow(evs, members)
			ov.Holds = holdLines(holds, ov.Zone)
			open := d.memberRows(b, evs, members, nil, holds, hearing, ov.Zone)
			for i := range open {
				rows[open[i].Label] = &open[i]
			}
		}
		// A closed session's transcript outlives it, and with it what it did.
		var sids []string
		for _, m := range members {
			if !harness.Lookup(m.Harness).SupportsStages {
				continue // claude-steps reads no other CLI's transcript
			}
			if r := rows[m.Label]; r != nil {
				sids = append(sids, r.SID)
			} else if m.Closed {
				sids = append(sids, m.SID)
			}
		}
		read = d.summaries(sids)
	}

	cards := make([]Card, len(members))
	for i, m := range members {
		c := Card{Member: m, Row: rows[m.Label], History: histories[m.Label]}
		for _, a := range ov.Asks {
			if a.Session == m.Label {
				c.Asks = append(c.Asks, a.ID)
			}
		}
		sid := ""
		if r := c.Row; r != nil {
			c.Unread, sid = r.Error, r.SID
		} else if m.Closed {
			sid = m.SID
		}
		c.Summary = read[sid]
		c.PRs = views(c.Summary.PRs)
		if err := c.Summary.Err; err != nil {
			c.Unread = "its stages and pull requests (" + firstLine(err.Error()) + ")"
		}
		cards[i] = c
	}
	if live {
		var refs []progress.PRRef
		for _, c := range cards {
			for _, p := range c.PRs {
				refs = append(refs, p.PRRef)
			}
		}
		states := d.prStates(refs)
		for i := range cards {
			for j, p := range cards[i].PRs {
				if s, ok := states[keyOf(p.PRRef)]; ok {
					cards[i].PRs[j].PR, cards[i].PRs[j].Err = s.read()
				}
			}
		}
	}
	ov.Groups = grouped(cards)
	return ov, nil
}

// forOwner says e belongs in a session's history as its owner reads it.
// What only a driver acts on stays out: intents, watches armed and stopped,
// posts under way and refusals.
func forOwner(e batch.Event) bool {
	switch e.Kind {
	case batch.KindOpen:
		return e.SID != "" // the open that started its Claude Code, not the block opening
	case batch.KindSend:
		return e.Outcome != ""
	case batch.KindAdopt, batch.KindRespond, batch.KindPark, batch.KindYield, batch.KindClose, batch.KindAsk, batch.KindAnswer, batch.KindRestate,
		batch.KindNote, batch.KindWake, batch.KindFailure, batch.KindGoal:
		return true
	}
	return false
}

func views(refs []progress.PRRef) []PRView {
	var out []PRView
	for _, ref := range refs {
		out = append(out, PRView{PRRef: ref})
	}
	return out
}

// grouped puts each card in the group of where it stands: open sessions in
// the order they joined, closed ones newest first.
func grouped(cards []Card) []Group {
	by := map[string][]Card{}
	for _, c := range cards {
		by[groupOf(c)] = append(by[groupOf(c)], c)
	}
	slices.SortStableFunc(by[GroupClosed], func(a, b Card) int { return b.Member.ClosedAt.Compare(a.Member.ClosedAt) })
	var out []Group
	for _, title := range groupOrder {
		if len(by[title]) > 0 {
			out = append(out, Group{Title: title, Cards: by[title]})
		}
	}
	return out
}

// groupOf is where a card stands. Who it waits on is the record's, so it
// holds whether or not the session was read live.
func groupOf(c Card) string {
	r := c.Row
	read := r != nil && r.Error == ""
	switch {
	case c.Member.Closed:
		return GroupClosed
	case c.Member.Stand.Acts() && read && r.State.onPrompt():
		return GroupPrompt // its owner's own prompt is theirs to see
	case custodyGroups[c.Member.Stand.Custody] != "":
		return custodyGroups[c.Member.Stand.Custody]
	case !read:
		return GroupUnread
	case r.State == Working:
		return GroupWorking
	}
	return GroupNext
}
