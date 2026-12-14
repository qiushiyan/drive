package drive

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/rex"
	"github.com/qiushiyan/drive/internal/session"
	"github.com/qiushiyan/drive/internal/skill"
	"github.com/qiushiyan/drive/internal/turn"
)

// The text each result prints on the command line, beside the wake's
// (Ending.Text): what a driver reads is drive's product, so it lives with
// the facts it reports.

// Text is the line a send prints.
func (s *Sent) Text() string {
	what := s.Typed
	if s.Path != "" && skill.Command(s.Typed) == "" && !strings.HasPrefix(s.Typed, "$") {
		what = s.Path // the file is the step; a skill's line typed with it says more
	}
	extra := ""
	if s.From != "" {
		extra += ", snippet from " + s.From
	}
	if s.AsFile != "" {
		extra += ", sent as a file since " + s.AsFile
	}
	if s.Watched {
		extra += "; wake armed"
	}
	var out strings.Builder
	out.WriteString(fmt.Sprintf("%s %s: %s%s\n", s.Outcome, s.Label, what, extra))
	if s.Redrew != "" {
		out.WriteString(fmt.Sprintf("its input box showed %q, which an earlier drawing of its screen left: it went once the screen was drawn again, and nothing was typed there\n", clip(s.Redrew, 80)))
	}
	for _, h := range s.Freed {
		out.WriteString(fmt.Sprintf("%s is free: the step %s took it for has ended, and this one went without --hold %s, so another session's step can take it meanwhile\n", h, s.Label, h))
	}
	return out.String()
}

// Text is what an adopt prints: how the session came to its driver, what it
// was told, then where it stands as a listener prints it.
func (a *Adopted) Text() string {
	where := fmt.Sprintf("block %s, account %s, %s", rex.Short(a.Block), orDash(a.Account), orDash(a.Dir))
	if a.Harness != "" && a.Harness != harness.Claude {
		where = fmt.Sprintf("block %s, on %s, %s", rex.Short(a.Block), a.Harness, orDash(a.Dir))
	}
	var first string
	switch {
	case a.Joined && a.Was == "":
		first = fmt.Sprintf("adopted %s: %s", a.Label, where)
	case a.Joined:
		first = fmt.Sprintf("%s is back, its conversation reopened: %s", a.Label, where)
	case a.From.Custody == batch.Yielded:
		first = fmt.Sprintf("%s is yours again, its owner's since %s: %s", a.Label, a.From.At.In(a.zone).Format("01-02 15:04"), where)
	default:
		first = fmt.Sprintf("%s moved to where its conversation runs: %s", a.Label, where)
	}
	switch {
	case a.Watched:
		first += "; wake armed"
	case !a.Joined && a.From.Custody == batch.Parked:
		first += "; it stays parked: " + a.From.Why
	}
	var body strings.Builder
	what, none := "what it was told", "it has been told nothing yet\n"
	if !a.Joined {
		what, none = "typed in its window since your last step, not by drive", "nothing but drive's own steps was typed in its window since your last\n"
	}
	if len(a.Prompts) > 0 {
		body.WriteString(promptsText(what, a.Prompts, a.zone))
	} else {
		body.WriteString(none)
	}
	body.WriteString(a.woken.text(a.zone, a.now))
	if a.woken.Ending == nil {
		body.WriteString(a.woken.transcript(a.Label, a.zone, a.now)) // all that says where a working one is
	}
	if a.Wait != "" && a.woken.Ending == nil {
		fmt.Fprintf(&body, "next: hear its turn end: %s\n", a.Wait)
	}
	return counted(first, body.String())
}

// Text is what a yield prints.
func (y *Yielded) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s is its owner's: nothing wakes you for it, and nothing reaches it through drive, until you take it back on their word: %s\n", y.Label, y.Back)
	for _, h := range y.Freed {
		fmt.Fprintf(&b, "%s is free: the step %s took it for has ended\n", h, y.Label)
	}
	for _, h := range y.Holds {
		b.WriteString(h + "\n")
	}
	return b.String()
}

