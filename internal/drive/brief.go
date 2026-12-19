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
	now := d.now()
	members := batch.Members(evs)
	var full, reminders strings.Builder
	fmt.Fprintf(&full, "Needs you · %s\n", b.Meta.Name)
	for _, a := range open {
		head := strings.Join([]string{a.ID, cmp.Or(a.Session, "batch"), askAge(a, now)}, " · ")
		if a.Ref != "" {
			head += " · replaces " + a.Ref
		}
		if o := overtakenOf(a, batch.Find(members, a.Session), nil, nil); !o.Closed.IsZero() {
			head += " · session closed since " + stoodWord(a)
		}
		if len(ids) == 0 || slices.Contains(ids, a.ID) {
			fmt.Fprintf(&full, "\n%s\n%s\n", head, a.Question)
			if a.Recommendation != "" {
				fmt.Fprintf(&full, "Recommended — %s\n", a.Recommendation)
			}
			fmt.Fprintf(&full, "If unanswered — %s\n", a.IfUnanswered)
		} else {
			fmt.Fprintf(&reminders, "%s · %s · %s\n", head, clip(oneLine(a.Question), 80), oneLine(a.IfUnanswered))
		}
	}
	if reminders.Len() > 0 {
		full.WriteString("\nStill open · what happens while you decide\n")
		full.WriteString(reminders.String())
	}
	return full.String(), nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func askAge(a *batch.Ask, now time.Time) string {
	age := ago(now.Sub(a.At))
	if a.Restated != nil {
		age += ", restated " + ago(now.Sub(a.Restated.At))
	}
	return age
}
