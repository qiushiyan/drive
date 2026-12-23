package drive

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/rex"
	"github.com/qiushiyan/drive/internal/session"
	"github.com/qiushiyan/drive/internal/shell"
	"github.com/qiushiyan/drive/internal/turn"
)

// OpenOptions shape a new session.
type OpenOptions struct {
	CLI     string // coding-agent CLI: "" / "claude" (default), "neon" / "agy", or "codex" / "cx"
	Dir     string
	Resume  string // a session id to resume instead of starting fresh
	Account string // run on this account (x-<account>); "" lets the launcher choose
	Model   string // such as "fable", for a fresh judge
	Effort  string // such as "xhigh", for this session only; "" leaves it to the owner's settings
	Hold    string
	Goal    *string // what the session sets out to do, for the owner; nil leaves the label's goal as it was
	// From is a start note the session opens from: its head says how it
	// opens, a brief or a line, and its goal.
	From string
	// Brief is a brief the session picks up: brief places its worktree,
	// where the session opens, and composes its first prompt.
	Brief string
	// AnyDir says no directory was named: Dir is only where the command ran.
	AnyDir bool
}

// Opened reports a new session.
type Opened struct {
	Label   string
	Block   string
	Harness string // "" / "claude", "agy" or "codex"
	Account string
	Session string  // its session id ("" on a fresh idle agy or codex until its first prompt)
	Sent    *Sent   // the first step, when one was given
	Placed  *Pickup // the brief brief placed for it, when it picked one up
	Parked  string  // why, for a parked label whose own conversation was resumed with no step
	// AsWas says what a resume of the label's own conversation took from its
	// record, the command having left it unsaid: where it last stood, its
	// CLI, its model, its effort.
	AsWas string
}

// harnessField returns the harness value to persist on batch events: "" for
// default Claude (omitted in JSONL), canonical name otherwise.
func harnessField(cli string) string {
	if cli == "" || cli == harness.Claude {
		return ""
	}
	return cli
}

