package drive

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"html/template"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/progress"
)

// What the page prints, for the owner on a phone: the words are theirs, not
// a driver's. Every fact is in the view below, worded in Go, so the
// template lays it out and the script only moves between batches and says
// when the open questions changed.

type pageView struct {
	Quiet   string // what the activity filter left off the page
	Title   string
	Read    string // when the page's batches were read
	Reading bool   // a batch's live read is under way: the script fetches the parts that wait on it
	Several bool   // several batches, each a tab, with All beside them
	Tabs    []tabView
	Asks    []askView  // every open ask of every batch shown that waits on the owner, each once
	Replied []askView  // the open asks the owner replied to, which wait on their drivers
	Key     string     // decisionKey of the questions shown, which a visible page compares
	Waiting []waitView // the sessions waiting on their driver, every batch's
	NoWait  string     // what to say with none
	Batches []batchView
	Empty   string // what to say when there is nothing to show
	// Write says this reader may answer here: some ask carries a form.
	Write    bool
	Posted   bool          // drawn in answer to a submission, so a reload asks for the page afresh
	Outcomes []outcomeView // what came of a submission, a line per batch
}

// PageForm is what the page draws for a reader who may answer on it: the
// fields of a submission that was refused, kept as written, and what came
// of it. A nil form draws the page read-only.
type PageForm struct {
	Posted   bool
	Values   map[string]PageAnswer // by field name, as askForm names it
	Outcomes []outcomeView
}

// outcomeView is what came of one batch's part of a submission.
type outcomeView struct {
	OK   bool
	Text string
}

// askForm is one ask's fields in the page's form. Name is its batch and id,
// which every field of it carries; Version is what the reader was shown,
// which the submission is checked against: when the ask last stood, and the
// reply that stood for it.
type askForm struct {
	Name         string
	ID           string
	Version      string
	Words        string
	Recommended  bool
	CanRecommend bool
	Amend        bool // a reply stands, so the fields sit folded under it
}

// fieldName names an ask's form fields: every batch numbers its asks from A1.
func fieldName(batchName, ask string) string { return batchName + "/" + ask }

// askVersion is what a form field says its reader was shown of an ask.
func askVersion(a *batch.Ask) string {
	v := strconv.FormatInt(a.Stood().UnixNano(), 10)
	if a.Said != nil {
		v += "." + a.Said.Reply
	}
	return v
}

// tabView is a batch's tab, or All's.
type tabView struct {
	Anchor string // the batch's name, or "all"
	Name   string
	Sub    string
	Asks   int  // its open asks
	Unread bool // it was not read live
	Segs   []segView
}

// segView is how many sessions stand in one place, for the bar.
type segView struct {
	Kind  string // the state it is coloured as
	N     int
	Title string
}

type healthView struct {
	Title, Value, Sub string
	Alert             bool // something the owner should look at
}

// batchView is one batch's section of the page.
type batchView struct {
	Name    string // also its anchor
	Sub     string // its driver, its Rex session and when it started
	Started string
	Asks    int    // its open asks that wait on the owner
	Driver  string // who drives it, and how they hear
	Rex     string // the Rex session its sessions open in
	Live    string // why it was not read live, "" while that read runs
	Health  []healthView
	Vitals  []healthView // Health as the batch's own header shows it
	Segs    []segView
	Open    []groupView // the sessions still open, which its Now shows
	Closed  []stripView // the rest of its sessions, a line each on its Record
	Quiet   string      // what Now says with no session open
	Decided []decisionView
	Grants  []grantView
	Notes   []entryView // notes on no one session, the driver's and drive's own, newest first
	Holds   []string    // what holds the batch's work back now, a timer held for its driver included
	Left    []string    // what closed sessions left, folded away since none of it asks for anything
}

// grantView is authority the owner handed over, beside the words they gave
// it in.
type grantView struct {
	ID, At, Scope, Source string
}

type groupView struct {
	Title  string
	Kind   string
	Strips []stripView
}

// stripView is one session: a summary that always shows, the rest once
// opened.
type stripView struct {
	Anchor  string // the batch's name and the label, so a link names one session on a page of several batches
	Href    template.URL
	Label   string
	Kind    string // the state it is coloured as: next, work, park, alert, done
	State   string
	For     string
	Stage   string
	StageAt string
	Why     string   // a park's reason, in the driver's words then
	Since   []string // what happened after the park
	Goal    string
	Asks    []askLink // the open asks that name it, each linking to its question
	Owes    *askLink  // those that wait on the owner, as one badge for a line
	PRs     []link    // the pull requests it opened
	Chips   []string
	Alerts  []string // what keeps it from being heard or read, on its summary
	Facts   []factView
	Labels  []labelView
	Steps   []string    // what its transcript shows of each stage, as its driver's wake says it
	History []entryView // the newest of its record, newest first
	Earlier []entryView // the rest
}

type askLink struct {
	ID      string
	Href    template.URL
	Replied bool // the owner replied, so it waits on the driver
}

type factView struct {
	Title string
	Text  string
	Links []link // pull requests, after the text
	Error bool   // what could not be read
}

type link struct {
	Text  string
	URL   string
	State string
	Kind  string // merged, open, failing or closed
}

// labelView is one stage: when the session's step under it was taken, a
// dated fact and no verdict.
type labelView struct {
	Name, Age  string
	On, Newest bool
}

// entryView is one thing the record holds.
type entryView struct {
	When string
	Kind string
	Head string
	Text string
	Note bool // the driver's own words, set apart
}

// decisionView is a question the owner answered, or one that stopped
// mattering, where its link still lands.
type decisionView struct {
	Anchor   string
	ID       string
	Session  string
	Card     template.URL // its session's card; "" for the whole batch
	Question string
	Took     string
	Kind     string
	Said     string
	At       string // when it was answered, as its line shows it
	When     string // asked, answered and how long between
}