// Text is what an open prints: the block it opened, then its first step.
func (o *Opened) Text() string {
	var s strings.Builder
	if o.Harness != "" && o.Harness != harness.Claude {
		if o.Session != "" {
			s.WriteString(fmt.Sprintf("opened %s in block %s on %s (session %s)\n", o.Label, rex.Short(o.Block), o.Harness, o.Session))
		} else {
			s.WriteString(fmt.Sprintf("opened %s in block %s on %s\n", o.Label, rex.Short(o.Block), o.Harness))
		}
	} else {
		s.WriteString(fmt.Sprintf("opened %s in block %s on account %s (session %s)\n", o.Label, rex.Short(o.Block), o.Account, o.Session))
	}
	if o.AsWas != "" {
		s.WriteString(fmt.Sprintf("it is %s's own conversation, so it opened as it was: %s\n", o.Label, o.AsWas))
	}
	if pk := o.Placed; pk != nil {
		how := map[string]string{"created": "a new branch", "checked-out": "its existing branch checked out", "tracking": "its remote branch checked out",
			"resumed": "the worktree it already had, where another session may be working", "review": "the checkout of the branch it reviews"}[pk.Placement]
		s.WriteString(fmt.Sprintf("brief %s placed it in %s, on %s\n", pk.Slug, pk.Dir, cmp.Or(how, pk.Placement)))
		for _, g := range pk.Gates {
			s.WriteString(fmt.Sprintf("brief %s is gated on %s; brief proceeds anyway, so check the gate holds before the session builds\n", pk.Slug, g))
		}
	}
	if o.Parked != "" {
		s.WriteString(fmt.Sprintf("%s stays parked, so no wake comes until a step is sent to it: %s\n", o.Label, o.Parked))
	}
	if o.Sent != nil && o.Sent.Outcome != "" {
		s.WriteString(o.Sent.Text())
	}
	return s.String()
}

// Text is the line a respond prints.
func (r *Responded) Text() string {
	s := r.Action + " " + r.Label
	if r.Call != "" {
		s += " (" + r.Call + ")"
	}
	if r.Redrawn {
		s += "; its box was empty already: what read as typed text was left on screen from an earlier drawing, gone now that Claude Code drew it again"
	}
	return s + "; it now reads " + string(r.After) + "\n"
}

// Text is what a free prints: the hold it handed back and from what, or that
// nothing held it, then what to run for a session that waits for it.
func (f *Freed) Text() string {
	var b strings.Builder
	switch {
	case f.Owner:
		fmt.Fprintf(&b, "freed %s: %s, which its owner has, held it since %s; the next send or open with --hold %s takes it\n",
			f.Name, f.By, f.Since.In(f.zone).Format("15:04"), f.Name)
	case f.By != "":
		fmt.Fprintf(&b, "freed %s: %s held it since %s through a background job its turn left running (%s); the next send or open with --hold %s takes it\n",
			f.Name, f.By, f.Since.In(f.zone).Format("15:04"), clip(f.Job, 120), f.Name)
	case f.Unnamed && len(f.Holds) > 0:
		fmt.Fprintf(&b, "no step in this batch has named a hold %s, so nothing was freed; the holds its steps have named: %s\n", f.Name, strings.Join(f.Holds, ", "))
	case f.Unnamed:
		fmt.Fprintf(&b, "no step in this batch has named a hold %s, so nothing was freed\n", f.Name)
	default:
		fmt.Fprintf(&b, "%s is free: nothing holds it\n", f.Name)
	}
	if f.Next != "" {
		fmt.Fprintf(&b, "next: %s\n", f.Next)
	}
	return b.String()
}

// Text is the line a watch prints.
func (w *Watched) Text() string {
	switch {
	case w.Restarted:
		return w.Label + "'s watch was stuck long after its turn ended; started it again\n"
	case w.Already:
		return w.Label + " is already watched\n"
	}
	return "watching " + w.Label + ": the driver is woken when its turn ends\n"
}

// DueText is what --due-all prints for each live batch: what it armed, what it
// woke the driver about, or that nothing was due.
func DueText(reports []DueReport) string {
	if len(reports) == 0 {
		return "no live batch wakes a driver\n"
	}
	var b strings.Builder
	for _, r := range reports {
		quiet := true
		for _, a := range r.Armed {
			fmt.Fprintf(&b, "batch %s: %s", r.Batch, a.Text())
			quiet = false
		}
		if r.Err != nil {
			fmt.Fprintf(&b, "batch %s: %s\n", r.Batch, firstLine(r.Err.Error()))
			quiet = false
		}
		if r.Posted != "" {
			fmt.Fprintf(&b, "batch %s: woke the driver: %s\n", r.Batch, r.Posted)
			quiet = false
		}
		if r.Held != "" {
			fmt.Fprintf(&b, "batch %s: waits for the driver to answer: %s\n", r.Batch, r.Held)
			quiet = false
		}
		if r.Rang != "" {
			fmt.Fprintf(&b, "batch %s: rang the driver: %s\n", r.Batch, r.Rang)
			quiet = false
		}
		if quiet {
			fmt.Fprintf(&b, "batch %s: nothing due\n", r.Batch)
		}
	}
	return b.String()
}