// Open starts a session in a new block under label and sends it its first
// step. A label already open in the batch is refused,
// so two drivers deciding at once open one session, not two. The step and
// the hold are checked before anything opens: a refusal means no block was
// opened, and anything that goes wrong after one has is a failure saying so.
func (d *Driver) Open(label string, step Step, opt OpenOptions) (out *Opened, err error) {
	b, err := d.Batch()
	if err != nil {
		return nil, err
	}
	if label == "" || strings.ContainsAny(label, " @/") {
		return nil, &Refused{Reason: fmt.Sprintf("label %q: use a short name for its work, without spaces, '@' or '/', such as search-repairs", label)}
	}
	opt, asWas := d.asItWas(b, label, opt)
	cli, err := harness.Normalize(opt.CLI)
	if err != nil {
		return nil, &Refused{Reason: err.Error()}
	}
	opt.CLI = cli
	if opt.Account != "" && !harness.Lookup(opt.CLI).SupportsAccounts {
		without := opt
		without.Account = ""
		return nil, &Refused{Reason: fmt.Sprintf("--account does not apply to %s (accounts are for Claude Code only)", opt.CLI),
			Next: "open it without --account: " + d.openCommand(label, without, step)}
	}
	// An open from a note or a brief composes its first step once the brief
	// is placed; what the driver gave goes in it after the opening line.
	var n *note
	noteGoal := false // the goal is the note's, which an open asked for again reads afresh
	if opt.From != "" {
		if n, err = readNote(opt.From, opt.Goal != nil); err != nil {
			return nil, err
		}
		if opt.Goal == nil && n.goal != "" {
			opt.Goal, noteGoal = &n.goal, true
		}
	}
	slug := opt.Brief
	if n != nil && n.opens != "" && slug != "" {
		return nil, &Refused{Reason: fmt.Sprintf("the start note %s opens on a line, not a brief, so --brief %s would drop its line", n.path, slug),
			Next: "open it from the note alone, or have the note's writer make its opening brief " + slug}
	}
	if n != nil && n.brief != "" {
		if slug != "" && slug != n.brief {
			return nil, &Refused{Reason: fmt.Sprintf("--brief %s and the start note's brief %s differ", slug, n.brief),
				Next: "open it from the note alone, which names its brief"}
		}
		slug = n.brief
	}
	composed := n != nil || slug != ""
	var added string
	if composed {
		if opt.Resume != "" {
			return nil, &Refused{Reason: "a resumed session already has its first prompt, so it takes no start note or brief",
				Next: "resume it with a step of its own, or open it fresh"}
		}
		if slug != "" && d.Pickups == nil {
			return nil, &Refused{Reason: "this drive has no brief to pick " + slug + " up with"}
		}
		if added, err = addedText(step); err != nil {
			return nil, err
		}
	}
	var goal string
	if opt.Goal != nil {
		if goal, err = goalText(*opt.Goal); err != nil && noteGoal {
			return nil, &Refused{Reason: fmt.Sprintf("the start note %s's goal: is not one short paragraph: %v", n.path, err),
				Next: "a blank line ends the note's head, so have its writer put one before the note's text, or give --goal"}
		} else if err != nil {
			return nil, err
		}
		opt.Goal = &goal // as recorded, which a next: carries
	}
	if opt.Account == "primary" && d.Cfg.PrimaryName == "" {
		return nil, &Refused{Reason: "the primary account's launcher is not known: its name is the owner's shell's",
			Next: "open on another account, or tell the owner to set primary_name in ~/.config/drive/config.toml"}
	}
	release, err := d.own(b, label, "open:"+label, "opening "+label)
	if err != nil {
		return nil, d.refuse(b, label, err)
	}
	defer release()
	// A refusal means no block was opened, and is recorded; once one is
	// open, whatever stops the first step is a failure that says so, never a
	// refusal, which would mean nothing was done.
	var block string
	defer func() {
		r, ok := errors.AsType[*Refused](err)
		switch {
		case !ok:
		case block == "":
			err = d.refuse(b, label, err)
		default:
			err = &Failed{What: fmt.Sprintf("opened %s in block %s, but its first step was not sent: %s", label, rex.Short(block), r.Reason), Next: r.Next}
		}
	}()
	asked := opt
	if noteGoal {
		asked.Goal = nil
	}
	whole := d.openCommand(label, asked, step) // the open as it was asked for, its step on it
	if !step.empty() && !composed {
		// The account is the launcher's choice, so skills are read from the default one.
		config := filepath.Join(d.Cfg.Home, ".claude")
		if cli, _ := harness.Normalize(opt.CLI); cli == harness.Codex {
			config = filepath.Join(d.Cfg.Home, ".codex")
		}
		if _, err := d.plan(opt.Dir, config, opt.CLI, step, false); err != nil {
			return nil, err
		}
	}
	intent := newIntent()
	var own *batch.Member // the label's session, whose conversation this open may bring back
	err = b.Locked(func(evs []batch.Event) error {
		if err := d.settleOpen(b, evs, label); err != nil {
			return err
		}
		if evs, err = b.Events(); err != nil {
			return err
		}
		if m := batch.Find(batch.Members(evs), label); m != nil && !m.Closed {
			own = m
			if st, err := d.Term.Status(m.Block); err == nil && st != nil {
				return &Refused{Reason: fmt.Sprintf("%s is already open as block %s (since %s)", label, rex.Short(m.Block), m.Joined.In(b.Zone()).Format("15:04")),
					Next: "send to it instead: " + d.run("read", label)}
			}
		}
		// Two processes on one conversation write over each other's turns, and
		// a tab its owner reopened by hand already runs it (2026-11-29).
		if block, runs := d.runsIn(opt.Resume); runs {
			return &Refused{Reason: fmt.Sprintf("that conversation already runs, in block %s, and a second process would run on it too", rex.Short(block)),
				Next: "bring it in where it runs: " + d.adoptCommand(batch.Members(evs), opt.Resume, block, label)}
		}
		if opt.Hold != "" {
			if h := d.holder(evs, batch.Members(evs), opt.Hold, label); h.held() {
				return &holdRefused{Refused{Reason: fmt.Sprintf("%s is held by %s since %s, %s", opt.Hold, h.Session, h.Since.In(b.Zone()).Format("15:04"), h.why()),
					Next: d.holdNext(b, h, label, "", whole, true)}, opt.Hold, step, whole}
			}
		}
		// The goal rides on the intent, and stands once the block opens.
		return b.Append(openIntent(d.now(), label, intent, step, opt, goal))
	})
	if err != nil {
		return nil, unsent(err, whole)
	}

	dir := opt.Dir
	var placed *Pickup
	if composed {
		// Placement is an effect, so it runs once the open is on record and
		// before a block opens: brief refuses before it places anything.
		first, lines, shared := "", "", false
		if slug != "" {
			pk, err := d.Pickups.Start(opt.Dir, slug)
			if err != nil {
				f := &Failed{What: fmt.Sprintf("brief did not pick %s up for %s, so no block opened: %s", slug, label, err),
					Next: "a mend brief prints is the owner's to run, so tell them what it asks, or have the note's writer change its opens: line; then open it again: " + whole}
				_ = b.Append(batch.Event{At: d.now(), Kind: batch.KindFailure, Session: label, Intent: intent, Reason: f.What})
				return nil, f
			}
			dir, placed = pk.Dir, &pk
			first, lines, _ = strings.Cut(strings.TrimRight(pk.Pointer, "\n"), "\n\n")
		} else {
			first, shared = n.opens, mainCheckout(opt.Dir)
		}
		path, err := b.SaveOpening(label, []byte(opening(first, lines, added, shared, n)))
		if err != nil {
			f := &Failed{What: fmt.Sprintf("could not save %s's first step: %v", label, err), Next: "open it again: " + whole}
			_ = b.Append(batch.Event{At: d.now(), Kind: batch.KindFailure, Session: label, Intent: intent, Reason: f.What})
			return nil, f
		}
		step = Step{File: path}
	}
	block, err = d.placeBlock(own, opt, rex.Open{Session: b.Meta.RexSession, Dir: dir, Label: label, Command: d.launch(opt)})
	if err != nil {
		f := &Failed{What: fmt.Sprintf("Rex did not open a block for %s: %v", label, err),
			Next: d.run("status") + " lists the blocks; if none opened for it, try it again: " + whole}
		if errors.Is(err, rex.ErrNoServer) {
			f.Next = "tell the owner if they did not stop Rex's server, and run this again once it runs: " + whole
		}
		_ = b.Append(batch.Event{At: d.now(), Kind: batch.KindFailure, Session: label, Intent: intent, Reason: f.What})
		return nil, f
	}
	// On record at once: a driver that ends while the CLI starts leaves the block known.
	if err := b.Append(batch.Event{At: d.now(), Kind: batch.KindOpen, Session: label, Intent: intent, Block: block, Dir: dir, Model: opt.Model, Effort: opt.Effort, Harness: harnessField(opt.CLI), Ref: opt.Resume, Outcome: "starting"}); err != nil {
		return nil, d.unrecorded(label, block, err)
	}
	s, err := d.awaitSession(block, opt.CLI, opt.Resume, 90*time.Second)
	if err != nil {
		what := fmt.Sprintf("could not confirm %s was ready in block %s within 90 s", harness.Lookup(opt.CLI).Title, rex.Short(block))
		if screen, err := d.Term.Capture(block, false); err == nil && strings.TrimSpace(screen) != "" {
			what += "\nScreen at timeout:\n" + tail(strings.TrimSpace(screen), 600)
		}
		f := &Failed{What: what,
			Next: fmt.Sprintf("inspect block %s. If a session is running, check %s. Only if startup failed, close the block (rex block close %s) and retry: %s", block, d.run("status"), block, whole)}
		_ = b.Append(batch.Event{At: d.now(), Kind: batch.KindFailure, Session: label, Block: block, Reason: f.What})
		return nil, f
	}
	if err := b.Append(batch.Event{At: d.now(), Kind: batch.KindOpen, Session: label, Block: block,
		SID: s.ID, Account: s.Account, Dir: s.Dir, Model: opt.Model, Effort: opt.Effort, Harness: harnessField(s.HarnessName()), Ref: opt.Resume}); err != nil {
		return nil, d.unrecorded(label, block, err)
	}
	out = &Opened{Label: label, Block: block, Harness: s.HarnessName(), Account: s.Account, Session: s.ID, Placed: placed, AsWas: asWas}
	if evs, err := b.Events(); err == nil && step.empty() {
		if m := batch.Find(batch.Members(evs), label); m != nil {
			if m.Stand.Custody == batch.Parked {
				out.Parked = m.Stand.Why // a parked label's own conversation, brought back
			}
		}
	}
	a, err := d.take(b, label, block, fmt.Sprintf("sending %s its first step", label), toAct)
	if err != nil {
		return out, err
	}
	// A session drive started is watched like one it typed into, unless it
	// stays parked, which stops its wakes until its next step.
	a.touched = out.Parked == ""
	defer func() {
		if watched := a.finish(&err); out.Sent != nil {
			out.Sent.Watched = watched
		}
	}()
	// Rex hears a CLI start a moment before it draws its box (Codex
	// 0.177.4), so an open ends once the box is drawn; one that shows none
	// a few seconds on is on something else, a dialog most often.
	evs, err := b.Events()
	if err != nil {
		return out, err
	}
	if a.o, err = d.observeBlock(b, batch.Members(evs), label, block); err != nil {
		return out, err
	}
	for end := d.now().Add(10 * time.Second); a.o.Input == turn.InputUnknown && d.now().Before(end); {
		d.sleep(d.poll() / 4)
		if a.o, err = d.observeBlock(b, batch.Members(evs), label, block); err != nil {
			return out, err
		}
	}
	if step.empty() {
		return out, nil
	}
	// The first step is read for as any step is: a CLI that came up on a
	// prompt or a dialog takes no line typed into it.
	if err := d.ready(a.o, SendOptions{Hold: opt.Hold}, step); err != nil {
		return out, err
	}
	p, err := d.plan(a.o.Session.Dir, a.o.Session.Config, a.o.Session.HarnessName(), step, false)
	if err != nil {
		return out, err
	}
	out.Sent, err = a.send(p, SendOptions{Hold: opt.Hold}, a.o.View.String())
	out.Session = a.o.Session.ID // on agy and codex, known once the first prompt lands
	return out, err
}

