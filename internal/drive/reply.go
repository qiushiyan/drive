package drive

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qiushiyan/drive/internal/batch"
)

// PageAnswer is one ask's fields of the page's form: the owner's words, and
// what the page showed them when they wrote, which a submission is checked
// against.
type PageAnswer struct {
	batch.Said
	Seen string // the standing reply the page showed for the ask, "" for none
}

// replyLimit is the most characters one answer holds, well past anything
// the owner types and short of a paste that fills a driver's context.
const replyLimit = 8000

// Reply records what the owner submitted on the page for this batch, as one
// row, and leaves it for the driver's listener. Every answer is checked
// against the log under the batch's lock first, so a question that changed
// since the page was drawn, or an open one with no reply left blank, refuses
// the whole submission and records nothing.
// It closes no ask: what the owner's words decide, and the step they lead
// to, is the driver's to record.
func (d *Driver) Reply(by string, answers []PageAnswer) (string, error) {
	b, err := d.Batch()
	if err != nil {
		return "", err
	}
	if b.Meta.Wake != batch.WakeSession {
		return "", &Refused{Reason: fmt.Sprintf("batch %s has no listener to read a reply (wake: %s): answer its driver where you talk to it", b.Meta.Name, b.Meta.Wake)}
	}
	if len(answers) == 0 {
		return "", &Refused{Reason: "no answer was written for batch " + b.Meta.Name}
	}
	id := ""
	err = b.Locked(func(evs []batch.Event) error {
		_, asks, _ := batch.Records(evs)
		byID := map[string]*batch.Ask{}
		for _, a := range asks {
			byID[a.ID] = a
		}
		zone := b.Zone()
		var changed []string
		row := batch.Event{At: d.now(), Kind: batch.KindReply, ID: batch.NextID(evs, batch.KindReply, "R"), Source: by}
		for _, in := range answers {
			in.Words = strings.TrimSpace(in.Words)
			a := byID[in.Ask]
			switch {
			case a == nil:
				changed = append(changed, in.Ask+" is not a question of this batch")
			case a.Answer != nil:
				changed = append(changed, fmt.Sprintf("%s was settled at %s (%s)", a.ID, a.Answer.At.In(zone).Format("15:04"), a.Answer.Took))
			case !in.Stood.Equal(a.Stood()):
				changed = append(changed, fmt.Sprintf("%s was restated at %s", a.ID, a.Stood().In(zone).Format("15:04")))
			case a.Said != nil && a.Said.Reply != in.Seen:
				changed = append(changed, fmt.Sprintf("%s has a reply sent at %s that this page did not show", a.ID, a.Said.At.In(zone).Format("15:04")))
			case in.Words == "" && !in.Recommended:
				changed = append(changed, a.ID+" has no answer written")
			case in.Recommended && a.Recommendation == "":
				changed = append(changed, a.ID+" has no recommendation to take")
			case utf8.RuneCountInString(in.Words) > replyLimit:
				changed = append(changed, fmt.Sprintf("the answer to %s is over %d characters", a.ID, replyLimit))
			}
			row.Answers = append(row.Answers, in.Said)
		}
		// The page asks for every open question at once, so the driver gets
		// the owner's whole mind in one reply: one left blank refuses the lot.
		for _, a := range asks {
			if a.Answer == nil && a.Said == nil && !slices.ContainsFunc(answers, func(in PageAnswer) bool { return in.Ask == a.ID }) {
				changed = append(changed, a.ID+" is left blank, and every open question of the batch is answered together")
			}
		}
		if len(changed) > 0 {
			return &Refused{Reason: "nothing was sent: " + strings.Join(changed, "; ")}
		}
		id = row.ID
		return b.Append(row)
	})
	return id, err
}

// saidWords is the owner's answer to one ask as a driver and the page read it.
func saidWords(s batch.Said) string {
	switch {
	case s.Recommended && s.Words == "":
		return "took the recommendation"
	case s.Recommended:
		return "took the recommendation, adding: " + s.Words
	}
	return s.Words
}

