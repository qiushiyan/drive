package drive

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/skill"
	"github.com/qiushiyan/drive/internal/snippet"
	"github.com/qiushiyan/drive/internal/turn"
)

// Step is what to send: a short line typed as is (a slash command too), a
// file typed as its path's @-mention, or one of the owner's snippets.
type Step struct {
	Line string
	File string
	Key  string // snippet key
	Text string // what follows the snippet, where the owner would type it
}

func (s Step) empty() bool { return s.Line == "" && s.File == "" && s.Key == "" }

// SendOptions shape a send.
type SendOptions struct {
	Queue bool   // the session is working: let it take this mid-turn
	Hold  string // a resource this step's turn uses that only one session may use at once
	// Answer is the owner's answer this step carries out, recorded with its
	// intent.
	Answer *AskAnswer
}

// AskAnswer is the owner's answer to an ask.
type AskAnswer struct {
	Ask, Source, Took string
	Explained         bool
}

// Sent reports a send.
type Sent struct {
	Label   string
	Outcome string // arrived, queued, recovered; beside a failure, garbled, other or unknown
	Typed   string // what went into the input box
	Path    string // the file sent, for a file step
	Watched bool
	From    string // the snippet's file
	AsFile  string // why a line went as a file: what typing it would have lost
	// Freed are the holds this session took for an earlier step, which had
	// ended, and this step went without: each is free from here.
	Freed []string
	// Showed is what the session's input box showed before the step, which
	// replaces whatever the box holds, was typed: drive's own line whose
	// Enter was lost, a line someone typed, or cells an earlier drawing left
	// that no key removes.
	Showed string
}

// The line a file step is typed as: its path as an @-mention, which Claude
// Code attaches to the prompt, as the owner attaches a file. A mention taken
// mid-turn is only words, and Codex attaches none, so a queued step or one
// to Codex asks for the file to be read. claude-steps matches both word for
// word to show which snippet a file carried.
func pointer(path string, ask bool) string {
	if ask {
		return "Read " + path + " and do what it asks."
	}
	return "@" + path
}

// dollar is line as Codex takes a skill: started by a $-mention, where a
// slash names only Codex's own commands, so "/strategic-review 9531" is
// typed "$strategic-review 9531".
func dollar(line string) string {
	i := strings.Index(line, "/")
	return line[:i] + "$" + line[i+1:]
}

// stepOf is the step a typed send carried: its text without the mention of
// the notice an older drive attached to a session's first step.
func stepOf(e batch.Event) string {
	if e.Notice && e.Mode == "typed" {
		if i := strings.LastIndex(e.Text, " @"); i >= 0 {
			return e.Text[:i]
		}
	}
	return e.Text
}

// maxLine is the longest line typed, in bytes. Keep it under 800: Claude Code
// folds a longer write into pasted content, where a slash command never runs
// (rex-submit, in the dotfiles repository, tells how it folds).
const maxLine = 500

// Send sends a session its next step, decided on view.
func (d *Driver) Send(view string, step Step, opt SendOptions) (sent *Sent, err error) {
	v, err := turn.ParseView(view)
	if err != nil {
		return nil, &Refused{Reason: err.Error()}
	}
	b, err := d.Batch()
	if err != nil {
		return nil, err
	}
	what := func(label string) string { return fmt.Sprintf("sending %s %q", label, clip(stepSummary(step), 60)) }
	a, err := d.onView(b, v, what, opt.Queue, d.sendCommand(view, step, opt))
	if err != nil {
		return nil, err
	}
	defer func() {
		if watched := a.finish(&err); sent != nil {
			sent.Watched = watched
		}
	}()
	o := a.o
	if opt.Queue && !o.Session.Spec().SupportsQueue && !o.State().onPrompt() {
		reason := fmt.Sprintf("%s runs on %s, which does not take mid-turn queued steps", o.Label, o.Session.HarnessName())
		next := d.whenTurnEnds(o) + ", and send it then"
		if o.State() != Working {
			without := opt
			without.Queue = false
			next = fmt.Sprintf("%s is %s; send it without --queue: %s", o.Label, o.State(), d.sendCommand(o.View.String(), step, without))
		}
		return nil, &Refused{Reason: reason, Next: next}
	}
	if err := d.ready(o, opt, step); err != nil {
		return nil, err
	}
	dir, gone := d.snippetDir(o, step)
	p, err := d.plan(dir, o.Session.Config, o.Session.HarnessName(), step, opt.Queue)
	if err != nil {
		return nil, err
	}
	if gone != "" {
		p.from += fmt.Sprintf(", read for %s, where it was opened, since its own directory %s is no longer a checkout", dir, gone)
	}
	if p.command != "" && opt.Queue {
		return nil, &Refused{Reason: fmt.Sprintf("%s starts only when typed, and the file it attaches attaches nothing typed mid-turn", strings.Fields(p.command)[0]),
			Next: d.whenTurnEnds(o) + ", and send it then"}
	}
	return a.send(p, opt, v.String())
}

