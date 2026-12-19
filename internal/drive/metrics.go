package drive

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/progress"
	"github.com/qiushiyan/drive/internal/session"
	"github.com/qiushiyan/drive/internal/skill"
)

// Metrics is how a batch went, in the measures the steward comparison uses.
type Metrics struct {
	Batch string
	Zone  *time.Location `json:"-"`
	From  time.Time
	To    time.Time // the batch's last event: what is still open is measured to it

	Asks         int
	Answered     int
	Took         map[string]int // recommended, amended, delegated, moot
	Explained    int            // answers the owner needed explained first
	Unanswered   int
	OwnerWait    time.Duration // summed from each ask to its answer, or to the batch's last event while open
	MedianAnswer time.Duration

	Sessions int
	Merged   []MergedPR    // every pull request a session named that merged since the batch started
	Unread   int           // sessions whose progress could not be read: Merged may be short
	PerMerge time.Duration // OwnerWait over merged changes

	Sends     int
	Snippets  int            // sends that were one of the owner's snippets
	ByKey     map[string]int // which snippets
	Commands  int            // slash commands the driver typed, such as /compact
	OwnWords  int            // steps the driver wrote: a typed line that is no command, or a file
	Refusals  map[string]int // by kind of reason
	Failures  []string
	Unknown   int            // sends whose delivery is unknown
	Recovered int            // lines retyped after their start was lost
	Garbled   int            // lines that arrived without their start and stayed so
	Other     int            // lines the session received as something other than what was typed
	Wakes     int            // a session's wakes posted
	Timers    int            // a timer's or the watchdog's wakes posted
	Carried   int            // endings another session's post carried, which took no post of their own
	ByWhy     map[string]int // posted wakes, carried ones and timers included, by what made them go
	WakeFails int            // wakes, a session's or a timer's, whose post failed
	// What followed each session's wake, posted or carried, before its next
	// one or the batch's end. Each wake is one of the three: a post is a paid
	// run, so the last two are what a batch spent without moving a session.
	// A wake armed again says nothing either way: a run arms one, and so does
	// the watchdog with no run behind it.
	WakesActedOn   int // a driver changed the session: a step, a prompt answered, a park or a close (batch.Acted)
	WakesHeardOnly int // a driver ran, as batch.Heard hears one, and left the session as it was
	WakesUntraced  int // nothing shows a driver ran
	// Unwatched counts, in a batch that wakes its driver, the sends and
	// responds that reached a session and that no wake, park or close of it
	// followed before the batch's end: turns whose end woke no one, the lost
	// wake itself.
	Unwatched int
}

// MergedPR is a change the batch merged, with the sessions that name it:
// its builder, and its strategic reviewer when one merged it. A change
// merged without a pull request, as a personal tool's closeout merges it, is
// its branch and its newest commit, with Number 0 and Repo the repository's
// main checkout.
type MergedPR struct {
	Repo     string
	Number   int
	Branch   string `json:",omitempty"`
	Commit   string `json:",omitempty"`
	At       time.Time
	Sessions []string
}

// Metrics computes the measures for the batch the driver acts in.
func (d *Driver) Metrics() (*Metrics, error) {
	b, err := d.Batch()
	if err != nil {
		return nil, err
	}
	evs, err := b.Events()
	if err != nil {
		return nil, err
	}
	m := &Metrics{Batch: b.Meta.Name, Zone: b.Zone(), From: b.Meta.Started, To: b.Meta.Started, Took: map[string]int{}, ByKey: map[string]int{}, Refusals: map[string]int{}, ByWhy: map[string]int{}}
	for _, e := range evs {
		if e.At.After(m.To) {
			m.To = e.At
		}
	}
	m.asks(evs)
	m.actions(evs, b.Meta.Wakes())
	d.merges(m, b, evs)
	if len(m.Merged) > 0 {
		m.PerMerge = m.OwnerWait / time.Duration(len(m.Merged))
	}
	return m, nil
}

// asks measures the owner's answers: how many, how they went, and how long
// the owner was waited on, an open ask counted to the batch's last event.
func (m *Metrics) asks(evs []batch.Event) {
	_, asks, _ := batch.Records(evs)
	var waits []time.Duration
	for _, a := range asks {
		m.Asks++
		if a.Answer == nil {
			m.Unanswered++
			// A reply on the page ends the owner's part: what waits after
			// it is the driver's.
			to := m.To
			if a.Said != nil {
				to = a.Said.At
			}
			m.OwnerWait += to.Sub(a.At)
			continue
		}
		m.Answered++
		m.Took[a.Answer.Took]++
		if a.Answer.Explained {
			m.Explained++
		}
		w := a.Answer.At.Sub(a.At)
		m.OwnerWait += w
		waits = append(waits, w)
	}
	if len(waits) > 0 {
		slices.Sort(waits)
		m.MedianAnswer = waits[len(waits)/2]
	}
}