// Text is the line --due prints for a session whose wake it armed.
func (r Rearmed) Text() string {
	s := fmt.Sprintf("watching %s: %s\n", r.Label, r.Why)
	if r.Failures >= 2 {
		s += fmt.Sprintf("  %s's watch has ended without a wake %d times this batch; watches.log in the batch directory says why\n", r.Label, r.Failures)
	}
	return s
}

// StoppedText is what watch --stop-all prints: what it stopped in each live
// batch, and what to run in each once Rex's server runs again.
func StoppedText(stopped []Stopped) string {
	if len(stopped) == 0 {
		return "no batch is live, so no wake was running\n"
	}
	var b strings.Builder
	for _, s := range stopped {
		driver := cmp.Or(batch.DriverOf(s.Batch.Meta), "of no name")
		switch len(s.Labels) {
		case 0:
			fmt.Fprintf(&b, "batch %s, driver %s: no wake was armed\n", s.Batch.Meta.Name, driver)
		default:
			fmt.Fprintf(&b, "batch %s, driver %s: stopped the wakes of %s\n", s.Batch.Meta.Name, driver, strings.Join(s.Labels, ", "))
		}
	}
	b.WriteString("timers run on: they never reach Rex\n")
	b.WriteString("once Rex's server runs again, run in each batch what arms its wakes again and names the open that brings back each session that is gone:\n")
	for _, s := range stopped {
		fmt.Fprintf(&b, "  %s\n", s.Due)
	}
	return b.String()
}

// LaterText is the line --due prints for what it arms nothing for: a wake not
// due yet, a session that is gone, a park that needs its driver, or a hold
// that is free while sessions wait for it.
func (r Rearmed) LaterText() string {
	if r.Free != "" {
		return fmt.Sprintf("%s is free: %s\n", r.Free, r.Why)
	}
	if r.Park != nil {
		return r.Why + "\n"
	}
	if r.Gone != "" {
		return fmt.Sprintf("%s is gone: %s\n", r.Label, r.Gone)
	}
	return fmt.Sprintf("%s is %s: a run that acts on it first makes that moot\n", r.Label, r.Why)
}

// unsentText says what a read saw in a session's input box. A read presses
// nothing, so it cannot tell a line in the box from what an earlier drawing
// left on screen, and says what the step that can tell does.
func unsentText(typed string) string {
	return fmt.Sprintf("input box shows text nobody sent: %q; a send or a close has its screen drawn again first, and refuses only if the text is still there", typed)
}

// Text is what a read prints: the text, where the session stands, its view
// and next.
func (r *Reading) Text() string {
	var b strings.Builder
	b.WriteString(r.Body + "\n\n")
	if r.Harness != "" && r.Harness != harness.Claude {
		fmt.Fprintf(&b, "%s is %s on %s (session %s)", r.Label, r.State, r.Harness, orDash(r.SID))
	} else {
		fmt.Fprintf(&b, "%s is %s on account %s (session %s)", r.Label, r.State, orDash(r.Account), orDash(r.SID))
	}
	switch r.Input {
	case "typed":
		fmt.Fprintf(&b, "; its %s", unsentText(r.Typed))
	case "suggestion":
		b.WriteString("; its input box shows only a dimmed suggestion")
	}
	for _, j := range r.Jobs {
		b.WriteString("; a background job of its runs" + jobAge(j, r.now) + ": " + clip(j.Command, 100))
	}
	b.WriteString("\n")
	if r.Goal != "" {
		fmt.Fprintf(&b, "goal: %s\n", r.Goal)
	}
	b.WriteString(foreignLine(r.Foreign, r.zone))
	if r.Held != "" {
		b.WriteString(r.Held + "\n")
	}
	if r.DrivenBy != "" {
		fmt.Fprintf(&b, "another driver drives it, and only that driver acts on it: %s\n", r.DrivenBy)
	}
	if r.View.Session != "" { // a closed or gone session has nothing to act on
		fmt.Fprintf(&b, "view: %s\n", r.View)
	}
	if r.Next != "" {
		fmt.Fprintf(&b, "next: %s\n", r.Next)
	}
	return b.String()
}

