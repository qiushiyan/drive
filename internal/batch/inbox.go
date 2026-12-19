package batch

// A session batch's driver is a Claude Code session, which no webhook
// reaches: each wake is left in the log, and the driver's listener takes
// every wake left since the last it took. A wake left is delivered, as a
// webhook's 200 is; neither says the driver heard it, which only a later
// command of the driver's own says.

import "slices"

// TakenResumed marks a take that woke no driver. Every session was
// working again with a watch on it, so the same listener kept waiting.
const TakenResumed = "resumed"

// Registration is the Claude Code session on record as a session batch's
// driver. It is that conversation; the block it registered in is where it ran
// then, since its tab can be reopened in another, so where it runs now is
// driverAt's to say (internal/drive/driver.go).
type Registration struct {
	SID          string
	RegisteredIn string
	Handoffs     int // changes of conversation, excluding moves of the same driver
}

// Driving is the Claude Code session that drives a session batch: its newest
// registration, which a batch new or a batch use from that session wrote.
func Driving(evs []Event) (Registration, bool) {
	var reg Registration
	registered := false
	for i := range evs {
		e := &evs[i]
		if e.Kind != KindDriver {
			continue
		}
		if registered && e.SID != reg.SID {
			reg.Handoffs++
		}
		reg.SID, reg.RegisteredIn = e.SID, e.Block
		registered = true
	}
	return reg, registered
}

// Untaken is every wake left for the batch's listener since it last took
// them, oldest first: the endings a post carried too, each under its own
// session.
func Untaken(evs []Event) []Event {
	var out []Event
	for i := len(evs) - 1; i >= 0; i-- {
		e := &evs[i]
		if e.Kind == KindTaken {
			break
		}
		if e.Kind == KindWake && e.Inbox {
			out = append(out, *e)
		}
	}
	slices.Reverse(out)
	return out
}
