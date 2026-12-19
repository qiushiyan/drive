package drive

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
)

// splitAsks keeps the brief, status and page in record order. Replacing
// an ask records an answer on the old one in the same append.
func splitAsks(asks []*batch.Ask) (open, answered []*batch.Ask) {
	for _, a := range asks {
		if a.Answer == nil {
			open = append(open, a)
		} else {
			answered = append(answered, a)
		}
	}
	return
}

// Brief reads only the batch record. A take is no evidence the owner saw
// a question, so the caller names the questions to show in full.
func (d *Driver) Brief(ids []string) (string, error) {
	b, err := d.Batch()
	if err != nil {
		return "", err
	}
	evs, err := b.Events()
	if err != nil {
		return "", err
	}
	_, asks, _ := batch.Records(evs)
	open, _ := splitAsks(asks)
	for _, id := range ids {
		if !slices.ContainsFunc(open, func(a *batch.Ask) bool { return a.ID == id }) {
			return "", &Refused{Reason: fmt.Sprintf("%s is not an open ask in batch %s", id, b.Meta.Name),
				Next: "read every open ask with " + d.run("brief")}
		}
	}
	if len(open) == 0 {
		return "No open questions in batch " + b.Meta.Name + ".\n", nil
	}
	now, zone := d.now(), b.Zone()
	members := batch.Members(evs)
	var full, reminders, replied strings.Builder
	fmt.Fprintf(&full, "Needs you · %s\n", b.Meta.Name)
	for _, a := range open {
		head := askHead(a, batch.Find(members, a.Session), now, zone)
		if a.Said != nil && !slices.Contains(ids, a.ID) {
			replied.WriteString(reminder(a, head)) // the owner's part is done
		} else if len(ids) == 0 || slices.Contains(ids, a.ID) {
			fmt.Fprintf(&full, "\n%s\n%s\n", head, a.Question)
			if a.Recommendation != "" {
				fmt.Fprintf(&full, "Recommended — %s\n", a.Recommendation)
			}
			fmt.Fprintf(&full, "If unanswered — %s\n", a.IfUnanswered)
		} else {
			reminders.WriteString(reminder(a, head))
		}
	}
	if reminders.Len() > 0 {
		full.WriteString("\n" + stillOpenHead + "\n")
		full.WriteString(reminders.String())
	}
	if replied.Len() > 0 {
		full.WriteString("\n" + repliedHead + "\n")
		full.WriteString(replied.String())
	}
	return full.String(), nil
}

const stillOpenHead = "Still open · what happens while you decide"

// repliedHead is over the open asks the owner replied to on the page, which
// wait on their driver to settle and no longer on the owner.
const repliedHead = "You replied on the page · the driver settles these"

// Remaining is what an answer leaves the owner, a line per open ask: a
// driver relays it in one line rather than printing a brief again.
func (d *Driver) Remaining() string {
	b, err := d.Batch()
	if err != nil {
		return ""
	}
	evs, err := b.Events()
	if err != nil {
		return ""
	}
	_, asks, _ := batch.Records(evs)
	open, _ := splitAsks(asks)
	if len(open) == 0 {
		return "No open questions in batch " + b.Meta.Name + ".\n"
	}
	now, zone := d.now(), b.Zone()
	members := batch.Members(evs)
	var waits, replied strings.Builder
	for _, a := range open {
		line := reminder(a, askHead(a, batch.Find(members, a.Session), now, zone))
		if a.Said != nil {
			replied.WriteString(line)
		} else {
			waits.WriteString(line)
		}
	}
	var out strings.Builder
	if waits.Len() > 0 {
		out.WriteString(stillOpenHead + "\n" + waits.String())
	}
	if replied.Len() > 0 {
		out.WriteString(repliedHead + "\n" + replied.String())
	}
	return out.String()
}

// BriefNext is what follows a question recorded or restated: the owner hears
// a turn's questions together, once every one of them is on record.
func (d *Driver) BriefNext(id string) string {
	return "once this turn's questions are all recorded, show them to the owner in one message: " + d.run("brief", id) + ", adding the IDs of any others you recorded"
}

// askHead is an ask's line of facts: its ID, the session it sits with, how
// long it has stood, what it replaces, and what waiting on it costs as the
// record shows it.
func askHead(a *batch.Ask, m *batch.Member, now time.Time, zone *time.Location) string {
	parts := []string{a.ID, cmp.Or(a.Session, "batch"), askAge(a, now)}
	if a.Ref != "" {
		parts = append(parts, "replaces "+a.Ref)
	}
	if a.Said != nil {
		parts = append(parts, "you replied on the page "+clock(a.Said.At, zone, now))
	}
	if w := meanwhile(a, m, now, zone); w != "" {
		parts = append(parts, w)
	}
	return strings.Join(parts, " · ")
}

// meanwhile is what the record says the ask's session does while the ask
// waits: closed since, parked, with its owner, or given a step since. A
// driver's words in --if-unanswered date from the ask; these read the log as
// it stands, with no live read.
func meanwhile(a *batch.Ask, m *batch.Member, now time.Time, zone *time.Location) string {
	if m == nil {
		return ""
	}
	switch {
	case m.Closed:
		if o := overtakenOf(a, m, nil, nil); !o.Closed.IsZero() {
			return "session closed since " + stoodWord(a)
		}
		return ""
	case m.Stand.Custody == batch.Parked:
		w := "parked for " + ago(now.Sub(m.Stand.At))
		if !m.Stand.Until.IsZero() {
			w += ", next look " + clock(m.Stand.Until, zone, now)
		}
		return w
	case m.Stand.Custody == batch.Yielded:
		return "with you for " + ago(now.Sub(m.Stand.At))
	case m.LastSend != nil && batch.Delivered(m.LastSend.Outcome) && m.LastSend.At.After(a.Stood()):
		return "step sent " + ago(now.Sub(m.LastSend.At)) + " ago"
	}
	return ""
}

// reminder is an ask on one line, behind its head.
func reminder(a *batch.Ask, head string) string {
	return fmt.Sprintf("%s · %s · %s\n", head, clip(oneLine(a.Question), 80), oneLine(a.IfUnanswered))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func askAge(a *batch.Ask, now time.Time) string {
	age := ago(now.Sub(a.At))
	if a.Restated != nil {
		age += ", restated " + ago(now.Sub(a.Restated.At))
	}
	return age
}