// viewOrEmpty is a view as JSON gives it: "" for a closed or gone session, which has none.
func viewOrEmpty(v turn.View) string {
	if v.Session == "" {
		return ""
	}
	return v.String()
}

// Text is what status prints: the batch, a row per session, then what
// stands out across them.
func (st *Status) Text(now time.Time) string {
	var b strings.Builder
	if st.Batch == nil {
		b.WriteString("no current batch (`drive batch new NAME` starts one); coding-agent sessions in Rex:\n")
	} else {
		driver := ""
		if name := batch.DriverOf(*st.Batch); name != "" {
			driver = " · driver " + name
		}
		fmt.Fprintf(&b, "batch %s%s · wakes: %s · Rex session %s · times %s (%s)\n", st.Batch.Name, driver, st.Batch.Wake,
			orDash(st.Batch.RexSession), st.Zone, now.In(st.Zone).Format("MST, UTC-07:00"))
	}
	if len(st.Rows) > 0 {
		for _, r := range st.Rows {
			writeStatusBlock(&b, r, st.Zone, now)
		}
	} else if st.Batch != nil && st.Closed > 0 {
		fmt.Fprintf(&b, "no open sessions in this batch (%d closed)\n", st.Closed)
	} else if st.Batch != nil {
		b.WriteString("no sessions in this batch yet\n")
	}
	for _, l := range unreadStages(st.Rows) {
		b.WriteString(l + "\n")
	}
	if st.Unheard != "" {
		b.WriteString(st.Unheard + "\n")
	}
	for _, t := range st.TimersHeld {
		b.WriteString(t + "\n")
	}
	if st.NoGoal != "" {
		b.WriteString(st.NoGoal + "\n")
	}
	for _, r := range st.Rows {
		if r.Next != "" {
			fmt.Fprintf(&b, "%s is gone: %s\n", r.Label, r.Next)
		}
		if r.Input == "typed" {
			fmt.Fprintf(&b, "%s's %s\n", r.Label, unsentText(r.Typed))
		}
		for _, j := range r.Jobs {
			if j.Started.IsZero() {
				fmt.Fprintf(&b, "%s runs a background job: %s\n", r.Label, clip(j.Command, 100)) // Codex's, which say no start
			} else {
				fmt.Fprintf(&b, "%s runs a background job since %s: %s\n", r.Label, clock(j.Started, st.Zone, now), clip(j.Command, 100))
			}
		}
	}
	if len(st.Others) > 0 {
		b.WriteString("\nother coding-agent sessions in Rex:\n")
		w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		for _, r := range st.Others {
			tab, driven := orDash(r.Tab), ""
			if r.Rex != "" {
				tab += " (Rex session " + r.Rex + ")"
			}
			if r.DrivenBy != "" {
				driven = "\tanother driver's: " + r.DrivenBy
			}
			who := orDash(r.Account)
			if r.Harness != "" && r.Harness != harness.Claude {
				who = r.Harness
			}
			fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\t%s\t%s%s\n", orDash(r.Window), r.Label, r.State, ago(r.For), tab, orDash(tilde(r.Dir)), who, driven)
		}
		w.Flush()
	}
	for _, h := range st.Holds {
		b.WriteString("hold " + h + "\n")
	}
	for _, r := range st.Rows {
		if strings.HasPrefix(r.Watch, "ended without a wake") && st.Batch != nil {
			fmt.Fprintf(&b, "what each watch printed: %s\n", st.Dir+"/watches.log")
			break
		}
	}
	for _, p := range st.InFlight {
		if p.Driver != nil {
			fmt.Fprintf(&b, "in flight: %s to %s since %s, by pid %d (%s)\n", p.Kind, p.Session, clock(p.At, st.Zone, now), p.Driver.PID, clip(intentWords(p.Event), 60))
		} else {
			fmt.Fprintf(&b, "left unfinished: %s to %s since %s, by a driver that has gone (%s); the next send, respond, park or close on %s settles it\n",
				p.Kind, p.Session, clock(p.At, st.Zone, now), clip(intentWords(p.Event), 60), p.Session)
		}
	}
	for _, l := range st.Leftovers {
		b.WriteString(l + "\n")
	}
	for _, g := range st.Grants {
		fmt.Fprintf(&b, "grant %s (%s): %s — %s\n", g.ID, clock(g.At, st.Zone, now), g.Scope, g.Source)
	}
	for _, l := range st.Parks {
		b.WriteString(l + "\n")
	}
	for _, q := range st.Asks {
		asked := ago(now.Sub(q.At))
		if q.Restated != nil {
			asked += ", restated " + ago(now.Sub(q.Restated.At))
		}
		fmt.Fprintf(&b, "open ask %s for %s, %s: %s — unanswered: %s\n", q.ID, orDash(q.Session), asked, q.Question, q.IfUnanswered)
		if o, ok := st.Overtaken[q.ID]; ok {
			at := func(t time.Time) string { return "at " + clock(t, st.Zone, now) }
			fmt.Fprintf(&b, "  since %s was %s: %s; %s\n", q.ID, stoodWord(q), overtakenWords(o, q.Session, at), o.Next)
		}
	}
	return b.String()
}