// asItWas fills what a resume of label's own conversation left unsaid from
// its record: the directory it last stood in, its model and its effort. A
// driver that wrote the reopen by hand brought one session back on the main
// checkout, not its worktree, and a review session back off the model it
// was opened on (2026-11-13); the next: for a gone session names all three,
// and this is that line's reading for a command that names fewer. The
// account stays the launcher's choice, which knows which has room. It says
// what it filled, "" when nothing.
func (d *Driver) asItWas(b *batch.Batch, label string, opt OpenOptions) (OpenOptions, string) {
	if opt.Resume == "" {
		return opt, ""
	}
	evs, err := b.Events()
	if err != nil {
		return opt, ""
	}
	m := batch.Find(batch.Members(evs), label)
	if m == nil || m.SID != opt.Resume {
		return opt, ""
	}
	var took []string
	if dir := d.workedIn(m, nil); opt.AnyDir && dir != "" {
		opt.Dir, opt.AnyDir = dir, false
		took = append(took, "in "+dir+", where it last stood")
	}
	if opt.CLI == "" && m.Harness != "" && m.Harness != harness.Claude {
		opt.CLI = m.Harness
		took = append(took, "on "+m.Harness)
	}
	if opt.Model == "" && m.Model != "" {
		opt.Model = m.Model
		took = append(took, "on "+m.Model+", the model it was opened on")
	}
	if opt.Effort == "" && m.Effort != "" {
		opt.Effort = m.Effort
		took = append(took, "at effort "+m.Effort)
	}
	return opt, strings.Join(took, ", ")
}

