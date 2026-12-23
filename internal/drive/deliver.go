package drive

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/session"
	"github.com/qiushiyan/drive/internal/skill"
	"github.com/qiushiyan/drive/internal/turn"
)

const pad = "        "

// deliver replaces the box with a step and confirms its arrival in the
// transcript. Again is the command that sent it. Typing sometimes
// drops a line's first characters, which come back as a line break; a
// step's garbled turn is then taken back and the line typed again behind
// eight spaces, which absorb the loss and change nothing a session reads. A
// slash command is never padded: behind spaces it is words, so it is typed
// again as it is.
func (a *action) deliver(line, again string) (string, error) {
	d, o := a.d, a.o
	if err := a.prepare(again); err != nil {
		return "", err
	}
	outcome, got, err := a.typeStep(line)
	if err != nil || got == nil {
		return outcome, err
	}
	// Take the garbled turn back only while it is the one running: Ctrl+C
	// stops whatever turn is, and once that turn ended its work is done. Rex
	// can hear a turn start after the transcript shows its prompt.
	d.sleep(d.poll() / 2)
	block := o.Session.Block
	s, err := session.Locate(d.Term, d.Host, block, o.Session.ID)
	var f turn.Frontier
	if err == nil {
		f, err = s.Frontier()
	}
	if p := f.Newest(); err != nil || p == nil || p.ID != got.ID || p.Queued || turnState(s, f) != Working {
		return batch.SendGarbled, &Failed{What: fmt.Sprintf("%s received the line without its start (%q), and that turn is not one drive can take back", o.Label, clip(got.Text, 120)),
			Next: fmt.Sprintf("read what it made of it (%s) before sending the step again", d.run("read", o.Label))}
	}
	keys, err := a.interruptKeys()
	if err == nil {
		err = a.press(keys...)
	}
	stopped := false
	for i := 0; err == nil && i < 5 && !stopped; i++ {
		d.sleep(d.poll())
		if s, lerr := session.Locate(d.Term, d.Host, block, o.Session.ID); lerr == nil {
			if f, ferr := s.Frontier(); ferr == nil {
				stopped = turnState(s, f) != Working
			}
		}
	}
	if !stopped {
		// Typed again over a turn still working, the line would reach it
		// as a step mid-turn.
		return batch.SendGarbled, &Failed{What: fmt.Sprintf("%s received the line without its start (%q), and the turn it started did not stop", o.Label, clip(got.Text, 120)),
			Next: fmt.Sprintf("read what it made of it (%s); interrupt it if it works on the wrong thing: %s", d.run("read", o.Label), d.run("respond", viewNow(o), "interrupt"))}
	}
	// The interrupt can leave the garbled line in the box.
	if err := a.prepare(again); err != nil {
		return batch.SendGarbled, err
	}
	retype := line
	if o.Session.Spec().PadOnRetry && skill.Command(line) == "" {
		retype = pad + line
	}
	outcome, got, err = a.typeStep(retype)
	if err != nil {
		return outcome, err
	}
	if got != nil {
		return batch.SendGarbled, &Failed{What: fmt.Sprintf("%s lost the start of the line twice; it last received %q", o.Label, clip(got.Text, 120)),
			Next: fmt.Sprintf("it is working on that; read it first (%s), and interrupt it if it works on the wrong thing: %s", d.run("read", o.Label), d.run("respond", viewNow(o), "interrupt"))}
	}
	return batch.SendRecovered, nil
}

func (a *action) typeStep(line string) (string, *turn.Prompt, error) {
	outcome, p, err := a.typeAndConfirm(line, a.submitStep)
	if outcome == batch.SendOther {
		d, o := a.d, a.o
		want := strings.TrimSpace(line)
		return batch.SendOther, nil, &Failed{What: fmt.Sprintf("%s received %q where %q was typed", o.Label, clip(strings.TrimSpace(p.Text), 120), clip(want, 120)),
			Next: fmt.Sprintf("read what it made of it before interrupting anything: %s; only if it works on the wrong thing, interrupt it: %s",
				d.run("read", o.Label), d.run("respond", viewNow(o), "interrupt"))}
	}
	return outcome, p, err
}