// writeStatusBlock renders one batch session as a compact block leading with
// its view (or label when unread/gone) and omitting empty fields, so status
// fits narrow screens and agent context without horizontal table padding.
func writeStatusBlock(b *strings.Builder, r Row, zone *time.Location, now time.Time) {
	head := r.Label
	if r.Error == "" && r.View.Session != "" {
		head = r.View.String()
	}
	var meta []string
	if r.Window != "" {
		meta = append(meta, "win "+r.Window)
	}
	if short := rex.Short(r.Block); short != "" {
		meta = append(meta, short)
	}
	if r.Harness != "" && r.Harness != harness.Claude {
		meta = append(meta, r.Harness)
	}
	if r.Error != "" {
		meta = append(meta, string(r.State))
	} else {
		meta = append(meta, string(r.State)+" "+ago(r.For))
		if r.Input != "" && r.Input != turn.InputEmpty {
			meta = append(meta, "input: "+string(r.Input))
		}
	}
	fmt.Fprintf(b, "%s  [%s]\n", head, strings.Join(meta, " · "))
	if r.Error != "" {
		if r.LastSent != "" {
			fmt.Fprintf(b, "  sent:  %s\n", r.LastSent)
		}
		if r.Watch != "" {
			fmt.Fprintf(b, "  wake:  %s\n", r.Watch)
		}
		fmt.Fprintf(b, "  error: %s\n", r.Error)
		return
	}
	if stage := r.stage(); stage != "" {
		fmt.Fprintf(b, "  stage: %s\n", stage)
	}
	if pr := prText(r); pr != "" {
		fmt.Fprintf(b, "  pr:    %s\n", pr)
	}
	if sent := r.LastSent; sent != "" {
		if !r.SentAt.IsZero() {
			sent += " " + clock(r.SentAt, zone, now)
		}
		fmt.Fprintf(b, "  sent:  %s\n", sent)
	}
	if r.Watch != "" {
		fmt.Fprintf(b, "  wake:  %s\n", r.Watch)
	}
}

// clock is a time as drive prints it: the hour alone today, with the date
// otherwise.
func clock(t time.Time, zone *time.Location, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	t, now = t.In(zone), now.In(zone)
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04")
	}
	return t.Format("01-02 15:04")
}

// jobAge is how long a background job has run, after "a background job of
// its runs": a reply that says "eleven minutes in" beside a job two hours
// old is a job to ask about, and one driver heard of a hung suite six hours
// late for want of it (2026-11-14). "" when either time is unknown.
func jobAge(j session.Shell, now time.Time) string {
	if j.Started.IsZero() || now.IsZero() {
		return ""
	}
	return ", " + ago(now.Sub(j.Started)) + " so far"
}

// ago is how long ago something was, as status's FOR column and every
// message give it.
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// unreadStages is a line per reason stages and pull requests were not read,
// naming the sessions: their empty cells would read as none.
func unreadStages(rows []Row) []string {
	var whys []string
	of := map[string][]string{}
	for _, r := range rows {
		if r.Summary.Err == nil {
			continue
		}
		why := firstLine(r.Summary.Err.Error())
		if of[why] == nil {
			whys = append(whys, why)
		}
		of[why] = append(of[why], r.Label)
	}
	var lines []string
	for _, why := range whys {
		lines = append(lines, fmt.Sprintf("stages and pull requests not read for %s: %s", strings.Join(of[why], ", "), why))
	}
	return lines
}

// stage is the row's STAGE cell, "" for a session with no step or none read.
func (r Row) stage() string {
	st, ok := stageNow(r.Summary.Summary)
	if !ok {
		return ""
	}
	return st.cell()
}