// repliesText is what a listener prints of the owner's replies it takes:
// each as submitted, every answer beside its question, with what happened to
// the ask since, then the open asks no reply covers and what to run. The
// driver reads all of it before acting on any part, since one answer can
// bear on another's step.
func (d *Driver) repliesText(b *batch.Batch, evs, rs []batch.Event) string {
	_, asks, _ := batch.Records(evs)
	byID := map[string]*batch.Ask{}
	for _, a := range asks {
		byID[a.ID] = a
	}
	zone := b.Zone()
	var out strings.Builder
	example := ""
	for i, r := range rs {
		if i > 0 {
			out.WriteString("  ")
		}
		// An answer to an ask the owner replied to before changes a decision
		// its driver may have read, or planned from: it says so, by the ask.
		earlier := map[string]batch.Event{}
		var changes []string
		for _, s := range r.Answers {
			if prior, ok := replyBefore(evs, r, s.Ask); ok {
				earlier[s.Ask] = prior
				changes = append(changes, s.Ask)
			}
		}
		changing := ""
		if len(changes) > 0 {
			changing = ", changing their earlier reply to " + strings.Join(changes, ", ")
		}
		fmt.Fprintf(&out, "the owner replied on the page at %s (%s%s), %s%s. Read every answer before acting on any:\n",
			r.At.In(zone).Format("15:04"), r.ID, by(r.Source), plural(len(r.Answers), "answer"), changing)
		for _, s := range r.Answers {
			a := byID[s.Ask]
			if a == nil {
				continue
			}
			fmt.Fprintf(&out, "  %s · %s · %s\n", a.ID, cmp.Or(a.Session, "batch"), oneLine(a.Question))
			if a.Recommendation != "" {
				fmt.Fprintf(&out, "    recommended: %s\n", oneLine(a.Recommendation))
			}
			fmt.Fprintf(&out, "    the owner: %s\n", indentRest(saidWords(s), "      "))
			if prior, ok := earlier[s.Ask]; ok {
				for _, was := range prior.Answers {
					if was.Ask == s.Ask {
						fmt.Fprintf(&out, "    this changes their reply of %s (%s), which said: %s\n", prior.At.In(zone).Format("15:04"), prior.ID, indentRest(saidWords(was), "      "))
					}
				}
			}
			switch {
			case a.Answer != nil:
				fmt.Fprintf(&out, "    no longer open: settled at %s (%s)\n", a.Answer.At.In(zone).Format("15:04"), a.Answer.Took)
			case a.Said == nil:
				out.WriteString("    restated since, so this answers the question as it stood before\n")
			case a.Said.Reply != r.ID:
				fmt.Fprintf(&out, "    replaced by the owner's later reply %s, below\n", a.Said.Reply)
			default:
				example = cmp.Or(example, a.ID)
			}
		}
	}
	var none []string
	for _, a := range asks {
		if a.Answer == nil && a.Said == nil {
			none = append(none, fmt.Sprintf("%s (%s)", a.ID, clip(oneLine(a.Question), 80)))
		}
	}
	if len(none) > 0 {
		fmt.Fprintf(&out, "  open with no reply, still the owner's: %s\n", strings.Join(none, ", "))
	}
	if example != "" {
		fmt.Fprintf(&out, "  next for the reply: settle each ask it answers, one step where a session's answers go together, and ask again where the words leave the decision unclear: %s (--took amended, delegated or moot as it went; no step for an ask that needs none)",
			d.run("record", "answer", example, "--source", "WORDS", "--took", "recommended", text("…")))
	}
	return strings.TrimSuffix(out.String(), "\n")
}

// replyBefore is the newest reply ahead of r in the log that answered ask.
func replyBefore(evs []batch.Event, r batch.Event, ask string) (batch.Event, bool) {
	var prior batch.Event
	found := false
	for _, e := range evs {
		if e.Kind != batch.KindReply {
			continue
		}
		if e.ID == r.ID {
			break
		}
		if slices.ContainsFunc(e.Answers, func(s batch.Said) bool { return s.Ask == ask }) {
			prior, found = e, true
		}
	}
	return prior, found
}

func by(who string) string {
	if who == "" {
		return ""
	}
	return ", " + who
}

// indentRest keeps a multi-line answer under its first line.
func indentRest(s, pad string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n"+pad)
}

// replyStands says where an ask's standing reply is, for a reader of the
// record: "" when the owner has not replied on the page.
func replyStands(a *batch.Ask, zone *time.Location) string {
	s := a.Said
	if s == nil {
		return ""
	}
	if s.Read.IsZero() {
		return fmt.Sprintf("the owner replied on the page at %s (%s), waiting for the driver's listener", s.At.In(zone).Format("15:04"), s.Reply)
	}
	return fmt.Sprintf("the owner replied on the page at %s (%s), read by the driver's listener at %s", s.At.In(zone).Format("15:04"), s.Reply, s.Read.In(zone).Format("15:04"))
}