// wakes says whether drive brings the driver back by the session's wake, a
// chat bot's post or a Claude Code driver's listener, and if so whether the
// session's wake is armed. A driver that waits itself runs drive wait.
func (d *Driver) wakes(o *Observation) (webhook, armed bool) {
	if o.in == nil || !o.in.Meta.Wakes() {
		return false, false
	}
	return true, d.Watches != nil && d.Watches.Alive(watchName(o.in, o.Session.Block))
}

// whenTurnEnds says how the driver comes back to a session once its
// working turn ends.
func (d *Driver) whenTurnEnds(o *Observation) string {
	switch webhook, armed := d.wakes(o); {
	case !webhook:
		return "wait for its turn to end: " + d.run("wait", o.Label)
	case armed:
		return "its wake comes when its turn ends"
	}
	return "arm its wake, which comes when its turn ends: " + d.run("watch", o.Label)
}

// snippetDir is where a session's snippet keys resolve: its own directory,
// as the owner's would there. A session whose worktree its closeout removed
// stands in a directory that is no checkout any more, where a project's key
// resolves to nothing: merge-when-ready did not, for a session sent on to a
// follow-up after its closeout (2026-11-13), and its text went by hand. The
// key then resolves where the session was opened, which is its project's
// checkout; gone is the directory passed over.
func (d *Driver) snippetDir(o *Observation, step Step) (dir, gone string) {
	dir = o.Session.Dir
	if step.Key == "" || o.Member == nil || o.Member.Dir == "" || o.Member.Dir == dir || snippet.Checkout(dir) {
		return dir, ""
	}
	if _, err := os.Stat(dir); err == nil && !snippet.Checkout(o.Member.Dir) {
		return dir, "" // neither is a checkout: the session's own directory stands
	}
	if _, err := os.Stat(o.Member.Dir); err != nil {
		return dir, ""
	}
	return o.Member.Dir, dir
}