// openIntent is the record of an open as it was asked for, written before
// anything opens: its directory, account, model, effort, the conversation it resumes,
// its hold and its first step, each as given, so an open whose Claude Code
// never starts can be asked for again whole. Mode says how the step was
// given, which an older drive's intent, holding only a clipped summary, does
// not.
func openIntent(at time.Time, label, intent string, step Step, opt OpenOptions, goal string) batch.Event {
	e := batch.Event{At: at, Kind: batch.KindOpenIntent, Session: label, Intent: intent, Dir: opt.Dir, Account: opt.Account,
		Model: opt.Model, Effort: opt.Effort, Harness: harnessField(opt.CLI), Ref: opt.Resume, Hold: opt.Hold, Goal: goal, Mode: "none", From: opt.From, Brief: opt.Brief}
	switch {
	case step.Key != "":
		e.Mode, e.Key, e.Text = "snippet", step.Key, step.Text
	case step.File != "":
		e.Mode, e.Path = "file", step.File
	case step.Line != "":
		e.Mode, e.Text = "line", step.Line
	}
	return e
}

// openStep is the first step an open-intent recorded, and whether it holds
// the step as given: an older drive's holds a summary no open can take.
func openStep(e batch.Event) (step Step, whole bool) {
	switch e.Mode {
	case "snippet":
		return Step{Key: e.Key, Text: e.Text}, true
	case "file":
		return Step{File: e.Path}, true
	case "line":
		return Step{Line: e.Text}, true
	case "none":
		return Step{}, true
	}
	return Step{}, false
}