type askView struct {
	ID             string
	Anchor         string       // the batch's name and the ask's, since every batch numbers its asks from A1
	Href           template.URL // the link to it
	Batch          string       // the batch it was asked in, which the page's tabs show it under
	BatchTitle     string       // named when the page shows several
	Session        string       // the session it holds, whose card it links to; "" for the whole batch
	Card           template.URL // the link to that card
	Asked          string
	Goal           string
	Question       string
	Text           questionView // Question, laid out to be read
	Recommendation string
	IfUnanswered   string
	Since          []string // what happened to its session after it was asked or restated
	Receipt        string   // where the owner's standing reply is, "" with none
	Said           string   // that reply's words, shown only to a reader who may answer
	Form           *askForm // nil for a reader who may not answer, or a batch no listener reads
}

// questionView is a question as the page sets it: its opening sentence, what
// follows, and the options it numbers, each on a line of its own.
type questionView struct {
	Lead, Rest string
	Options    []optionView
}

type optionView struct{ Key, Text string }

// waitView is a session waiting on its driver, as All lists it beside
// every other batch's.
type waitView struct {
	Href  template.URL
	Label string
	Batch string
	Kind  string
	State string
	Goal  string
}

// href links to an anchor on the page. The anchor's slash stays a slash:
// a batch's name and a label hold none, and a driver writes the link.
func href(anchor string) template.URL { return template.URL("#" + anchor) }

// Anchor is where a session's card is on the page: the batch's name, a
// slash and the session's label, such as 2026-10-27/ON.
func Anchor(batchName, label string) string { return batchName + "/" + label }

// The history a strip shows before the rest folds away.
const historyShown = 12

// HTML is the page of one batch, as of now.
func (ov *Overview) HTML(now time.Time) []byte { return PageHTML([]*Overview{ov}, now) }

// PageHTML is the page of the batches ovs read, as of now: the questions
// waiting on the owner from every batch first, then each batch's sessions,
// each batch a tab when there are several. An Overview with no batch is a
// page with nothing to show.
func PageHTML(ovs []*Overview, now time.Time) []byte {
	return pageHTML(ovs, now, 0, nil)
}

func (v *pageView) questions(ovs []*Overview, now time.Time, form *PageForm) []*Overview {
	var shown []*Overview
	for _, ov := range ovs {
		if ov.Batch != nil {
			shown = append(shown, ov)
		}
	}
	v.Several = len(shown) > 1
	v.Key = decisionKey(shown)
	for _, ov := range shown {
		for _, a := range ov.Asks {
			av := askOf(ov, a, now)
			if r := a.Said; r != nil {
				av.Receipt = "Replied " + when(r.At, now, ov.Zone) + " · waiting for the driver's listener"
				if !r.Read.IsZero() {
					av.Receipt = "Replied " + when(r.At, now, ov.Zone) + " · read by the driver's listener " + when(r.Read, now, ov.Zone) + ", not settled yet"
				}
			}
			if form != nil && ov.Batch.Wake == batch.WakeSession && !ov.recordUnread {
				f := &askForm{Name: fieldName(ov.Batch.Name, a.ID), ID: a.ID, Version: askVersion(a), CanRecommend: a.Recommendation != "", Amend: a.Said != nil}
				if kept, ok := form.Values[f.Name]; ok {
					f.Words, f.Recommended, f.Amend = kept.Words, kept.Recommended && f.CanRecommend, false
				}
				if a.Said != nil {
					av.Said = saidWords(a.Said.Said)
				}
				av.Form, v.Write = f, true
			}
			if v.Several {
				av.BatchTitle = ov.Batch.Name
			}
			if a.Said != nil {
				v.Replied = append(v.Replied, av)
			} else {
				v.Asks = append(v.Asks, av)
			}
		}
	}
	return shown
}