func prText(r Row) string {
	switch {
	case r.PR != nil:
		pr := r.PR
		s := fmt.Sprintf("#%d %s", pr.Number, strings.ToLower(pr.State))
		if pr.Draft {
			s += " draft"
		}
		if pr.State == "OPEN" {
			s += fmt.Sprintf(": %d pass", pr.Passed)
			if pr.Failed > 0 {
				s += fmt.Sprintf(", %d fail", pr.Failed)
			}
			if pr.Pending > 0 {
				s += fmt.Sprintf(", %d pending", pr.Pending)
			}
			if pr.Merge != "" {
				s += ", " + strings.ToLower(pr.Merge)
			}
		}
		return s
	case r.Summary.PR != nil:
		return fmt.Sprintf("#%d (%s)", r.Summary.PR.Number, r.PRErr)
	}
	return ""
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// LogText is what log prints: a line per event, in the batch's zone.
func LogText(b *batch.Batch, evs []batch.Event, now time.Time) string {
	var out strings.Builder
	zone := b.Zone()
	for _, e := range evs {
		if e.Kind == batch.KindSeen || e.Kind == batch.KindAfterWake {
			continue // bookkeeping, not what happened to a session
		}
		fmt.Fprintf(&out, "%s  %-12s %-8s %s\n", clock(e.At, zone, now), e.Kind, e.Session, describe(e, zone))
	}
	return out.String()
}

// describe is an event as the log tells it.
func describe(e batch.Event, zone *time.Location) string {
	switch e.Kind {
	case batch.KindPosting:
		s := e.Why
		if !e.Due.IsZero() {
			s += ", due " + e.Due.In(zone).Format("15:04")
		}
		if e.HeldBy != "" {
			s += ", held by " + e.HeldBy
		}
		if e.Via != "" {
			s += ", carried by " + e.Via + "'s wake"
		}
		return s
	case batch.KindSend:
		s := e.Outcome + ": " + clip(stepOf(e), 100)
		if e.Key != "" {
			s = e.Outcome + ": snippet " + e.Key
		}
		if e.Hold != "" {
			s += " (holds " + e.Hold + ")"
		}
		return s
	case batch.KindSendIntent:
		return clip(stepOf(e), 100)
	case batch.KindOpenIntent:
		if e.Goal != "" {
			return clip(openWords(e), 100) + " (goal: " + clip(e.Goal, 100) + ")"
		}
		return clip(openWords(e), 100)
	case batch.KindYield:
		return e.Reason
	case batch.KindOpen, batch.KindAdopt:
		if e.Harness != "" {
			return fmt.Sprintf("block %s, on %s, %s", rex.Short(e.Block), e.Harness, e.Dir) // agy and codex run on no account drive names
		}
		return fmt.Sprintf("block %s, account %s, %s", rex.Short(e.Block), e.Account, e.Dir)
	case batch.KindRespond:
		s := e.Action + " " + clip(e.Call, 100)
		if e.Outcome != "" {
			s += " → " + e.Outcome
		}
		return s
	case batch.KindWake:
		what := orDash(e.Outcome)
		if e.Session == "" {
			what = "timer " + e.Note
			if strings.HasPrefix(e.Note, watchdogNote) {
				what = clip(e.Note, 140)
			}
		}
		if !e.Delivered() && e.Reason != "" {
			return what + ", post failed: " + e.Reason
		}
		if e.Via != "" {
			return fmt.Sprintf("%s, carried by %s's wake", what, e.Via)
		}
		if e.Inbox {
			return what + ", left for the listener"
		}
		return fmt.Sprintf("%s, posted (http %d, try %d)", what, e.HTTP, e.Try)
	case batch.KindTold:
		what := "told the driver: " + e.Outcome
		if e.Outcome == batch.NoticeDoorbell {
			what = "rang the driver in block " + rex.Short(e.Block) + ": wakes waited and no listener ran"
		}
		if e.Reason != "" {
			what += ", and it failed: " + e.Reason
		}
		return what
	case batch.KindTaken:
		return "the listener took the wakes left for it"
	case batch.KindDriver:
		return fmt.Sprintf("Claude Code session %s in block %s drives this batch", e.SID, rex.Short(e.Block))
	case batch.KindCleanup:
		what := "branch " + e.Branch + ": " + e.Outcome
		if e.Branch == "" {
			what = "left nothing"
		}
		if e.Reason != "" {
			what += " (" + clip(e.Reason, 120) + ")"
		}
		return what
	case batch.KindGrant:
		return e.ID + " " + e.Scope + " — " + e.Source
	case batch.KindAsk:
		replaces := ""
		if e.Ref != "" {
			replaces = "; replaces " + e.Ref
		}
		return e.ID + " " + e.Question + " (recommends: " + e.Recommendation + "; unanswered: " + e.IfUnanswered + replaces + ")"
	case batch.KindRestate:
		switch {
		case e.Session != "" && e.IfUnanswered != "":
			return e.Ref + " moved to " + e.Session + "; unanswered: " + e.IfUnanswered
		case e.Session != "":
			return e.Ref + " moved to " + e.Session
		}
		return e.Ref + " unanswered: " + e.IfUnanswered
	case batch.KindAnswer:
		ex := ""
		if e.Explained {
			ex = ", needed explaining"
		}
		return e.Ref + " " + e.Took + ex + " — " + e.Source
	case batch.KindNote:
		return e.Note
	case batch.KindGoal:
		return e.Goal
	case batch.KindRefused, batch.KindFailure, batch.KindPark:
		return clip(e.Reason, 140)
	case batch.KindFree:
		return e.Hold + ": " + clip(e.Reason, 140)
	case batch.KindWakeStop:
		return "stopped by watch --stop-all"
	case batch.KindLimit:
		return fmt.Sprintf("account %s at its usage limit %s", e.Account, untilWords(e.Due, zone))
	}
	return clip(e.Note+" "+e.Reason, 140)
}

// Text is what metrics prints.
func (m *Metrics) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "batch %s, %s → %s, %d sessions\n", m.Batch, m.From.In(m.Zone).Format("01-02 15:04"), m.To.In(m.Zone).Format("01-02 15:04 MST"), m.Sessions)
	fmt.Fprintf(&b, "asks: %d (%d answered, %d open); took the recommendation %d, amended %d, delegated %d, moot %d; needed explaining %d\n",
		m.Asks, m.Answered, m.Unanswered, m.Took["recommended"], m.Took["amended"], m.Took["delegated"], m.Took["moot"], m.Explained)
	fmt.Fprintf(&b, "owner wait: %s in all, median answer %s", m.OwnerWait.Round(time.Minute), m.MedianAnswer.Round(time.Minute))
	if len(m.Merged) > 0 {
		fmt.Fprintf(&b, ", %s per merged change", m.PerMerge.Round(time.Minute))
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "merged: %d", len(m.Merged))
	for _, p := range m.Merged {
		if p.Number == 0 {
			what := p.Branch
			if what == "" {
				what = p.Commit[:min(7, len(p.Commit))]
			}
			fmt.Fprintf(&b, " %s %s, no pull request (%s)", filepath.Base(p.Repo), what, strings.Join(p.Sessions, ", "))
			continue
		}
		fmt.Fprintf(&b, " %s#%d (%s)", p.Repo, p.Number, strings.Join(p.Sessions, ", "))
	}
	if m.Unread > 0 {
		fmt.Fprintf(&b, "; %d session(s) whose progress could not be read, so this may be short", m.Unread)
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "sends: %d — %d the owner's snippets, %d slash commands typed, %d the driver's own words; %d retyped after a lost start, %d left garbled, %d received as something else; %d with delivery unknown\n",
		m.Sends, m.Snippets, m.Commands, m.OwnWords, m.Recovered, m.Garbled, m.Other, m.Unknown)
	if len(m.ByKey) > 0 {
		var keys []string
		for k, n := range m.ByKey {
			keys = append(keys, fmt.Sprintf("%s %d", k, n))
		}
		sort.Strings(keys)
		fmt.Fprintf(&b, "snippets: %s\n", strings.Join(keys, ", "))
	}
	fmt.Fprintf(&b, "wakes: %d posted for sessions and %d for timers or the watchdog, %d failed; %d carried by another session's post\n",
		m.Wakes, m.Timers, m.WakeFails, m.Carried)
	fmt.Fprintf(&b, "what each session's wake drew before its next or the batch's end: %d a step, a prompt answered, a park or a close; %d a driver's run that left the session as it was; %d no trace of a run\n",
		m.WakesActedOn, m.WakesHeardOnly, m.WakesUntraced)
	if len(m.ByWhy) > 0 {
		var causes []string
		for _, why := range slices.Sorted(maps.Keys(m.ByWhy)) {
			causes = append(causes, fmt.Sprintf("%s %d", why, m.ByWhy[why]))
		}
		fmt.Fprintf(&b, "wakes by cause: %s\n", strings.Join(causes, ", "))
	}
	fmt.Fprintf(&b, "turns left unwatched: %d (a send or respond that no wake, park or close of its session followed)\n", m.Unwatched)
	if len(m.Refusals) > 0 {
		var rs []string
		for k, n := range m.Refusals {
			rs = append(rs, fmt.Sprintf("%s %d", k, n))
		}
		sort.Strings(rs)
		fmt.Fprintf(&b, "refused: %s\n", strings.Join(rs, ", "))
	}
	for _, f := range m.Failures {
		fmt.Fprintf(&b, "failure: %s\n", f)
	}
	return b.String()
}