// actions measures what drivers did from the log: sends by kind and
// delivery, refusals, failures, wakes and what followed each, and, in a
// batch that wakes its driver, the turns left unwatched.
func (m *Metrics) actions(evs []batch.Event, wakes bool) {
	unwatched := map[string]int{} // a session's steps that no wake, park or close has followed yet
	results := batch.WakeResults(evs)
	for i, e := range evs {
		switch e.Kind {
		case batch.KindSend:
			if batch.OldNotice(e) {
				continue
			}
			m.Sends++
			switch {
			case e.Key != "":
				m.Snippets++
				m.ByKey[e.Key]++
			case skill.Command(e.Text) != "" || skill.Dollar(e.Text) != "": // the line typed, a typed-only skill's with its file attached too; Codex's $-mention
				m.Commands++
			default:
				m.OwnWords++
			}
			switch e.Outcome {
			case batch.SendRecovered:
				m.Recovered++
			case batch.SendGarbled:
				m.Garbled++
			case batch.SendOther:
				m.Other++
			case batch.SendUnknown:
				m.Unknown++
			}
			if batch.Reached(e.Outcome) {
				unwatched[e.Session]++
			}
		case batch.KindRespond:
			if e.Action != "clear" { // an older drive's clear of the input box started no turn
				unwatched[e.Session]++
			}
		case batch.KindPark, batch.KindYield, batch.KindClose:
			unwatched[e.Session] = 0
		case batch.KindRefused:
			m.Refusals[refusalKind(e.Reason)]++
		case batch.KindFailure:
			m.Failures = append(m.Failures, e.Session+": "+clip(e.Reason, 120))
		case batch.KindWake:
			if p := results[i]; p != nil && p.Resumed {
				continue // the listener stayed on the job and woke no driver
			}
			if e.Delivered() && e.Why != "" {
				m.ByWhy[e.Why]++
			}
			if e.Session == "" { // a timer
				if !e.Delivered() {
					m.WakeFails++
				} else {
					m.Timers++
				}
				continue
			}
			if !e.Delivered() {
				m.WakeFails++ // the driver never heard: the turn is still unwatched
				continue
			}
			unwatched[e.Session] = 0
			if e.Via != "" {
				m.Carried++
			} else {
				m.Wakes++
			}
		}
	}
	// What each wake drew is its post's to say: a driver's trace or action
	// from when the post began, since a run can act before its post returns,
	// until the session's next post began.
	for _, p := range results {
		switch {
		case p.Session == "" || !p.Delivered() || p.Resumed:
		case !p.Acted.IsZero():
			m.WakesActedOn++
		case !p.Heard.IsZero():
			m.WakesHeardOnly++
		default:
			m.WakesUntraced++
		}
	}
	if wakes {
		for _, n := range unwatched {
			m.Unwatched += n
		}
	}
}

// merges finds the changes the batch's sessions merged: every pull request
// a session linked that merged since the batch started, counted once
// however many sessions name it, else the session's work once it is in the
// trunk.
func (d *Driver) merges(m *Metrics, b *batch.Batch, evs []batch.Event) {
	merged := map[string]int{} // repo#number, or repo@branch, to its index in m.Merged
	add := func(key, label string, c MergedPR) {
		if i, ok := merged[key]; ok {
			m.Merged[i].Sessions = append(m.Merged[i].Sessions, label)
			return
		}
		c.Sessions = []string{label}
		m.Merged = append(m.Merged, c)
		merged[key] = len(m.Merged) - 1
	}
	members := batch.Members(evs)
	var sids []string
	for _, mem := range members {
		if harness.Lookup(mem.Harness).SupportsStages {
			sids = append(sids, mem.SID) // claude-steps reads no other CLI's
		}
	}
	read := d.summaries(sids)
	var refs []progress.PRRef
	for _, s := range read {
		refs = append(refs, s.PRs...)
	}
	states := d.prStates(refs)
	for _, mem := range members {
		m.Sessions++
		if d.Progress == nil || mem.SID == "" {
			continue
		}
		// claude-steps reads no other CLI's transcript: such a session's
		// work is judged by its branches alone.
		stages := harness.Lookup(mem.Harness).SupportsStages
		s := read[mem.SID]
		viaPR, unread := false, stages && s.Err != nil
		if stages && s.Err == nil {
			for _, ref := range s.PRs {
				key := fmt.Sprintf("%s#%d", ref.Repo, ref.Number)
				if _, ok := merged[key]; ok {
					add(key, mem.Label, MergedPR{})
					viaPR = true
					continue
				}
				st := states[keyOf(ref)]
				if st.err != nil {
					unread = true
					continue
				}
				if pr := st.pr; pr.State == "MERGED" && !pr.MergedAt.Before(b.Meta.Started) {
					add(key, mem.Label, MergedPR{Repo: ref.Repo, Number: pr.Number, At: pr.MergedAt})
					viaPR = true
				}
			}
		}
		if !viaPR {
			if l, ok := d.landed(mem.Dir, mem.SID, d.branchesOf(mem.SID), stages); ok && l.merged {
				key := l.repo + "@" + l.commit
				if l.commit == "" {
					key = l.repo + "@" + l.branch
				}
				add(key, mem.Label, MergedPR{Repo: l.repo, Branch: l.branch, Commit: l.commit, At: m.To})
			}
		}
		if unread {
			m.Unread++
		}
	}
}