// ready refuses a send the session cannot take as it stands. --queue lets a
// working session take a step mid-turn; nothing lets a step through a
// prompt, where Enter would answer it.
func (d *Driver) ready(o *Observation, opt SendOptions, step Step) error {
	state := o.State()
	view := o.View.String()
	switch {
	case state == BlockedAuth:
		msg := ""
		if o.Frontier.Error != nil {
			msg = fmt.Sprintf(": it answered %q", o.Frontier.Error.Text)
		}
		return &Refused{Reason: fmt.Sprintf("%s's login was rejected (account %s)%s", o.Label, o.Session.Account, msg),
			Next: d.relaunch(o, step), account: o.Session.Account}
	case state.onPrompt():
		call := ""
		if p := o.Frontier.Pending; p != nil {
			call = fmt.Sprintf(" for %s: %s", p.Name, clip(p.Input, 120))
		}
		return &Refused{Reason: fmt.Sprintf("%s waits on a %s prompt%s", o.Label, state.promptKind(), call),
			Next: "answer it first; " + d.answerNext(o, view, state)}
	case state == Working && !opt.Queue:
		if !o.Session.Spec().SupportsQueue {
			return &Refused{Reason: fmt.Sprintf("%s is working (for %s)", o.Label, since(d.now(), o.Session.Since())),
				Next: fmt.Sprintf("%s, and its step is decided then (%s does not take mid-turn queued steps)", d.whenTurnEnds(o), o.Session.HarnessName())}
		}
		queued := opt
		queued.Queue = true
		return &Refused{Reason: fmt.Sprintf("%s is working (for %s)", o.Label, since(d.now(), o.Session.Since())),
			Next: fmt.Sprintf("%s, and its step is decided then; only a step meant to reach it mid-turn goes now: %s", d.whenTurnEnds(o), d.sendCommand(view, step, queued))}
	case !opt.Queue && !o.Frontier.Answered() && state != Interrupted:
		// An interrupt ended it, whatever its transcript left unanswered
		// (agy writes nothing for a tool turn cut short).
		p := o.Frontier.Newest()
		return &Refused{Reason: fmt.Sprintf("%s has a prompt it has not answered yet (%s: %s)", o.Label, p.At.In(o.zone()).Format("15:04"), clip(promptText(*p), 80)),
			Next: "someone already sent its next step; " + d.whenTurnEnds(o)}
	case o.unread != nil:
		return &Refused{Reason: fmt.Sprintf("%s's screen could not be read, so whether it shows an input box is unknown: %v", o.Label, o.unread),
			Next: "nothing was done; try it again: " + d.sendCommand(view, step, opt)}
	case !o.Input.Box():
		// Typing lands in whatever the screen shows: a dialog, a view, a shell.
		return &Refused{Reason: fmt.Sprintf("%s's screen shows no input box to type into", o.Label),
			Next: "look at what it shows instead: " + d.run("read", o.Label, "--screen")}
	}
	return nil
}

// answerNext says how to answer the prompt a session waits on, decided on
// view: two whole commands, and on a question what each does there.
func (d *Driver) answerNext(o *Observation, view string, state State) string {
	label := o.Label
	approve, deny := d.run("respond", view, "approve"), d.run("respond", view, "deny")
	if state == BlockedQuestion {
		return fmt.Sprintf("see the question and its options (%s); %s takes the option ❯ points at, %s dismisses the question and stops the turn, after which a step can answer it in words",
			d.run("read", label, "--screen"), approve, deny)
	}
	if o.Frontier.Pending == nil {
		// Only Claude Code's transcript names the call a prompt asks about.
		return fmt.Sprintf("see what it asks on its screen (%s), then answer it: %s, or %s", d.run("read", label, "--screen"), approve, deny)
	}
	return fmt.Sprintf("see what it asks (%s), then answer it: %s, or %s", d.run("read", label, "--pending"), approve, deny)
}

func since(now, t time.Time) string {
	if t.IsZero() {
		return "a while"
	}
	d := now.Sub(t).Round(time.Minute)
	if d < time.Minute {
		return "under a minute"
	}
	return strings.TrimSuffix(d.String(), "0s")
}

func newIntent() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// plan is a step made ready to deliver, checked whole before anything
// reaches the session: a refusal always means nothing was sent.
type plan struct {
	step Step
	// cont is the end of a skill's line that did not fit beside the
	// mention, at the head of the step's own text in the file.
	cont  string
	typed string // what is typed for the step; a file step's pointer once saved
	// command is a skill's line from the head of a file step or of a
	// snippet, typed with the rest attached, so the session's prompt opens
	// with the skill as the owner's would; typedOnly when the skill starts
	// only when typed.
	command   string
	typedOnly bool
	// codex says it is typed to Codex, which takes a skill as a $-mention
	// (skill, the one the typed line opens with) and reads a file it is
	// asked to rather than one mentioned.
	codex  bool
	skill  string
	asFile string // why a line goes as a file
	body   string // a file step's text
	path   string
	key    string
	from   string
}