// Text is what batch new prints.
func (st *Started) Text() string {
	s := fmt.Sprintf("batch %s started and current (%s)\n", st.Batch.Meta.Name, st.Batch.Dir)
	if driver := batch.DriverOf(st.Batch.Meta); driver != "" {
		s = fmt.Sprintf("batch %s started, driver %s's current batch (%s)\n", st.Batch.Meta.Name, driver, st.Batch.Dir)
	}
	if st.RexStarted {
		s += fmt.Sprintf("started Rex session %s for its sessions\n", st.Batch.Meta.RexSession)
	}
	if st.Stopped > 0 {
		s += fmt.Sprintf("stopped %d watches of batch %s\n", st.Stopped, st.Prev.Meta.Name)
	}
	if st.StopErr != nil {
		s += fmt.Sprintf("watches of batch %s still run: %v\n", st.Prev.Meta.Name, st.StopErr)
	}
	if nw := st.NoWebhook; nw != nil {
		s += fmt.Sprintf("no wake can start until %s holds a URL\nnext: %s\n", nw.path, nw.next(st.ThenArm))
	}
	if r := st.Driver; r != nil {
		s += fmt.Sprintf("this Claude Code session (%s, block %s) drives it: each wake waits in the batch for its listener\nnext: keep one listener running, in the background: %s\n", r.SID, rex.Short(r.Block), st.Listen)
	}
	return s
}

