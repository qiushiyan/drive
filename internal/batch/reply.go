package batch

import "time"

// A reply is what the owner submitted on the page for one batch: one row
// holding every answer of that submission, so a reader meets the whole of
// it or none. It answers no ask in the record's sense: the ask stays open
// until its driver records what the owner decided and sends what follows.
// A later reply to the same ask replaces the earlier one for what stands,
// and both stay in the log as submitted.

// Said is the owner's words to one ask in a reply.
type Said struct {
	Ask string `json:"ask"`
	// Stood is when the ask last stood as the page showed it (Ask.Stood),
	// so the words are read against the question they were written under.
	Stood       time.Time `json:"stood"`
	Words       string    `json:"words,omitempty"`
	Recommended bool      `json:"recommended,omitempty"` // the owner ticked the recommendation
}

// Standing is the owner's newest reply to an ask as it stands now.
type Standing struct {
	Said
	Reply string    // the reply's id, such as R2
	At    time.Time // when it was submitted
	By    string    // who submitted it
	// Read is when a listener's take printed it for the driver; zero while
	// it waits for one.
	Read time.Time
}

// replies marks each ask's standing reply as Records walks the log.
type replies struct {
	order   map[string]int // a reply's place among the replies
	waiting []*Standing    // not yet named by a take
}

func (r *replies) add(e Event, byID map[string]*Ask) {
	if r.order == nil {
		r.order = map[string]int{}
	}
	r.order[e.ID] = len(r.order) + 1
	for _, s := range e.Answers {
		a := byID[s.Ask]
		if a == nil {
			continue
		}
		a.Said = &Standing{Said: s, Reply: e.ID, At: e.At, By: e.Source}
		r.waiting = append(r.waiting, a.Said)
	}
}

// take marks what a listener's take printed: every reply up to the one it names.
func (r *replies) take(e Event) {
	upTo, ok := r.order[e.Ref]
	if !ok {
		return
	}
	left := r.waiting[:0]
	for _, s := range r.waiting {
		if r.order[s.Reply] <= upTo {
			s.Read = e.At
		} else {
			left = append(left, s)
		}
	}
	r.waiting = left
}