// openWords is an open-intent's first step in a few words, for a line of
// status or the log.
func openWords(e batch.Event) string {
	from := ""
	switch {
	case e.From != "":
		from = "from " + e.From
	case e.Brief != "":
		from = "brief " + e.Brief
	}
	step, whole := openStep(e)
	switch {
	case !whole:
		return e.Text
	case from != "" && !step.empty():
		return from + ", then " + stepSummary(step)
	case from != "":
		return from
	case !step.empty():
		return stepSummary(step)
	}
	return "no step"
}

// placeBlock is the block an open runs in: the label's own, when its own
// conversation comes back and Rex restored that block, else a new one.
func (d *Driver) placeBlock(own *batch.Member, opt OpenOptions, o rex.Open) (string, error) {
	if own != nil && opt.Resume != "" && opt.Resume == own.SID {
		if here, err := d.resumeInBlock(own.Block, opt); err != nil || here {
			return own.Block, err
		}
	}
	return d.openBlock(o)
}

// restoredShellGrace is how long a restored block's shell gets to enter the
// resume itself (rex-resume), before drive enters it instead: a second line
// typed while the first starts would reach Claude Code as a prompt.
const restoredShellGrace = 15 * time.Second

// resumeInBlock resumes a conversation in block, whose shell a Rex restore
// left where Claude Code ran, and says whether it did. A block that no longer
// runs says no. Any other program in front has the block already, so nothing
// is typed: the wait for Claude Code to start says what happened.
func (d *Driver) resumeInBlock(block string, opt OpenOptions) (bool, error) {
	for end := d.now().Add(restoredShellGrace); ; d.sleep(d.poll()) {
		front, err := d.Term.Foreground(block)
		if err != nil {
			return false, nil
		}
		if !isShell(front) {
			return true, nil
		}
		if !d.now().Before(end) {
			break
		}
	}
	if err := d.Term.Type(block, "cd "+shell.Quote(opt.Dir)+" && "+d.launchLine(opt)); err != nil {
		return false, err
	}
	return true, d.Term.Key(block, "enter")
}