// submitStep checks the box again just before Enter. A dialog that came up
// during typing could take Enter as its answer.
func (a *action) submitStep() error {
	d, o := a.d, a.o
	block := o.Session.Block
	screen, err := d.Term.Capture(block, true)
	if err != nil {
		return &Failed{What: fmt.Sprintf("typed the line into %s, but its screen could not be read before Enter (%v), so Enter was not pressed", o.Label, err),
			Next: fmt.Sprintf("look at what it shows (%s); if the line sits in its box, send the step again on the view %s gives, which replaces it", d.run("read", o.Label, "--screen"), d.run("read", o.Label))}
	}
	if kind, _ := turn.InputBoxFor(screen, o.Session.Spec().PromptGlyph); !kind.Box() {
		return &Failed{What: fmt.Sprintf("typed the line into %s, but a prompt or a dialog came up where its input box was, so Enter was not pressed", o.Label),
			Next: "look at what it shows: " + d.run("read", o.Label, "--screen")}
	}
	if err := a.press("enter"); err != nil {
		return &Failed{What: fmt.Sprintf("typed the line into %s, but Rex did not press Enter: %v", o.Label, err),
			Next: fmt.Sprintf("the line sits in its input box, which a step replaces: send the step again on the view %s gives", d.run("read", o.Label))}
	}
	return nil
}

// typeAndConfirm types a line and waits for a prompt the session did not
// have before: the line, the outcome; the line with its head lost, the
// prompt that arrived. SendOther returns the unexpected prompt to the caller
// to decide what can be reported. A prompt it already had, however recent and alike, is
// never taken for this one.
func (a *action) typeAndConfirm(line string, submit func() error) (string, *turn.Prompt, error) {
	d, o := a.d, a.o
	block := o.Session.Block
	before := ""
	if f, err := o.Session.Frontier(); err == nil {
		if p := f.Newest(); p != nil {
			before = p.ID
		}
	}
	typedAt := d.now()
	if err := a.typeInto(keystrokes(line)); err != nil {
		return "", nil, a.stop(fmt.Sprintf("Rex did not type the line into %s: %v", o.Label, err))
	}
	d.sleep(time.Second)
	if err := submit(); err != nil {
		return "", nil, err
	}
	want := strings.TrimSpace(line)
	limit := time.Minute
	if strings.HasPrefix(want, "/compact") {
		limit = 10 * time.Minute // a Claude Code older than 2.1.308 may record it only once compaction ends
	}
	for end := d.now().Add(limit); d.now().Before(end); {
		d.untilWritten(o.Session, d.poll())
		if o.Session.ID == "" {
			// A fresh session names its conversation once its first prompt
			// creates the transcript. A Codex thread is this TUI's when its
			// first prompt is the line typed here, which no timing can say.
			ambiguous := false
			if ch, ok := d.Host.(session.CodexHost); ok && o.Session.HarnessName() == harness.Codex {
				o.Session.ID, ambiguous = ch.CodexThreadOf(o.Session.PID, want, typedAt)
			}
			if o.Session.ID == "" && !ambiguous {
				if s, err := session.Locate(d.Term, d.Host, block); err == nil {
					o.Session = s
				}
			}
		}
		f, err := o.Session.Frontier()
		if err != nil {
			d.sleep(d.poll()) // read whole each time, and never kept as read
			continue
		}
		p := f.Newest()
		if p == nil || p.ID == before {
			if o.Session.HarnessName() == harness.Codex && strings.HasPrefix(want, "/") {
				// Codex keeps a line it has no command for in its box, and
				// says so; nothing reaches the transcript.
				cmd := strings.Fields(want)[0]
				if screen, err := d.Term.Capture(block, false); err == nil && strings.Contains(screen, "Unrecognized command '"+cmd+"'") {
					return batch.SendUnknown, nil, &Failed{What: fmt.Sprintf("Codex has no command %s, and %s's box still holds the line", cmd, o.Label),
						Next: fmt.Sprintf("a skill this session has goes as written and is typed as Codex's $-mention, and one it lacks cannot be started; the next step replaces the line, sent on the view %s gives", d.run("read", o.Label))}
				}
			}
			continue
		}
		got := received(line, *p)
		if got == batch.SendArrived || got == batch.SendGarbled || got == batch.SendOther && strings.Contains(p.Text, want) {
			// The row the line became. A queued one's row comes later, and
			// what came in the line's place may be its owner's words.
			a.prompts = append(a.prompts, p.ID)
			if p.First != "" {
				a.prompts = append(a.prompts, p.First)
			}
		}
		switch got {
		case "":
			continue
		case batch.SendArrived:
			if a.skill != "" && !slices.Contains(p.Skills, a.skill) {
				// Codex found no such skill: the turn runs on the line's words.
				return batch.SendArrived, nil, &Failed{What: fmt.Sprintf("the line reached %s, and Codex found no skill named %s in it, so it works on the line's words alone", o.Label, a.skill),
					Next: fmt.Sprintf("read what it makes of it (%s); interrupt it if it works on the wrong thing: %s", d.run("read", o.Label), d.run("respond", viewNow(o), "interrupt"))}
			}
			return batch.SendArrived, nil, d.checkAnswer(o, p.At, p.Seq)
		case batch.SendQueued:
			return batch.SendQueued, nil, nil
		case batch.SendGarbled:
			return "", p, nil
		}
		// Something reached the session, the line among it or not: a send
		// that reached it, so a hold it took stands while that turn runs.
		return batch.SendOther, p, nil
	}
	private := ""
	what := fmt.Sprintf("nothing new reached %s's transcript within %s; the send is recorded as unknown", o.Label, limit)
	if o.Session.HarnessName() == harness.Codex {
		// A Codex that writes what drive does not read looks like this too.
		if o.Session.ID == "" {
			what += "; no Codex thread was found for it, so no transcript was read"
		} else if f, err := o.Session.Frontier(); err == nil {
			what += fmt.Sprintf("; its rollout was written by Codex %s, and the last row read there was %s (drive reads Codex as %s writes it)", orDash(f.Version), orDash(f.LastRow), harness.CodexRead)
		}
	}
	if screen, err := d.Term.Capture(block, true); err == nil {
		if k, typed := turn.InputBoxFor(screen, o.Session.Spec().PromptGlyph); k == turn.InputTyped {
			private = fmt.Sprintf("; its input box holds %q, so Enter may not have reached it", clip(typed, 80))
		}
	}
	return batch.SendUnknown, nil, &Failed{What: what, private: private,
		Next: fmt.Sprintf("see whether it arrived (%s shows the newest prompt it received); only if it never did, send the step again on the view %s gives, which replaces a line left in its box", d.run("read", o.Label, "--user"), d.run("read", o.Label))}
}