// file is what the step's file holds: the end of a skill's line that did not
// fit, said to be that, then the step's text.
func (p *plan) file() string {
	var parts []string
	cont := p.cont
	if cont != "" {
		cont = "The typed line goes on: " + cont
	}
	for _, s := range []string{cont, p.body} {
		if s = strings.Trim(s, "\n"); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (p *plan) mode() string {
	if p.file() != "" {
		return "file"
	}
	return "typed"
}

// plan turns a step into what will be typed, for a session of CLI cli
// working in dir on the account whose configuration is config. A queued
// step keeps a skill the model can start in its file, since a mention
// typed mid-turn attaches nothing. A skill is resolved here, once, where the
// session looks for it.
func (d *Driver) plan(dir, config, cli string, step Step, queue bool) (*plan, error) {
	p := &plan{step: step, codex: cli == harness.Codex}
	where := skill.Where{Home: d.Cfg.Home, Config: config, Dir: dir, Agents: p.codex}
	switch {
	case step.Line != "":
		line := strings.TrimSpace(step.Line)
		if line == "" {
			return nil, &Refused{Reason: "the typed step is empty"}
		}
		if why := untypable(line); why != "" {
			// Typing would lose it, so it goes as a file, as a driver would send it.
			p.body, p.asFile = line, why
		} else {
			p.typed = line
		}
	case step.Key != "":
		sn, err := snippet.Expand(d.Cfg.Home, dir, step.Key, step.Text)
		if err != nil {
			return nil, &Refused{Reason: err.Error()}
		}
		p.key, p.from = sn.Key, sn.From
		if !strings.Contains(sn.Text, "\n") && len(sn.Text) <= maxLine && skill.Command(sn.Text) != "" {
			p.typed = sn.Text // a one-line slash command
		} else {
			p.body = sn.Text
		}
	default:
		data, err := os.ReadFile(step.File)
		if err != nil {
			return nil, &Refused{Reason: fmt.Sprintf("cannot read %s: %v", step.File, err)}
		}
		p.body = string(data)
		if strings.TrimSpace(p.body) == "" {
			return nil, &Refused{Reason: fmt.Sprintf("%s is empty", step.File)}
		}
	}
	if name := skill.Command(p.typed); p.codex && name != "" && !harness.CodexCommand(name) && where.Found(name) {
		p.skill = name
	} else if name := skill.Dollar(p.typed); p.codex && name != "" && where.Found(name) {
		p.skill = name // typed as Codex takes it already
	}
	if p.body != "" {
		first := firstLine(p.body)
		if name := skill.Command(first); name != "" {
			// The skill's line is typed, and the rest attached to it, so the
			// prompt opens with the skill as the owner's would; a session told
			// to run a typed-only skill from a file refuses. A snippet goes
			// the same way under its key, as planlab's handle-review does with
			// words after it; claude-steps knows it by the skill, and by the
			// snippet's opening where the line typed holds it.
			// Codex starts a skill a $-mention names, whatever its file says
			// of the model starting it.
			p.typedOnly = !p.codex && where.TypedOnly(name)
			switch found := where.Found(name); {
			case p.typedOnly || !queue && found:
				p.command, p.body = typedHead(first, p.body)
				if p.codex && !harness.CodexCommand(name) {
					p.skill = name
				}
			case !found && !strings.ContainsAny(name, ":/") && !strings.Contains(strings.Fields(first)[0][1:], "/") && p.asFile == "":
				// A plugin's skill is not looked for, so only a plain name is said to be missing.
				p.asFile = fmt.Sprintf("its first line names /%s, a skill this session does not have", name)
			}
		}
	}
	return p, nil
}

// untypable says why Claude Code would record a typed line as something
// other than what was typed, "" when it would not: more than one short
// line, which it keeps only the end of; a control character, which is a key
// press; a leading ! or #, which switch its input box to a shell command or
// a memory.
func untypable(line string) string {
	if strings.Contains(line, "\n") || len(line) > maxLine {
		return "Claude Code keeps only the end of a line this long"
	}
	return garbled(line)
}

// garbled says why typing would turn one line into something else, whatever
// its length: a control character, a leading ! or #.
func garbled(line string) string {
	switch {
	case strings.IndexFunc(line, unicode.IsControl) >= 0:
		return fmt.Sprintf("a control character (%q) typed into Claude Code is a key press", line[strings.IndexFunc(line, unicode.IsControl):][:1])
	case line[0] == '!' || line[0] == '#':
		return fmt.Sprintf("Claude Code takes a line starting with %q as a shell command or a memory", line[:1])
	}
	return ""
}

// typedHead splits a file step whose first line, first, starts a skill:
// the line to type and the rest. A first line that typing would garble is
// typed as the command alone, its words going with the rest; how much of a
// long one fits beside the rest's mention is decided when it is saved
// (fitHead).
func typedHead(first, body string) (command, rest string) {
	_, after, _ := strings.Cut(strings.TrimLeft(body, "\n\t "), first)
	rest = strings.TrimLeft(after, "\n")
	if garbled(first) == "" {
		return first, rest
	}
	command = "/" + skill.Command(first)
	args := strings.TrimSpace(first[strings.Index(first, command)+len(command):])
	return command, strings.TrimSpace(args + "\n\n" + rest)
}

// fitHead cuts a skill's line to room bytes, so it fits beside the
// mention of the file that carries the rest: at the dash a brief's pointer
// puts between the skill's words and the goal. Past that, a typed-only
// skill is typed as the command alone, since it starts only when typed; any
// other skill's line stays whole in the file (ok false), where its words
// keep the skill's arguments and claude-steps reads a snippet's opening.
func fitHead(command string, room int, typedOnly bool) (head, cont string, ok bool) {
	if len(command) <= room {
		return command, "", true
	}
	if i := strings.Index(command, " — "); i > 0 && i <= room {
		return command[:i], strings.TrimSpace(command[i+len(" — "):]), true
	}
	if !typedOnly {
		return "", "", false
	}
	name := "/" + skill.Command(command)
	return name, strings.TrimSpace(command[strings.Index(command, name)+len(name):]), true
}

func firstLine(s string) string {
	for l := range strings.SplitSeq(s, "\n") {
		if strings.TrimSpace(l) != "" {
			return strings.TrimSpace(l)
		}
	}
	return ""
}

// send admits, records, delivers and confirms one planned step, decided on
// view, on the session the action read.
func (a *action) send(p *plan, opt SendOptions, view string) (*Sent, error) {
	d, b, o := a.d, a.b, a.o
	intent := newIntent()
	var freed []string
	err := b.Locked(func(evs []batch.Event) error {
		members := batch.Members(evs)
		freed = nil
		if opt.Answer != nil {
			if _, refused := d.openAsk(b, evs, opt.Answer.Ask); refused != nil {
				return refused // another run answered it since this one read
			}
		}
		if opt.Hold != "" {
			if h := d.holder(evs, members, opt.Hold, o.Label); h.held() {
				// The refused session is left untouched, so no wake of its own comes: one in the batch is parked.
				park := ""
				if batch.Find(members, o.Label) != nil {
					park = o.View.String()
				}
				return &holdRefused{Refused{Reason: fmt.Sprintf("%s is held by %s since %s, %s", opt.Hold, h.Session, h.Since.In(b.Zone()).Format("15:04"), h.why()),
					Next: d.holdNext(b, h, o.Label, park, d.sendCommand(o.View.String(), p.step, opt), false)}, opt.Hold, p.step, ""}
			}
		}
		var add []batch.Event
		for _, h := range batch.Holds(evs) {
			// A hold covers the step sent with it. One whose step has ended is
			// free already; a step sent to its holder without it puts that on
			// record, since the holder working again would otherwise read as
			// the held work going on.
			if h.Session != o.Label || h.Name == opt.Hold || d.holder(evs, members, h.Name, "").held() {
				continue
			}
			freed = append(freed, h.Name)
			add = append(add, batch.Event{At: d.now(), Kind: batch.KindFree, Session: o.Label, Hold: h.Name, Intent: h.Intent,
				Reason: fmt.Sprintf("the step that took it had ended, and %s's next went without --hold %s", o.Label, h.Name)})
		}
		// What the session will read is saved before it is told to read it.
		if p.command != "" && (p.file() != "" || len(p.command) > maxLine) {
			// Codex starts a skill only from its typed $-mention, so its
			// head stays typed however long the line, as a typed-only one's.
			head, cont, ok := fitHead(p.command, maxLine-len(" "+pointer("", p.codex))-b.SendPathRoom(o.Label), p.typedOnly || p.codex)
			if ok {
				p.command, p.cont = head, cont
			} else {
				p.body, p.command = p.command+"\n\n"+p.body, ""
			}
		}
		switch {
		case p.command != "" && p.file() == "":
			p.typed = p.command // the file held only the skill's line
		case p.command != "":
			path, err := b.SaveSend(o.Label, []byte(p.file()+"\n"))
			if err != nil {
				return err
			}
			p.path, p.typed = path, p.command+" "+pointer(path, p.codex)
		case p.file() != "":
			path, err := b.SaveSend(o.Label, []byte(p.file()+"\n"))
			if err != nil {
				return err
			}
			p.path, p.typed = path, pointer(path, opt.Queue || p.codex)
		}
		if p.skill != "" && skill.Command(p.typed) == p.skill {
			p.typed = dollar(p.typed)
		}
		if p.skill != "" && strings.HasPrefix(strings.TrimSpace(p.typed), "$"+p.skill) {
			a.skill = p.skill // Codex is to resolve it, which its prompt says
		}
		if an := opt.Answer; an != nil {
			add = append(add, batch.Event{At: d.now(), Kind: batch.KindAnswer, Ref: an.Ask, Source: an.Source, Took: an.Took, Explained: an.Explained, Intent: intent})
		}
		add = append(add, batch.Event{At: d.now(), Kind: batch.KindSendIntent, Session: o.Label, Intent: intent,
			Hold: opt.Hold, View: view, Key: p.key, Text: p.typed, Path: p.path, Mode: p.mode()})
		return b.Append(add...)
	})
	if err != nil {
		return nil, unsent(err, d.sendCommand(view, p.step, opt))
	}
	record := func(e batch.Event) {
		e.At, e.Session, e.Intent, e.Hold, e.View = d.now(), o.Label, intent, opt.Hold, view
		_ = b.Append(e)
	}
	failed := func(err error) {
		var e batch.Event
		if f, ok := errors.AsType[*Failed](err); ok && (f.Login || f.account != "") {
			if f.Login {
				f.Next = d.relaunch(o, p.step) // the relaunch carries this step
			} else {
				f.Next = d.limitNext(o, p.step) // and so does the one from a usage limit
			}
			e.Account = o.Session.Account // and every relaunch and reopen steers clear of this account
			if lim := o.Frontier.Error; lim != nil && lim.Limit {
				e.Due = lim.Resets // until its limit lifts
			}
		}
		e.Kind, e.Reason = batch.KindFailure, recorded(err)
		record(e)
	}

	outcome, err := a.deliver(p.typed, d.sendCommand(view, p.step, opt))
	if berr := a.bind(o); berr != nil && err == nil {
		err = &Failed{What: fmt.Sprintf("the step reached %s, and the conversation it runs (%s) could not be put on record: %v", o.Label, o.Session.ID, berr),
			Next: "read it for its view, " + d.run("read", o.Label) + "; the next send, respond or close on that view puts its conversation on record"}
	}
	sent := &Sent{Label: o.Label, Outcome: outcome, Typed: p.typed, Path: p.path, From: p.from, AsFile: p.asFile, Freed: freed, Showed: a.showed}
	if outcome != "" {
		record(batch.Event{Kind: batch.KindSend, Outcome: outcome, Mode: p.mode(), Text: p.typed, Path: p.path, Key: p.key, Prompts: a.prompts})
	}
	if err != nil {
		// What the box showed goes to the driver, not the record, as it may
		// be the owner's words; a result with an outcome prints it already.
		if f, ok := errors.AsType[*Failed](err); ok && a.showed != "" && outcome == "" {
			f.private += fmt.Sprintf("; before the step was typed, its input box showed %q", clip(a.showed, 80))
		}
		failed(err)
		return sent, err
	}
	return sent, nil
}

func stepSummary(s Step) string {
	switch {
	case s.Line != "":
		return s.Line
	case s.Key != "":
		return "snippet " + s.Key + " " + s.Text
	default:
		return "file " + s.File
	}
}