// Text is what batch end prints.
func (e *Ended) Text() string {
	return fmt.Sprintf("batch %s ended; stopped %d watches and timers\n", e.Batch.Meta.Name, e.Stopped)
}

// BatchText is what batch prints of the batch it acts in.
func BatchText(b *batch.Batch, ended time.Time) string {
	evs, _ := b.Events()
	driver := ""
	if name := batch.DriverOf(b.Meta); name != "" {
		driver = " · driver " + name
	}
	if !ended.IsZero() {
		driver += " · ended " + ended.In(b.Zone()).Format("2006-01-02 15:04 MST")
	}
	return fmt.Sprintf("batch %s, started %s%s · wakes: %s · Rex session %s · zone %s · %d sessions · %s\n", b.Meta.Name,
		b.Meta.Started.In(b.Zone()).Format("2006-01-02 15:04 MST"), driver, b.Meta.Wake, orDash(b.Meta.RexSession),
		orDash(b.Meta.TZ), len(batch.Members(evs)), b.Dir)
}

// BatchesText is what batch list prints: each driver's current batch
// starred, and each batch's driver where it names one.
func BatchesText(metas []batch.Meta, drivers batch.Drivers) string {
	current := map[string]bool{}
	for _, name := range drivers.Current {
		current[name] = true
	}
	var b strings.Builder
	for _, m := range metas {
		mark := " "
		if current[m.Name] {
			mark = "*"
		}
		fmt.Fprintf(&b, "%s %s  ", mark, m.Name)
		if driver := batch.DriverOf(m); driver != "" {
			fmt.Fprintf(&b, "driver %s  ", driver)
		}
		fmt.Fprintf(&b, "started %s  wakes: %s", m.Started.Local().Format("2006-01-02 15:04"), m.Wake)
		if at, ok := drivers.Ended[m.Name]; ok {
			fmt.Fprintf(&b, "  ended %s", at.Local().Format("2006-01-02 15:04"))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// intentWords is what an intent set out to do, in a few words.
func intentWords(e batch.Event) string {
	if e.Kind == batch.KindOpenIntent {
		return openWords(e)
	}
	return e.Text
}

// Text is what closing a gone session prints: that it closed, what became
// of its block, and the open that brings it back, should that not have been
// its end.
func (c *ClosedGone) Text() string {
	return fmt.Sprintf("closed %s, which was gone: %s\nif that was not its end, %s\n", c.Label, c.Block, c.Back)
}