// keystrokes is what is typed for line. A line ending in an @-mention holds
// Claude Code's file completion open, and Enter would take the completion
// and send nothing; a space after the path closes it.
func keystrokes(line string) string {
	if f := strings.Fields(line); len(f) > 0 && strings.HasPrefix(f[len(f)-1], "@") {
		return strings.TrimRight(line, " ") + " "
	}
	return line
}

// received is what the session made of line, typed into it, in prompt p:
// arrived, or queued behind a running turn; garbled when p is the line with
// its head lost, which comes back as a line break; other when it is
// something else. "" is a prompt that tells nothing: one Claude Code queued
// without its text, which only a slash command is. Whitespace around
// either, a retype's padding or a lost head's line break, does not count.
func received(line string, p turn.Prompt) string {
	want := strings.TrimSpace(line)
	if !p.Known {
		if skill.Command(want) != "" {
			return batch.SendQueued
		}
		return ""
	}
	switch got := strings.TrimSpace(p.Text); {
	case got == want && p.Queued:
		return batch.SendQueued
	case got == want:
		return batch.SendArrived
	case got != "" && strings.HasSuffix(want, got):
		return batch.SendGarbled
	}
	return batch.SendOther
}

// viewNow is the session's view as it stands when a message is built, for
// the command the message prints.
func viewNow(o *Observation) string {
	if f, err := o.Session.Frontier(); err == nil {
		return turn.ViewOf(o.Label, o.Session.ID, f).String()
	}
	return o.View.String()
}

// failsWithin is how long a send watches the turn it started for a failure.
// One that ends a turn as its first answer came within 3 s of the prompt, all
// but one of 595 (EVIDENCE.md, 2026-12-23), while a long first response runs
// any longer watch out. A later failure is the session's wake to tell.
const failsWithin = 5 * time.Second

// checkAnswer watches the first seconds of the turn a prompt started for an
// API failure, which ends the turn at once: an expired login, most often.
func (d *Driver) checkAnswer(o *Observation, at time.Time, seq int) error {
	for end := d.now().Add(failsWithin); d.now().Before(end); d.untilWritten(o.Session, min(d.poll(), end.Sub(d.now()))) {
		f, err := o.Session.Frontier()
		if err != nil {
			return nil
		}
		o.Frontier = f
		if f.Error != nil && !f.Error.At.Before(at) {
			failed := &Failed{Login: f.Error.Kind == "authentication_failed",
				What: fmt.Sprintf("%s took the step and answered %q (%s, account %s)", o.Label, f.Error.Text, f.Error.Kind, o.Session.Account),
				Next: d.retryHint(o, f.Error.Kind)}
			if f.Error.Limit {
				failed.account = o.Session.Account
			}
			return failed
		}
		// Anything the turn said is past the failure that ends it at once;
		// a harness that answers a turn only once it ends says it first.
		for _, e := range []*turn.Entry{f.Last, f.Reply} {
			if e != nil && ((seq > 0 && e.Seq > seq) || (seq == 0 && !e.At.Before(at))) {
				return nil
			}
		}
		if st, err := d.Term.Status(o.Session.Block); err == nil && st != nil && st.Kind == "auth" {
			return &Failed{Login: true, What: fmt.Sprintf("%s's login was rejected (account %s)", o.Label, o.Session.Account), Next: d.relaunchHint(o)}
		}
	}
	return nil
}