// branchesOf are the branches a session's transcript names, which outlives
// its block.
func (d *Driver) branchesOf(sid string) []string {
	if path := d.Host.Transcript(sid); path != "" {
		if f, err := session.ReadTranscript(path); err == nil {
			return f.Branches
		}
	}
	return nil
}

// workLanding is how a session's work stands against its trunk.
type workLanding struct {
	branch, commit, repo string
	merged               bool
}

// landed judges the work a session did: its newest commit, which outlives
// the branch a closeout removes, else the branch it worked on, the newest
// one other than the trunk it may have gone back to for the merge, among
// those its transcript names and those checked out where it committed (a
// session that worked in a worktree through its shell names only the
// trunk). ok is false when neither has a verdict.
func (d *Driver) landed(dir, sid string, branches []string, stages bool) (workLanding, bool) {
	if d.Progress == nil || dir == "" {
		return workLanding{}, false
	}
	var commits []progress.Commit
	if stages {
		commits, _ = d.Progress.Commits(sid)
	}
	l, err := d.Progress.Landed(dir, branches, commits)
	if err != nil {
		return workLanding{}, false
	}
	w := workLanding{commit: l.Commit, repo: l.Repo}
	for _, b := range slices.Backward(l.Branches) {
		if b != l.Trunk {
			w.branch = b
			break
		}
	}
	if merged, judged := l.Merged[l.Commit]; l.Commit != "" && judged {
		w.merged = merged
		return w, true
	}
	merged, judged := l.Merged[w.branch]
	w.merged = merged
	return w, w.branch != "" && judged
}

// judged is how a closed session's work stands against its trunk: its branches
// and which merged, from what its transcript and its commits name. Either failing
// says nothing of what it left, since a session that worked in a worktree through
// its shell names its branch only there.
func (d *Driver) judged(m *batch.Member) (progress.Landing, error) {
	path := ""
	if m.SID != "" {
		path = d.Host.Transcript(m.SID)
	}
	if path == "" {
		return progress.Landing{}, progress.ErrNothingToJudge
	}
	f, err := session.ReadTranscript(path)
	if err != nil {
		return progress.Landing{}, fmt.Errorf("reading its transcript: %w", err)
	}
	// claude-steps names the commits only of a CLI it reads; another's work
	// is judged by the branches its transcript names.
	var commits []progress.Commit
	if harness.Lookup(m.Harness).SupportsStages {
		if commits, err = d.Progress.Commits(m.SID); err != nil {
			return progress.Landing{}, err
		}
	}
	return d.Progress.Landed(m.Dir, f.Branches, commits)
}

// refusalKind groups refusal reasons by what stopped the action.
func refusalKind(reason string) string {
	switch {
	case strings.Contains(reason, "moved past view"):
		return "stale view"
	case strings.Contains(reason, "whose driver acts only on its own sessions"):
		return "session outside the batch"
	case strings.Contains(reason, "owner has it since"):
		return "session its owner has"
	case strings.Contains(reason, "another driver"):
		return "concurrent driver"
	case strings.Contains(reason, "your own drive run"):
		return "own run still acting"
	case strings.Contains(reason, "is held by"):
		return "held resource"
	case strings.Contains(reason, "stays held by"):
		return "free of a hold in use"
	case strings.Contains(reason, "login was rejected"):
		return "login rejected"
	case strings.Contains(reason, " waits on a ") && strings.Contains(reason, " prompt"):
		return "waiting on a prompt"
	case strings.Contains(reason, "has a prompt it has not answered"):
		return "step not yet answered"
	case strings.Contains(reason, "still runs a background shell"), strings.Contains(reason, "still runs a background job"):
		return "background job running"
	case strings.Contains(reason, "is working"):
		return "still working"
	case strings.Contains(reason, "already open"):
		return "already open"
	case strings.Contains(reason, "nothing on record ends"):
		return "park with nothing to end it"
	case strings.Contains(reason, "starts only when typed"):
		return "typed-only skill in a file"
	case strings.Contains(reason, "shows no input box"), strings.Contains(reason, "came up in") && strings.Contains(reason, "where its input box was"):
		return "no input box on screen"
	case strings.Contains(reason, "screen could not be read"):
		return "screen unread"
	case strings.Contains(reason, "typed text"), strings.Contains(reason, "unsent line"):
		return "typed input present" // an older drive's, which refused over a line in the box
	default:
		return "other"
	}
}