// decisionKey names the open questions of the batches shown, each by where
// it waits and when it last stood, so a visible page can tell they changed
// without being drawn again: the page's own words, such as "asked 3m ago",
// change every minute with nothing new to read.
func decisionKey(ovs []*Overview) string {
	h := sha256.New()
	for _, ov := range ovs {
		if ov.Batch == nil {
			continue
		}
		for _, a := range ov.Asks {
			fmt.Fprintf(h, "%s\x00%s\x00%s\x00%d", ov.Batch.Name, a.ID, a.Session, a.Stood().UnixNano())
			if r := a.Said; r != nil {
				fmt.Fprintf(h, "\x00%s\x00%d", r.Reply, r.Read.UnixNano()) // a reply, and its listener's take
			}
			h.Write([]byte("\n"))
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

func pageHTML(ovs []*Overview, now time.Time, quiet int, form *PageForm) []byte {
	v := pageView{Title: "drive"}
	if form != nil {
		v.Posted, v.Outcomes = form.Posted, form.Outcomes
	}
	if quiet == 1 {
		v.Quiet = "1 live batch hidden after five quiet days."
	} else if quiet > 1 {
		v.Quiet = fmt.Sprintf("%d live batches hidden after five quiet days.", quiet)
	}
	shown := v.questions(ovs, now, form)
	switch len(shown) {
	case 0:
		v.Empty = "No recent live batches."
	case 1:
		v.Title = "drive · " + shown[0].Batch.Name
	}
	if len(ovs) > 0 {
		first := ovs[0]
		for _, ov := range ovs {
			if ov.At.Before(first.At) {
				first = ov
			}
		}
		v.Read = "Sessions read at " + first.At.In(first.Zone).Format("15:04:05")
	}
	unread := 0
	for _, ov := range shown {
		v.Reading = v.Reading || ov.Reading
		if ov.Live != "" {
			unread++
		}
		bv := batchOf(ov, now)
		for _, g := range bv.Open {
			if g.Title != GroupPrompt && g.Title != GroupNext {
				continue
			}
			for _, s := range g.Strips {
				v.Waiting = append(v.Waiting, waitView{Href: href(s.Anchor), Label: s.Label, Batch: bv.Name, Kind: s.Kind,
					State: strings.TrimSpace(s.State + " " + s.For), Goal: s.Goal})
			}
		}
		v.Tabs = append(v.Tabs, tabView{Anchor: bv.Name, Name: bv.Name, Sub: tabSub(ov.Batch), Asks: bv.Asks, Unread: ov.Live != "" && !ov.Reading, Segs: bv.Segs})
		v.Batches = append(v.Batches, bv)
	}
	// None listed is none only once every batch was read.
	switch {
	case v.Reading:
		v.Read, v.NoWait = "Reading the sessions…", "Reading where each session stands…"
	case unread > 0:
		v.NoWait = "None found, with " + plural(unread, "batch") + " not read live."
	default:
		v.NoWait = "No session waits on its driver."
	}
	if v.Several {
		all := tabView{Anchor: "all", Name: "All", Sub: fmt.Sprintf("%d live batches, and what waits in each", len(shown))}
		for _, t := range v.Tabs {
			all.Asks += t.Asks
		}
		v.Tabs = append([]tabView{all}, v.Tabs...)
	}
	var out bytes.Buffer
	if err := pageTemplate.Execute(&out, v); err != nil {
		return []byte("the page did not render: " + template.HTMLEscapeString(err.Error()))
	}
	return out.Bytes()
}

// waitingOnOwner counts the open asks the owner has not replied to: one
// they replied to waits on its driver.
func waitingOnOwner(asks []*batch.Ask) int {
	n := 0
	for _, a := range asks {
		if a.Said == nil {
			n++
		}
	}
	return n
}

// tabSub is what a batch's name leaves out: who drives it, and the Rex
// session its sessions open in. An older drive recorded a Rex session by its
// id, which names nothing.
func tabSub(m *batch.Meta) string {
	var parts []string
	if d := batch.DriverOf(*m); d != "" {
		parts = append(parts, d)
	}
	if l := m.RexSession; l != "" && !strings.HasPrefix(l, "session:") && !slices.Contains(parts, l) {
		parts = append(parts, l)
	}
	return strings.Join(parts, " · ")
}

func askOf(ov *Overview, a *batch.Ask, now time.Time) askView {
	name := ov.Batch.Name
	av := askView{ID: a.ID, Anchor: name + "/ask-" + a.ID, Batch: name, Session: a.Session, Asked: "asked " + when(a.At, now, ov.Zone),
		Question: a.Question, Text: questionOf(a.Question), Recommendation: a.Recommendation, IfUnanswered: a.IfUnanswered}
	av.Href = href(av.Anchor)
	if a.Ref != "" {
		av.Asked += ", replaces " + a.Ref
	}
	if a.Restated != nil {
		av.Asked += ", restated " + when(a.Restated.At, now, ov.Zone)
	}
	if a.Session != "" {
		m := batch.Find(ov.askMembers, a.Session)
		card := Card{Member: m}
		for _, g := range ov.Groups {
			for _, c := range g.Cards {
				if c.Member.Label == a.Session && (m == nil || m.SID == c.Member.SID && m.Block == c.Member.Block) {
					av.Card = href(Anchor(name, a.Session))
					card = c
					if m != nil {
						card.Member = m
					}
				}
			}
		}
		if card.Member != nil {
			av.Goal = card.Member.Goal
			av.Since = sinceTheAsk(ov, a, card, now)
		}
	}
	return av
}

// sinceTheAsk is what the record and the read show happened to an ask's
// session after the ask was asked or restated: its close, and its newest
// pull request's merge. The ask stays in the words it was written in, so
// the owner can tell one that still waits on something from one that does
// not.
func sinceTheAsk(ov *Overview, a *batch.Ask, c Card, now time.Time) []string {
	var pr *progress.PR
	if ref := c.Summary.PR; ref != nil {
		for _, p := range c.PRs {
			if keyOf(p.PRRef) == keyOf(*ref) {
				pr = p.PR
			}
		}
	}
	o := overtakenOf(a, c.Member, c.Summary.PR, pr)
	if o.None() {
		return nil
	}
	at := func(t time.Time) string { return when(t, now, ov.Zone) }
	var out []string
	if !o.Closed.IsZero() {
		out = append(out, "Since it was "+stoodWord(a)+": "+a.Session+" closed "+at(o.Closed)+".")
	}
	if o.PR != nil {
		out = append(out, "Since it was "+stoodWord(a)+": "+prName(*o.PR)+" merged "+at(o.MergedAt)+".")
	}
	return out
}

func batchOf(ov *Overview, now time.Time) batchView {
	m := ov.Batch
	started := pageClock(m.Started, now, ov.Zone)
	bv := batchView{Name: m.Name, Sub: "started " + started, Started: "Started " + started, Asks: waitingOnOwner(ov.Asks), Holds: slices.Concat(ov.Holds, ov.TimersHeld), Left: ov.Leftovers}
	if sub := tabSub(m); sub != "" {
		bv.Sub = sub + " · " + bv.Sub
	}
	driver := batch.DriverOf(*m)
	switch {
	case driver != "" && m.Wake == batch.WakeSession:
		bv.Driver = "Driven by " + driver + ", a Claude Code session"
	case driver != "" && ov.Wakes:
		bv.Driver = "Driven by " + driver + ", woken by webhook"
	case driver != "":
		bv.Driver = "Driven by " + driver + ", which waits itself"
	case ov.Wakes:
		bv.Driver = "Its driver is woken by webhook"
	}
	if l := m.RexSession; l != "" && !strings.HasPrefix(l, "session:") {
		bv.Rex = l
	}
	switch {
	case ov.Reading: // each part that waits says so where it stands
	case !ov.lastRead.IsZero():
		bv.Live = "Not read live: " + ov.Live + ". What follows is its last read, from " + ov.lastRead.In(ov.Zone).Format("15:04:05") + "."
	case ov.Live != "":
		bv.Live = "Not read live: " + ov.Live + ". What follows is what the batch's record holds."
	}
	bv.Health = healthOf(ov, now)
	for _, h := range bv.Health {
		// The questions and the decisions are on the page themselves.
		if h.Title != decisionsTitle || h.Alert {
			bv.Vitals = append(bv.Vitals, h)
		}
	}
	for _, g := range ov.Groups {
		title := g.Title
		if title == GroupUnread && ov.Reading {
			title = groupReading
		}
		bv.Segs = append(bv.Segs, segView{Kind: groupKind(title), N: len(g.Cards), Title: strings.ToLower(title[:1]) + title[1:]})
		gv := groupView{Title: title, Kind: groupKind(title)}
		for _, c := range g.Cards {
			gv.Strips = append(gv.Strips, stripOf(ov, c, title, now))
		}
		if g.Title == GroupClosed {
			bv.Closed = gv.Strips
			continue
		}
		bv.Open = append(bv.Open, gv)
	}
	switch {
	case len(ov.Groups) == 0:
		bv.Quiet = "No session has joined the batch yet."
	case len(bv.Open) == 0:
		bv.Quiet = "No session is open. Its record holds " + plural(len(bv.Closed), "closed session") + "."
	}
	answered := slices.Clone(ov.Answered)
	slices.SortStableFunc(answered, func(a, b *batch.Ask) int { return b.Answer.At.Compare(a.Answer.At) })
	for _, a := range answered {
		d := decisionView{Anchor: m.Name + "/ask-" + a.ID, ID: a.ID, Session: a.Session, Question: a.Question, Said: a.Answer.Source, At: pageClock(a.Answer.At, now, ov.Zone),
			When: fmt.Sprintf("asked %s, answered %s, %s later", pageClock(a.At, now, ov.Zone), pageClock(a.Answer.At, now, ov.Zone), ago(a.Answer.At.Sub(a.At)))}
		d.Took, d.Kind = answerTook(a.Answer)
		if a.Session != "" {
			d.Card = href(Anchor(m.Name, a.Session))
		} else {
			d.Session = "the whole batch"
		}
		bv.Decided = append(bv.Decided, d)
	}
	for _, g := range ov.Grants {
		bv.Grants = append(bv.Grants, grantView{ID: g.ID, At: pageClock(g.At, now, ov.Zone), Scope: g.Scope, Source: g.Source})
	}
	for _, n := range slices.Backward(ov.Notes) {
		bv.Notes = append(bv.Notes, entryOf(n, nil, now, ov.Zone))
	}
	return bv
}

// groupReading is GroupUnread while the read that will place its sessions
// runs.
const groupReading = "Reading where each stands"

// groupKind is the state a group's sessions are coloured as.
func groupKind(title string) string {
	switch title {
	case GroupParked:
		return "park"
	case GroupOwner:
		return "you"
	case GroupWorking:
		return "work"
	case GroupUnread:
		return "alert"
	case GroupClosed:
		return "done"
	case groupReading:
		return "read"
	}
	return "next"
}

// healthOf is the batch at a glance: whether its driver acts, whether it
// hears, what has merged, and what the owner has decided. What was not
// read says so, rather than reading as none.
func healthOf(ov *Overview, now time.Time) []healthView {
	var out []healthView
	notRead, why := "Not read", "the sessions' steps were not read"
	if ov.Reading {
		notRead, why = "Reading…", ""
	}
	acted := healthView{Title: "Driver acted", Value: "Not yet", Sub: "no step sent, open or park"}
	if e := ov.Acted; e != nil {
		acted.Value = pageClock(e.At, now, ov.Zone)
		acted.Sub = ago(now.Sub(e.At)) + " ago, " + actedWords(*e)
	}
	out = append(out, acted)

	var cards []Card
	for _, g := range ov.Groups {
		cards = append(cards, g.Cards...)
	}
	if ov.Wakes {
		wakes := healthView{Title: "Wakes", Value: notRead}
		if ov.Live == "" {
			var open, armed, parked, yours, woken, unread int
			for _, c := range cards {
				m, r := c.Member, c.Row
				switch {
				case m.Closed:
				case m.Stand.Custody == batch.Yielded:
					yours++
				case m.Stand.Custody == batch.Parked:
					parked++
				case r == nil || r.Error != "":
					unread++
				default:
					open++
					if r.Armed {
						armed++
					}
					if r.Unhandled {
						woken++
					}
				}
			}
			switch {
			case open > 0:
				wakes.Value = fmt.Sprintf("%d of %d armed", armed, open)
			case unread > 0:
				wakes.Value = "Not read"
			default:
				wakes.Value = "None needed"
			}
			var sub []string
			if woken > 0 {
				sub = append(sub, fmt.Sprintf("%d woken with nothing done since", woken))
				wakes.Alert = true
			}
			if armed < open {
				wakes.Alert = true
			}
			if unread > 0 {
				sub = append(sub, fmt.Sprintf("%d not read", unread))
				wakes.Alert = true
			}
			if parked > 0 {
				sub = append(sub, fmt.Sprintf("%d parked, which arm none", parked))
			}
			if yours > 0 {
				sub = append(sub, fmt.Sprintf("%d with you, which wake no one", yours))
			}
			if len(sub) == 0 && armed < open {
				sub = append(sub, "the rest would wake no one")
			}
			wakes.Sub = strings.Join(sub, ", ")
		}
		if ov.Unheard != "" {
			wakes.Value, wakes.Sub, wakes.Alert = "Not answered", ov.Unheard, true
		}
		out = append(out, wakes)
	}

	prs := healthView{Title: "Pull requests", Value: notRead, Sub: why}
	if ov.Live == "" {
		seen := map[prKey]bool{}
		var merged, open, closed, unread, failing int
		stepsUnread := 0
		for _, c := range cards {
			if c.Unread != "" {
				stepsUnread++
			}
			for _, p := range c.PRs {
				if seen[keyOf(p.PRRef)] {
					continue
				}
				seen[keyOf(p.PRRef)] = true
				switch {
				case p.PR == nil:
					unread++
				case p.PR.State == "MERGED":
					merged++
				case p.PR.State == "CLOSED":
					closed++
				default:
					open++
					if p.PR.Failed > 0 {
						failing++
					}
				}
			}
		}
		var parts []string
		for _, n := range []struct {
			n    int
			word string
		}{{merged, "merged"}, {open, "open"}, {closed, "closed"}, {unread, "not read"}} {
			if n.n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", n.n, n.word))
			}
		}
		var sub []string
		switch {
		case len(parts) > 0:
			prs.Value = strings.Join(parts, ", ")
		case stepsUnread > 0:
			prs.Value = "None found"
		default:
			prs.Value, sub = "None yet", []string{"no session has named one"}
		}
		if failing > 0 {
			sub, prs.Alert = append(sub, fmt.Sprintf("%d open with failing checks", failing)), true
		}
		if stepsUnread > 0 {
			sub = append(sub, plural(stepsUnread, "session")+" whose steps were not read")
		}
		prs.Sub = strings.Join(sub, ", ")
	}
	return append(out, prs, decisionHealth(ov))
}

const decisionsTitle = "Your decisions"

func decisionHealth(ov *Overview) healthView {
	decided := healthView{Title: decisionsTitle, Value: "None asked yet"}
	if ov.recordUnread {
		decided.Value, decided.Alert = "Not read now", true
		decided.Sub = "the record could not be read, so its questions are as last read"
		return decided
	}
	took := map[string]int{}
	for _, a := range ov.Answered {
		took[a.Answer.Took]++
	}
	owner := len(ov.Answered) - took["moot"]
	if len(ov.Answered)+len(ov.Asks) > 0 {
		decided.Value = fmt.Sprintf("%d answered", owner)
		var sub []string
		for _, t := range []struct{ key, word string }{{"recommended", "as recommended"}, {"amended", "amended"}, {"delegated", "handed on"}, {"moot", "recorded moot"}} {
			if took[t.key] > 0 {
				sub = append(sub, fmt.Sprintf("%d %s", took[t.key], t.word))
			}
		}
		waiting := waitingOnOwner(ov.Asks)
		if waiting > 0 {
			sub = append(sub, fmt.Sprintf("%d waiting on you", waiting))
		}
		if replied := len(ov.Asks) - waiting; replied > 0 {
			sub = append(sub, fmt.Sprintf("%d replied, not settled yet", replied))
		}
		decided.Sub = strings.Join(sub, ", ")
	}
	return decided
}

// actedWords is what a driver did, in a few words.
func actedWords(e batch.Event) string {
	switch e.Kind {
	case batch.KindSend:
		return "a step to " + e.Session
	case batch.KindRespond:
		return e.Session + "'s prompt answered"
	case batch.KindOpen:
		return e.Session + " opened"
	case batch.KindAdopt:
		return e.Session + " brought in"
	case batch.KindPark:
		return e.Session + " parked"
	case batch.KindYield:
		return e.Session + " handed to you"
	case batch.KindClose:
		return e.Session + " closed"
	case batch.KindWatch:
		return "a timer set"
	}
	return e.Kind
}

// answerTook is how an answer was taken, and the state it is coloured as.
// A question that stopped mattering is no decision of the owner's.
func answerTook(e *batch.Event) (string, string) {
	words, kind := "Answered", "work"
	switch e.Took {
	case "recommended":
		words = "As recommended"
	case "amended":
		words, kind = "Amended", "you"
	case "delegated":
		words, kind = "Handed to a fresh model", "next"
	case "moot":
		words, kind = "Recorded moot", "done"
	}
	if e.Explained {
		words += ", once explained"
	}
	return words, kind
}

func stripOf(ov *Overview, c Card, group string, now time.Time) stripView {
	at := func(t time.Time) string { return when(t, now, ov.Zone) }
	m, r := c.Member, c.Row
	read := r != nil && r.Error == ""
	s := stripView{Anchor: Anchor(ov.Batch.Name, m.Label), Label: m.Label, Kind: groupKind(group), Goal: m.Goal}
	s.Href = href(s.Anchor)
	if read && r.State.failed() {
		s.Kind = "alert"
	}
	switch {
	case m.Closed:
		s.State, s.For = "Closed", at(m.ClosedAt)
	case m.Stand.Custody == batch.Yielded:
		s.State, s.For = "With you", at(m.Stand.At)
	case read && r.State.onPrompt():
		s.State, s.For = stateWords(r.State), "for "+ago(r.For)
	case m.Stand.Custody == batch.Parked:
		s.State, s.For = "Parked", at(m.Stand.At)
	case read:
		s.State, s.For = stateWords(r.State), "for "+ago(r.For)
	case ov.Reading:
		s.State = "Reading…"
	default:
		s.State = "Not read live"
	}
	if m.Stand.Custody == batch.Yielded && !m.Closed {
		s.Why = m.Stand.Why
		s.Facts = append(s.Facts, factView{Title: "With you", Text: "Yours since " + at(m.Stand.At) + ": its driver sends it nothing and hears none of its turns until you give it back."})
	}
	if m.Stand.Custody == batch.Parked && !m.Closed {
		s.Why = m.Stand.Why
		s.Since = sinceThePark(ov, c, now)
		if read {
			s.Chips = append(s.Chips, strings.ToLower(stateWords(r.State))+" for "+ago(r.For))
		}
	}
	stage, staged := stageNow(c.Summary.Summary)
	if staged {
		s.Stage, s.StageAt = stage.cell(), pageClock(stage.Step.At, now, ov.Zone)
	}
	owed := 0
	for _, a := range ov.Asks {
		if a.Session == m.Label {
			s.Asks = append(s.Asks, askLink{ID: a.ID, Href: href(ov.Batch.Name + "/ask-" + a.ID), Replied: a.Said != nil})
		}
	}

	for _, l := range s.Asks {
		switch {
		case l.Replied:
		case s.Owes == nil:
			s.Owes = &askLink{ID: l.ID, Href: l.Href}
			owed = 1
		default:
			owed++
			s.Owes.ID = plural(owed, "question")
		}
	}

	var opened, named []link
	for _, p := range c.PRs {
		l := link{Text: prName(p.PRRef), URL: p.URL, State: prWords(p), Kind: prKind(p)}
		if p.Opened {
			opened = append(opened, l)
		} else {
			named = append(named, l)
		}
	}
	s.PRs = opened
	if ov.Reading && s.Kind != groupKind(groupReading) {
		s.Chips = append(s.Chips, "reading its pull requests…") // its state is the record's, and stands
	}
	if read && len(r.Jobs) > 0 && !m.Closed {
		s.Chips = append(s.Chips, plural(len(r.Jobs), "job")+" running")
	}
	if e := m.LastSend; e != nil {
		s.Chips = append(s.Chips, "sent "+pageClock(e.At, now, ov.Zone)+": "+clip(sentWords(*e), 48))
	}

	if len(opened) > 0 {
		s.Facts = append(s.Facts, factView{Title: "Opened", Text: "Pull requests it opened:", Links: opened})
	}
	if len(named) > 0 {
		s.Facts = append(s.Facts, factView{Title: "Named", Text: "Pull requests it named:", Links: named})
	}
	if e := m.LastSend; e != nil {
		s.Facts = append(s.Facts, factView{Title: "Last step", Text: "Sent " + at(e.At) + ": " + sentWords(*e) + delivered(e.Outcome)})
	}
	if branch := c.Summary.Branch; branch != "" {
		s.Facts = append(s.Facts, factView{Title: "Branch", Text: branch})
	}
	if seen := commitsSeen(c.Summary.Summary, ov.Zone, now); seen != "" {
		s.Facts = append(s.Facts, factView{Title: "Commits", Text: seen})
	}
	if m.Dir != "" {
		s.Facts = append(s.Facts, factView{Title: "Directory", Text: tilde(m.Dir)})
	}
	if m.Stand.Custody == batch.Parked && !m.Closed {
		says := "Parked by the driver " + at(m.Stand.At) + ". A parked session arms no wake until its next step."
		if !m.Stand.Until.IsZero() {
			says = "Parked by the driver " + at(m.Stand.At) + ", to be looked at again " + at(m.Stand.Until) + ". A parked session arms no wake until its next step."
		}
		s.Facts = append(s.Facts, factView{Title: "Parked", Text: says})
	}
	if read && !m.Closed {
		if len(r.Jobs) > 0 {
			s.Facts = append(s.Facts, factView{Title: "Jobs", Text: plural(len(r.Jobs), "background job") + " running"})
		}
		// Whether the driver will hear of it: a wake nobody acted on, one
		// that should have come and has not, or none at all.
		told, _ := m.Wake.Told()
		switch kind := r.Wake.kind; {
		case kind == wakeUnhandled && told.Shown:
			s.Facts = append(s.Facts, factView{Title: "Wake", Text: "The driver took it over " + at(told.At) + " and has done nothing since."})
		case kind == wakeUnhandled:
			s.Facts = append(s.Facts, factView{Title: "Wake", Text: "The driver was woken " + at(told.At) + " and has done nothing since.", Error: true})
			s.Alerts = append(s.Alerts, "woken "+pageClock(told.At, now, ov.Zone)+", nothing done since")
		case !ov.Wakes || kind == wakeParked || kind == wakeYielded:
		case kind == wakeJobHeld:
			s.Facts = append(s.Facts, factView{Title: "Wake", Text: "Armed: " + r.HoldWhy + ", so its driver hears when that turn ends, or " + at(r.HoldsUntil) + " at the latest."})
		case kind == wakeArmed, kind == wakeStalled:
			s.Facts = append(s.Facts, factView{Title: "Wake", Text: "Armed: its driver hears when its turn ends."})
		case kind == wakePosting:
		case kind == wakeStuck:
			s.Facts = append(s.Facts, factView{Title: "Wake", Text: "Its wake is armed but has not come since its turn ended, so the driver may not have heard.", Error: true})
			s.Alerts = append(s.Alerts, "its wake has not come")
		default:
			s.Facts = append(s.Facts, factView{Title: "Wake", Text: "No wake is armed for it, so the driver is not told when it needs its next step.", Error: true})
			s.Alerts = append(s.Alerts, "no wake armed")
		}
	}
	if c.Unread != "" {
		s.Facts = append(s.Facts, factView{Title: "Not read", Text: "Not read: " + c.Unread, Error: true})
		if r == nil || r.Error == "" { // a session that could not be read at all says so in its state
			s.Alerts = append(s.Alerts, "stages and pull requests not read")
		}
	}

	for _, st := range c.Summary.Stages {
		lv := labelView{Name: st.Name, Age: "·", Newest: staged && st.Name == stage.Stage}
		if n, ok := newestStep(st); ok {
			lv.On, lv.Age = true, ago(now.Sub(n.Step.At))
		}
		s.Labels = append(s.Labels, lv)
	}
	// Its pull requests are links above, and the track shows the rest as bare.
	s.Steps, _ = stageLines(c.Summary.Summary, ov.Zone, now)
	s.Steps = append(s.Steps, c.Summary.Lacks...)

	// The batch's asks, for an answer or a move to name its question: an ask
	// that moved here was put about the session that held the change before.
	asks := map[string]*batch.Event{}
	for _, g := range ov.Groups {
		for _, card := range g.Cards {
			for i := range card.History {
				if e := &card.History[i]; e.Kind == batch.KindAsk {
					asks[e.ID] = e
				}
			}
		}
	}
	for _, h := range slices.Backward(c.History) {
		e := entryOf(h, asks, now, ov.Zone)
		if len(s.History) < historyShown {
			s.History = append(s.History, e)
		} else {
			s.Earlier = append(s.Earlier, e)
		}
	}
	return s
}

// sinceThePark is what the record and the read show happened to a parked
// session after the park: answers to the questions about it, and where its
// turn has stood since. The park stays in the words it was written in.
func sinceThePark(ov *Overview, c Card, now time.Time) []string {
	m, r := c.Member, c.Row
	var out []string
	for _, e := range c.History {
		if e.Kind == batch.KindAnswer && e.At.After(m.Stand.At) {
			out = append(out, "Since the park: "+answerHead(e)+" "+when(e.At, now, ov.Zone)+".")
		}
	}
	if r != nil && r.Error == "" && r.Since.After(m.Stand.At) {
		out = append(out, "Since the park: "+sinceWords(r.State, pageClock(r.Since, now, ov.Zone))+".")
	}
	return out
}

// sinceWords is a turn's state, from when it began.
func sinceWords(s State, t string) string {
	switch s {
	case Working:
		return "it has been working since " + t
	case Done:
		return "its turn ended at " + t
	case Idle:
		return "it has been idle since " + t
	case Interrupted:
		return "it was interrupted at " + t
	case Errored:
		return "it stopped on an API error at " + t
	case BlockedPermission:
		return "it has waited on a permission prompt since " + t
	case BlockedQuestion:
		return "it has waited on a question it asked since " + t
	case BlockedAuth:
		return "its login was rejected at " + t
	}
	return "it has read as " + string(s) + " since " + t
}

// answerHead says who settled a question and how. An answer the owner
// gave is theirs; one recorded moot is not.
func answerHead(e batch.Event) string {
	switch e.Took {
	case "recommended":
		return "you took the recommendation on " + e.Ref
	case "amended":
		return "you amended " + e.Ref
	case "delegated":
		return "you handed " + e.Ref + " to a fresh model"
	case "moot":
		return e.Ref + " was recorded moot"
	}
	return e.Ref + " was answered"
}

// entryOf is one thing the record holds, as its owner reads it. asks are
// the questions the answers among the history answer.
func entryOf(e batch.Event, asks map[string]*batch.Event, now time.Time, zone *time.Location) entryView {
	v := entryView{When: pageClock(e.At, now, zone), Kind: "next"}
	switch e.Kind {
	case batch.KindOpen:
		v.Kind, v.Head, v.Text = "done", "Opened", "in a new block of Rex."
		if e.Ref != "" {
			v.Head, v.Text = "Reopened", "in a new block, resuming its conversation."
		}
	case batch.KindAdopt:
		v.Kind, v.Head, v.Text = "done", "With its driver", "which brought it in."
		if e.Ref != "" {
			v.Text = "which found its conversation in another block."
		}
	case batch.KindSend:
		v.Head, v.Text = "Sent", sentWords(e)+delivered(e.Outcome)
		if !batch.Delivered(e.Outcome) {
			v.Kind = "alert" // it arrived broken, as something else, or perhaps not at all
		}
	case batch.KindRespond:
		v.Head, v.Text = "Answered its prompt:", respondWords(e.Action)
	case batch.KindPark:
		v.Kind, v.Head, v.Text = "park", "Parked:", e.Reason
	case batch.KindYield:
		v.Kind, v.Head, v.Text = "you", "Handed to you:", e.Reason
	case batch.KindClose:
		v.Kind, v.Head, v.Text = "done", "Closed", e.Note // a gone one's says so
	case batch.KindAsk:
		v.Kind, v.Head, v.Text = "you", "Asked "+e.ID+":", e.Question
		if e.Ref != "" {
			v.Head = "Asked " + e.ID + ", replacing " + e.Ref + ":"
		}
	case batch.KindRestate:
		v.Kind, v.Head, v.Text = "you", e.Ref+" still waits:", e.IfUnanswered
		if e.IfUnanswered == "" {
			v.Head, v.Text = e.Ref+" still waits,", "now with this session, which holds its change"
			if a := asks[e.Ref]; a != nil {
				v.Text += ": " + a.Question
			}
		}
	case batch.KindAnswer:
		head := answerHead(e)
		v.Kind, v.Head, v.Text = "you", strings.ToUpper(head[:1])+head[1:], e.Source
		if e.Took == "moot" {
			v.Kind = "done"
		}
		if a := asks[e.Ref]; a != nil && e.Source == "" {
			v.Text = a.Question
		}
	case batch.KindNote:
		// A driver's note has an id; drive's own, such as an after-wake
		// command that failed, has none.
		v.Kind, v.Head, v.Text = "done", "drive noted:", e.Note
		if e.ID != "" {
			v.Head, v.Note = "Note "+e.ID, true
		}
	case batch.KindWake:
		v.Head = "Woke the driver"
		if e.Outcome != "" {
			v.Head += ":"
		}
		if e.Reason != "" {
			v.Kind, v.Head, v.Text = "alert", "A wake failed:", e.Reason
		} else if e.Outcome == "gone" {
			v.Kind, v.Text = "alert", "the session was gone."
		} else if e.Outcome != "" {
			v.Text = strings.ToLower(stateWords(State(e.Outcome))) + "."
		}
	case batch.KindFailure:
		v.Kind, v.Head, v.Text = "alert", "Failed:", e.Reason
	case batch.KindGoal:
		v.Kind, v.Head, v.Text = "done", "Goal recorded:", e.Goal
	default:
		v.Head = e.Kind
	}
	return v
}

// sentWords is the step a send carried: the snippet it came from, a file
// the driver wrote, or the line typed.
func sentWords(e batch.Event) string {
	switch {
	case e.Key != "":
		return "the snippet " + e.Key
	case e.Mode == "file":
		return "a file the driver wrote"
	}
	return "“" + clip(strings.TrimSpace(stepOf(e)), 160) + "”"
}

// delivered is how a step reached its session, when that is worth saying.
func delivered(outcome string) string {
	switch outcome {
	case batch.SendArrived, "":
		return ""
	case batch.SendQueued:
		return ", queued behind its turn"
	case batch.SendRecovered:
		return ", retyped after its start was lost"
	case batch.SendGarbled:
		return ", which arrived without its start"
	case batch.SendOther:
		return ", though the session received something else"
	case batch.SendUnknown:
		return ", which may not have arrived"
	}
	return ", " + outcome
}

func respondWords(action string) string {
	switch action {
	case "approve":
		return "approved."
	case "deny":
		return "denied."
	case "interrupt":
		return "interrupted the turn."
	case "clear": // an older drive's, on record
		return "cleared its input box."
	}
	return action + "."
}

func plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

// tilde is a directory with the home directory as ~.
func tilde(dir string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(dir, home+"/") {
		return "~" + dir[len(home):]
	}
	return dir
}

// prName is a pull request with its repository's name, since a batch's
// sessions may work in several.
func prName(ref progress.PRRef) string {
	repo := ref.Repo[strings.LastIndex(ref.Repo, "/")+1:]
	return fmt.Sprintf("%s#%d", repo, ref.Number)
}

// prKind is the state a pull request is coloured as.
func prKind(p PRView) string {
	switch {
	case p.PR == nil:
		return "unread"
	case p.PR.State == "MERGED":
		return "merged"
	case p.PR.State == "CLOSED":
		return "closed"
	case p.PR.Failed > 0:
		return "failing"
	}
	return "open"
}

// stateWords is a turn's state as the owner reads it.
func stateWords(s State) string {
	switch s {
	case Working:
		return "Working"
	case Done:
		return "Turn ended"
	case Idle:
		return "Idle, with no prompt yet"
	case Interrupted:
		return "Interrupted"
	case Errored:
		return "Stopped on an API error"
	case BlockedPermission:
		return "Waiting on a permission prompt"
	case BlockedQuestion:
		return "Waiting on a question it asked"
	case BlockedAuth:
		return "Its login was rejected"
	}
	return string(s)
}

// prWords is a pull request's state as read: merged, closed, or open with
// how its checks and review stand.
func prWords(p PRView) string {
	pr := p.PR
	switch {
	case pr == nil && p.Err != "":
		return "not read: " + p.Err
	case pr == nil:
		return ""
	case pr.State == "MERGED":
		return "merged"
	case pr.State == "CLOSED":
		return "closed without merging"
	}
	words := []string{"open"}
	if pr.Draft {
		words[0] = "draft"
	}
	checks := func(n int, how string) string {
		if n == 1 {
			return "1 check " + how
		}
		return fmt.Sprintf("%d checks %s", n, how)
	}
	switch {
	case pr.Failed > 0:
		words = append(words, checks(pr.Failed, "failing"))
	case pr.Pending > 0:
		words = append(words, checks(pr.Pending, "pending"))
	case pr.Passed > 0:
		words = append(words, "checks passing")
	}
	switch pr.Review {
	case "APPROVED":
		words = append(words, "approved")
	case "CHANGES_REQUESTED":
		words = append(words, "changes requested")
	}
	if pr.Merge == "DIRTY" {
		words = append(words, "conflicts with its base")
	}
	return strings.Join(words, ", ")
}

// when is a time as the page says it: the clock alone today, the weekday
// within the week, the date before that.
func when(t, now time.Time, zone *time.Location) string {
	if t.IsZero() {
		return "at an unrecorded time"
	}
	c := pageClock(t, now, zone)
	if !strings.Contains(c, " ") {
		return "at " + c
	}
	return c
}

// pageClock is a time as a column of times shows it: 15:04 today, Mon 15:04
// within the week, 2 Jan 15:04 before that.
func pageClock(t, now time.Time, zone *time.Location) string {
	if t.IsZero() {
		return "–"
	}
	t, now = t.In(zone), now.In(zone)
	y1, m1, d1 := t.Date()
	y2, m2, d2 := now.Date()
	switch {
	case y1 == y2 && m1 == m2 && d1 == d2:
		return t.Format("15:04")
	case now.Sub(t) < 6*24*time.Hour:
		return t.Format("Mon 15:04")
	}
	return t.Format("2 Jan 15:04")
}

//go:embed page.html
var pageSource string

var pageTemplate = template.Must(template.New("page").Funcs(template.FuncMap{"linked": linked}).Parse(pageSource))

// webAddress is an address in a driver's or the owner's words, up to a space,
// a quote or an angle bracket.
var webAddress = regexp.MustCompile(`https?://[^\s<>"“”]+`)

// linked is words with the addresses in them as links, since a question often
// sends its owner to a page to approve or look at something.
func linked(s string) template.HTML {
	var b strings.Builder
	last := 0
	for _, at := range webAddress.FindAllStringIndex(s, -1) {
		url := trimAddress(s[at[0]:at[1]])
		b.WriteString(template.HTMLEscapeString(s[last:at[0]]))
		fmt.Fprintf(&b, `<a class="addr" href="%[1]s">%[1]s</a>`, template.HTMLEscapeString(url))
		last = at[0] + len(url)
	}
	b.WriteString(template.HTMLEscapeString(s[last:]))
	return template.HTML(b.String())
}

// trimAddress drops the sentence's punctuation from the end of an address,
// and a closing bracket the address did not open.
func trimAddress(url string) string {
	for {
		short := strings.TrimRight(url, ".,;:!?'’")
		if strings.HasSuffix(short, ")") && strings.Count(short, ")") > strings.Count(short, "(") {
			short = strings.TrimSuffix(short, ")")
		}
		if short == url {
			return url
		}
		url = short
	}
}

// optionMark is a number or letter a driver sets before an option: (1), (a).
var optionMark = regexp.MustCompile(`(?:^|\s)\(([1-9]|[a-i])\)\s+`)

// questionOf lays a question out to be read. A driver writes it as one run
// of text, so what is an option is read from its numbering: two or more in
// order from (1) or (a), each saying something. Anything else stays prose,
// since a sentence can name (1) and (2) without listing them.
func questionOf(q string) questionView {
	q = strings.TrimSpace(q)
	head, options := q, []optionView(nil)
	var marks [][]int
	for _, m := range optionMark.FindAllStringSubmatchIndex(q, -1) {
		want := q[m[2]] // the first starts the count
		if len(marks) > 0 {
			want = q[marks[len(marks)-1][2]] + 1
		} else if want != '1' && want != 'a' {
			continue
		}
		if q[m[2]] == want {
			marks = append(marks, m)
		}
	}
	if len(marks) > 1 {
		for i, m := range marks {
			end := len(q)
			if i+1 < len(marks) {
				end = marks[i+1][0]
			}
			text := strings.TrimSuffix(strings.TrimSpace(q[m[1]:end]), ";")
			if len(strings.Fields(text)) < 2 {
				options = nil
				break
			}
			options = append(options, optionView{Key: q[m[2]:m[3]], Text: text})
		}
		if options != nil {
			head = strings.TrimSpace(q[:marks[0][0]])
		}
	}
	v := questionView{Lead: head, Options: options}
	if n := sentenceEnd(head); n > 0 {
		v.Lead, v.Rest = head[:n], strings.TrimSpace(head[n:])
	}
	return v
}

// sentenceEnd is where the opening sentence of a question ends, 0 when the
// whole is short, or its first sentence is too short or too long to stand
// for the rest.
func sentenceEnd(s string) int {
	const least, most, rest = 24, 260, 30
	for i := least; i < len(s)-rest && i < most; i++ {
		if s[i] != '?' && s[i] != '.' && s[i] != '!' || s[i+1] != ' ' && s[i+1] != '\n' {
			continue
		}
		// "e.g. a" ends no sentence.
		next := strings.TrimLeft(s[i+1:], " \n")
		if s[i] == '.' && next != "" && next[0] >= 'a' && next[0] <= 'z' {
			continue
		}
		return i + 1
	}
	return 0
}