func isShell(program string) bool {
	switch strings.TrimPrefix(program, "-") {
	case "zsh", "bash", "sh", "login":
		return true
	}
	return false
}

// openBlock opens o's block in its Rex session, starting that session again
// under its label when it no longer runs, as after Rex restarted, with the
// block as its first. Rex lets two sessions share a label, so drivers here
// start one at a time, whatever batch each drives.
func (d *Driver) openBlock(o rex.Open) (string, error) {
	block, err := d.Term.Run(o)
	if !errors.Is(err, rex.ErrNoSession) || o.Session == "" || rex.IsSessionID(o.Session) {
		return block, err
	}
	release, err := d.waitOwn("rex-session:"+o.Session, "starting Rex session "+o.Session)
	if err != nil {
		return "", err
	}
	defer release()
	if block, err = d.Term.Run(o); !errors.Is(err, rex.ErrNoSession) {
		return block, err // another driver started it meanwhile
	}
	return d.Term.New(o)
}

// waitOwn takes a lock another driver holds for a moment, waiting up to
// half a minute for it.
func (d *Driver) waitOwn(key, what string) (func(), error) {
	for end := d.now().Add(30 * time.Second); ; d.sleep(time.Second / 4) {
		release, err := d.Store.Own(key, "", what)
		if _, busy := errors.AsType[*batch.Busy](err); !busy || !d.now().Before(end) {
			return release, err
		}
	}
}

// unrecorded is a block Rex opened that the batch's log did not take.
func (d *Driver) unrecorded(label, block string, err error) *Failed {
	return &Failed{What: fmt.Sprintf("Rex opened block %s for %s, but the batch's log did not take it: %v", rex.Short(block), label, err),
		Next: d.run("status") + " lists it among the sessions outside the batch; close it there if it is not wanted: rex block close " + block}
}

// launch is the command a new block runs: the owner's launcher in a login
// zsh, so its functions exist, then a shell that keeps the block open after
// Claude Code exits.
func (d *Driver) launch(opt OpenOptions) []string {
	return []string{"/bin/zsh", "-lic", d.launchLine(opt) + "; exec zsh -l"}
}

// launchLine is the owner's launcher with what this open asks of it.
func (d *Driver) launchLine(opt OpenOptions) string {
	return harness.LaunchLine(d.Cfg, harness.LaunchOptions{
		Harness: opt.CLI,
		Account: opt.Account,
		Model:   opt.Model,
		Effort:  opt.Effort,
		Resume:  opt.Resume,
	})
}

// awaitSession waits for the coding-agent CLI asked for to start in a block
// and report its status in Rex, on the conversation it was asked to resume
// when one was named. Claude Code registers its session id before its first
// prompt; agy and Codex report idle in Rex and name their conversation once
// their first prompt lands (PromptBeforeID). A CLI is up within a second or
// so of its launch, and until Rex hears of it a look is one call.
func (d *Driver) awaitSession(block, cli, resume string, limit time.Duration) (*session.Session, error) {
	spec := harness.Lookup(cli)
	for end := d.now().Add(limit); d.now().Before(end); d.sleep(d.poll() / 8) {
		s, err := session.Locate(d.Term, d.Host, block, resume)
		// A resume comes up on its conversation: Claude Code's registry and
		// Codex's command line name it at once; agy names it only once its
		// database is open.
		if err != nil || s.HarnessName() != spec.Name || resume != "" && s.ID != resume && (s.ID != "" || spec.Name != harness.Agy) {
			continue
		}
		if (s.ID != "" || spec.PromptBeforeID) && s.Status.State != "" && s.Status.State != "working" {
			return s, nil
		}
	}
	return nil, fmt.Errorf("no session")
}
