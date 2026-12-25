// Package drive is what a driver does to the Claude Code sessions it drives:
// read where each stands, send its next step, answer a prompt, wait for its
// turn, close it. Each action is decided on a view the driver read and is
// refused once the session has moved past it; it is admitted under the
// batch's lock, recorded before it touches the session, and confirmed from
// the session's transcript before it is reported done. What to send and
// when stays the driver's judgment.
package drive

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/config"
	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/progress"
	"github.com/qiushiyan/drive/internal/rex"
	"github.com/qiushiyan/drive/internal/session"
	"github.com/qiushiyan/drive/internal/turn"
)

// Driver holds what every action needs.
type Driver struct {
	Term     rex.Terminal
	Host     session.Host
	Store    batch.Store
	Cfg      config.Config
	Progress progress.Source
	Pickups  Pickups // brief, which places a brief's worktree for an open
	Watches  Watches
	Sampler  Sampler // the machine's, which KeepSampler runs while a batch is live
	Self     string  // this executable, which a watch runs
	Now      func() time.Time
	Sleep    func(time.Duration)
	Poll     time.Duration // how often a wait looks; 2 s when zero

	// BatchName pins the batch an action works in. A watch carries it, so a
	// wake from an old batch never acts in a new one.
	BatchName string
	// DriverName is the driver the command runs for: its current batch is
	// the one actions work in, when no batch is pinned.
	DriverName string
	// Line is the command as the driver ran it, without --batch or
	// --driver, for a refusal that has it run again for one driver.
	Line []string
	// Caller is the Claude Code session the command runs in, when it runs in
	// one: a session batch's driver is known by it, and a chat driver's
	// shell runs in none.
	Caller Caller

	bound    *batch.Batch // the batch Batch resolved, for the selection in boundFor
	boundFor string
}

// Caller is a coding-agent session (Claude Code or Antigravity CLI) a
// command runs in, as its environment names it: the session, the Rex block
// it runs in, its configuration/app-data directory, and its harness.
type Caller struct {
	SID     string
	Block   string
	Config  string
	Harness string
}

// Refused is an action drive would not take in the state the session is in.
// Nothing was done; Next says what would make it possible.
type Refused struct {
	Reason string
	Next   string

	account string // an account whose login the refusal found rejected
	cause   error  // what the refusal stands for, such as batch.ErrNoBatch
}

func (r *Refused) Unwrap() error { return r.cause }

func (r *Refused) Error() string {
	if r.Next == "" {
		return r.Reason
	}
	return r.Reason + "\nnext: " + r.Next
}

// serverDown refuses an action that found Rex's server not running: nothing
// was done, and drive never starts the server, which would hand every pane
// it opens this process's environment.
func serverDown(again string) *Refused {
	return &Refused{Reason: "Rex's server is not running, so no session in it can be read or reached; drive never starts it",
		Next: "tell the owner if they did not stop it, and run this again once it runs: " + again, cause: rex.ErrNoServer}
}

// explain splits an error into what happened and the next it gives.
func explain(err error) (why, next string) {
	if r, ok := errors.AsType[*Refused](err); ok {
		return r.Reason, r.Next
	}
	if f, ok := errors.AsType[*Failed](err); ok {
		return f.What, f.Next
	}
	return err.Error(), ""
}

// Failed is an action that was tried and did not end as asked.
type Failed struct {
	What  string
	Next  string
	Login bool // the session's login or API was the failure, not the delivery

	account string // an account the failure found taking no step: at its usage limit
	// private follows What for the driver and stays off the batch's record:
	// what a session's input box showed, which may be the owner's words.
	private string
}

func (f *Failed) Error() string {
	if f.Next == "" {
		return f.What + f.private
	}
	return f.What + f.private + "\nnext: " + f.Next
}

// recorded is what the batch's record keeps of an error: a failure without
// its private part.
func recorded(err error) string {
	if f, ok := errors.AsType[*Failed](err); ok && f.private != "" {
		g := *f
		g.private = ""
		return g.Error()
	}
	return err.Error()
}

// Time reads the driver's clock, which a test sets: every time drive prints
// or records comes from it.
func (d *Driver) Time() time.Time { return d.now() }

func (d *Driver) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Driver) sleep(t time.Duration) {
	if d.Sleep != nil {
		d.Sleep(t)
		return
	}
	time.Sleep(t)
}

func (d *Driver) poll() time.Duration {
	if d.Poll > 0 {
		return d.Poll
	}
	return 2 * time.Second
}

// glance is how often a wait on a transcript asks whether it was written.
const glance = 100 * time.Millisecond

// untilWritten waits for s's transcript to hold something not read yet, at
// most limit: what a session does next lands there at no set time, and
// looking only every limit left a driver waiting on what had already landed.
// The limit still ends it, for what a look reads elsewhere: Rex's record, the
// screen, a conversation that has no id yet.
func (d *Driver) untilWritten(s *session.Session, limit time.Duration) {
	written := s.Written()
	for end := d.now().Add(limit); d.now().Before(end); {
		d.sleep(min(glance, end.Sub(d.now())))
		if written() {
			return
		}
	}
}

// zoneOf is where times are shown: the batch's zone, else this machine's.
func zoneOf(b *batch.Batch) *time.Location {
	if b != nil {
		return b.Zone()
	}
	return time.Local
}

// Batch is the batch actions work in, resolved once for a command: the one
// --batch pins, else the current batch of the driver --driver names, else
// the current batch of the driver that names none, while no named driver
// drives one. A command a named driver did not name itself on is refused,
// never run in another driver's batch: nothing in a chat driver's shell
// says which driver runs it.
func (d *Driver) Batch() (*batch.Batch, error) {
	sel := d.BatchName + "\x00" + d.DriverName
	if d.bound != nil && d.boundFor == sel {
		return d.bound, nil
	}
	b, err := d.resolve()
	if err != nil {
		return nil, err
	}
	d.bound, d.boundFor = b, sel
	return b, nil
}

// rebind forgets the batch a command resolved, once it changed which batch
// its driver drives.
func (d *Driver) rebind() { d.bound = nil }

func (d *Driver) resolve() (*batch.Batch, error) {
	if d.BatchName != "" {
		b, err := d.Store.Get(d.BatchName)
		if err != nil {
			return nil, &Refused{Reason: err.Error(), cause: err}
		}
		if driver := batch.DriverOf(b.Meta); d.DriverName != "" && driver != d.DriverName {
			return nil, &Refused{Reason: fmt.Sprintf("batch %s is %s, not driver %s's", b.Meta.Name, driverWords(driver), d.DriverName)}
		}
		return b, nil
	}
	if d.DriverName != "" {
		b, err := d.Store.Current(d.DriverName)
		if errors.Is(err, batch.ErrNoBatch) {
			return nil, d.noBatchOf(d.DriverName, err)
		}
		if err != nil {
			return nil, &Refused{Reason: err.Error(), cause: err}
		}
		return b, nil
	}
	live, err := d.Store.Live()
	if err != nil {
		return nil, &Refused{Reason: err.Error(), cause: err}
	}
	if b := drivenBy(live, d.Caller.SID); b != nil {
		return b, nil // a session batch's driver is known by where its command ran
	}
	var unnamed *batch.Batch
	var named []*batch.Batch
	for _, b := range live {
		if batch.DriverOf(b.Meta) == "" {
			unnamed = b
		} else {
			named = append(named, b)
		}
	}
	if len(named) > 0 {
		return nil, d.nameYourself(named, unnamed)
	}
	if unnamed == nil {
		return nil, &Refused{Reason: batch.ErrNoBatch.Error(), cause: batch.ErrNoBatch}
	}
	return unnamed, nil
}

// noBatchOf refuses a command for a driver that drives no batch now: one
// whose last batch ended starts its next, and a name no batch ever had is
// most likely mistyped, so it is not offered as a new driver.
func (d *Driver) noBatchOf(driver string, cause error) *Refused {
	metas, _ := d.Store.List()
	last := ""
	for _, m := range metas {
		if batch.DriverOf(m) == driver {
			last = m.Name
		}
	}
	if last == "" {
		return &Refused{Reason: fmt.Sprintf("no batch has ever had driver %s", driver), cause: cause,
			Next: "the drivers and their batches: " + d.runIn("", "batch", "list")}
	}
	start := fmt.Sprintf("`drive batch new NAME --webhook %s`", driver)
	if b, err := d.Store.Get(last); err == nil && b.Meta.Wake == batch.WakeSession {
		start = fmt.Sprintf("`drive batch new NAME --driver %s`, from the Claude Code session that drives it", driver)
	}
	return &Refused{Reason: fmt.Sprintf("driver %s drives no batch now; its last, %s, ended", driver, last), cause: cause,
		Next: fmt.Sprintf("read it: %s; or start its next: %s", d.runIn(last, "status"), start)}
}

// nameYourself refuses a command that named no driver on a machine where
// named drivers drive batches, with the command again for each.
func (d *Driver) nameYourself(named []*batch.Batch, unnamed *batch.Batch) *Refused {
	var drives, runs []string
	for _, b := range named {
		driver := batch.DriverOf(b.Meta)
		drives = append(drives, fmt.Sprintf("%s drives %s", driver, b.Meta.Name))
		runs = append(runs, "drive "+join(append([]any{"--driver", driver}, lineWords(d.Line)...)...))
	}
	if unnamed != nil {
		drives = append(drives, fmt.Sprintf("a driver of no name drives %s", unnamed.Meta.Name))
		runs = append(runs, d.runIn(unnamed.Meta.Name, lineWords(d.Line)...))
	}
	r := &Refused{Reason: "this command names no driver, and named drivers drive batches here: " + strings.Join(drives, ", "),
		Next: "run it as the driver you are: " + strings.Join(runs, "; "), cause: errUnnamed}
	if d.Caller.SID != "" && d.Caller.Block != "" {
		// A Claude Code session is none of the chat drivers, so it reads their
		// batches by name, which leaves no trace of their hearing.
		var reads []string
		for _, b := range named {
			reads = append(reads, d.runIn(b.Meta.Name, lineWords(d.Line)...))
		}
		r.Reason = "this Claude Code session drives no batch, and named drivers drive batches here: " + strings.Join(drives, ", ")
		r.Next = "to drive, start your own batch, which makes this session its driver: `drive batch new NAME`; to read another's, name it: " + strings.Join(reads, "; ")
		if in := d.driverBlock(d.Caller.Block); in != nil {
			r.Reason = fmt.Sprintf("this block drives batch %s under another conversation than this one", in.Meta.Name)
			r.Next = "if this session drives it now: " + d.runIn("", "batch", "use", in.Meta.Name)
			r.cause = nil // its own batch is what it reads in, once it says so
		}
	}
	return r
}

// drivenBy is the live session batch the Claude Code session sid drives, nil
// when it drives none.
func drivenBy(live []*batch.Batch, sid string) *batch.Batch {
	if sid == "" {
		return nil
	}
	for _, b := range live {
		if b.Meta.Wake != batch.WakeSession {
			continue
		}
		if evs, err := b.Events(); err == nil {
			if reg, ok := batch.Driving(evs); ok && reg.SID == sid {
				return b
			}
		}
	}
	return nil
}

// BatchDrivenBy is the live batch the Claude Code session sid drives, nil when
// it drives none. A batch whose record cannot be read is an error, since it
// may be the one sid drives.
func (d *Driver) BatchDrivenBy(sid string) (*batch.Batch, error) {
	live, err := d.Store.Live()
	if err != nil {
		return nil, err
	}
	if b := drivenBy(live, sid); b != nil {
		return b, nil
	}
	for _, b := range live {
		if _, err := b.Events(); err != nil {
			return nil, fmt.Errorf("batch %s cannot be read, so whether this session drives it is unknown: %w", b.Meta.Name, err)
		}
	}
	return nil, nil
}

// drives says the command runs as b's driver, as far as its environment
// tells: a session batch's driver is the Claude Code session it registered,
// and a chat driver's shell runs in no Claude Code session.
func (d *Driver) drives(b *batch.Batch, evs []batch.Event) bool {
	if b.Meta.Wake == batch.WakeSession {
		reg, ok := batch.Driving(evs)
		return ok && d.Caller.SID != "" && reg.SID == d.Caller.SID
	}
	return d.Caller.SID == ""
}

// driverAt is the block a session batch's driver runs in now: the one it
// registered in, or where its tab was reopened since; false when its
// conversation runs nowhere.
func (d *Driver) driverAt(reg batch.Registration) (block string, runs bool) {
	if reg.RegisteredIn != "" {
		if s, err := session.Locate(d.Term, d.Host, reg.RegisteredIn); err == nil && s.ID == reg.SID {
			return reg.RegisteredIn, true
		}
	}
	return d.runsIn(reg.SID)
}

// driverBlock names the live session batch whose driver was registered in
// block, nil when none was. A batch outlives its drive and a tab can be
// reused, so what runs there now is driverHere's to say.
func (d *Driver) driverBlock(block string) *batch.Batch {
	live, err := d.Store.Live()
	if err != nil {
		return nil
	}
	for _, b := range live {
		if b.Meta.Wake != batch.WakeSession {
			continue
		}
		if evs, err := b.Events(); err == nil {
			if reg, ok := batch.Driving(evs); ok && reg.RegisteredIn != "" && reg.RegisteredIn == block {
				return b
			}
		}
	}
	return nil
}

func lineWords(line []string) []any {
	out := make([]any, len(line))
	for i, w := range line {
		out[i] = w
	}
	return out
}

// driverWords names a batch's driver in a sentence.
func driverWords(driver string) string {
	if driver == "" {
		return "a driver of no name's"
	}
	return "driver " + driver + "'s"
}

// Observation is one session as it stands, read in a batch: what a message
// about it says, of its wake or of another account, is that batch's.
type Observation struct {
	in       *batch.Batch  // nil outside any batch
	Label    string        // the batch's label, or the block's short id outside the batch
	Member   *batch.Member // nil outside the batch
	Session  *session.Session
	Frontier turn.Frontier
	View     turn.View
	Input    turn.InputKind
	Typed    string // the input box's text, typed or suggested
	// unread is why its screen, and so its box, could not be read: no box
	// read is no box seen.
	unread error
}

// State is where the session's turn stands, in one word.
func (o *Observation) State() State { return turnState(o.Session, o.Frontier) }

func (o *Observation) zone() *time.Location { return zoneOf(o.in) }

// target resolves a label in the batch or a block id to the session's
// label and block, without reading the session.
func (d *Driver) target(members []*batch.Member, ref string) (label, block string, err error) {
	if m := batch.Find(members, ref); m != nil {
		return m.Label, m.Block, nil
	}
	id, err := d.findBlock(ref)
	if err != nil {
		return "", "", err
	}
	return rex.Short(id), id, nil
}

// own takes the lock key, a session's block or a label being opened, for
// one action in b described by what; release gives it back. A second driver
// acting meanwhile is refused with what the first is doing, and a second run
// of this batch's driver, as a chat bot's runs can overlap, is told the
// first is its own.
func (d *Driver) own(b *batch.Batch, label, key, what string) (release func(), err error) {
	name := ""
	if b != nil {
		name = b.Meta.Name
	}
	release, err = d.Store.Own(key, name, what)
	if busy, ok := errors.AsType[*batch.Busy](err); ok {
		since := busy.Since.In(zoneOf(b)).Format("15:04:05")
		if name != "" && busy.Batch == name {
			return nil, &Refused{Reason: fmt.Sprintf("your own drive run is %s (pid %d, since %s), in this batch", busy.What, busy.PID, since),
				Next: fmt.Sprintf("let it finish; once it is done, %s shows where it stands", d.run("read", label))}
		}
		return nil, &Refused{Reason: fmt.Sprintf("another driver is %s (pid %d, since %s)", busy.What, busy.PID, since),
			Next: fmt.Sprintf("leave %s to it; once it is done, %s shows where it stands", label, d.run("read", label))}
	}
	return release, err
}

// elsewhere is a session another live batch drives: the batch, and the
// label the session has there.
type elsewhere struct {
	in    *batch.Batch
	label string
}

func (e *elsewhere) String() string {
	return fmt.Sprintf("%s in batch %s, %s", e.label, e.in.Meta.Name, strings.TrimSuffix(driverWords(batch.DriverOf(e.in.Meta)), "'s"))
}

// drivenElsewhere names the live batch other than b that drives block, or
// the conversation sid when it is known, nil when none does. A session
// belongs to the live batch that brought it in last, so a driver that carries
// a session over into its next batch keeps it; the per-block lock only keeps
// two drivers from acting on it at once.
func (d *Driver) drivenElsewhere(b *batch.Batch, block, sid string) (*elsewhere, error) {
	live, err := d.Store.Live()
	if err != nil {
		return nil, err
	}
	var since time.Time // when b brought it in
	if b != nil {
		evs, err := b.Events()
		if err != nil {
			return nil, err
		}
		members := batch.Members(evs)
		m := memberOf(members, block)
		if m == nil || m.Closed {
			m = conversation(members, sid)
		}
		if m != nil && !m.Closed {
			since = m.Joined
		}
	}
	for _, o := range live {
		if b != nil && o.Meta.Name == b.Meta.Name {
			continue
		}
		evs, err := o.Events()
		if err != nil {
			return nil, err
		}
		members := batch.Members(evs)
		for _, m := range []*batch.Member{memberOf(members, block), conversation(members, sid)} {
			if m != nil && !m.Closed && !m.Joined.Before(since) {
				return &elsewhere{in: o, label: m.Label}, nil
			}
		}
	}
	return nil, nil
}

// memberOf is the member whose block is block exactly.
func memberOf(members []*batch.Member, block string) *batch.Member {
	for _, m := range members {
		if m.Block == block {
			return m
		}
	}
	return nil
}

// conversation is the member whose conversation is sid: the open one, else
// the last to close, nil when no member's is.
func conversation(members []*batch.Member, sid string) *batch.Member {
	var out *batch.Member
	for _, m := range members {
		if sid == "" || m.SID != sid {
			continue
		}
		if !m.Closed {
			return m
		}
		if out == nil || m.ClosedAt.After(out.ClosedAt) {
			out = m
		}
	}
	return out
}

// errOther is a member's block that runs another conversation than the
// member's own, such as one started in its tab since: its own session is gone
// from there, and nothing said of it holds for the one that runs.
var errOther = fmt.Errorf("another conversation runs in its block: %w", session.ErrNoSession)

// errUnnamed is what a command that named no driver meets where named
// drivers drive batches: it cannot tell whose batch it acts in.
var errUnnamed = errors.New("named drivers drive batches here")

// runsIn is the block a conversation runs in now, in any Rex session.
func (d *Driver) runsIn(sid string) (block string, runs bool) {
	if sid == "" {
		return "", false
	}
	blocks, err := d.Term.Blocks("")
	if err != nil {
		return "", false
	}
	for _, bl := range blocks {
		// Asked by the conversation, a Codex TUI that can show it says so,
		// where inferring its thread may not tell.
		if s, err := session.Locate(d.Term, d.Host, bl.ID, sid); err == nil && s.ID == sid {
			return bl.ID, true
		}
	}
	return "", false
}

// adoptCommand is the adopt that brings the conversation sid, which runs in
// block, to its driver: under the label it has in the batch, else under label.
func (d *Driver) adoptCommand(members []*batch.Member, sid, block, label string) string {
	if conversation(members, sid) != nil {
		return d.run("adopt", rex.Short(block))
	}
	return d.run("adopt", rex.Short(block), "--as", label)
}

// ownedHere refuses an action of b's on a session another live batch drives.
func (d *Driver) ownedHere(b *batch.Batch, label, block string) error {
	if b == nil {
		return nil
	}
	e, err := d.drivenElsewhere(b, block, "")
	if err != nil || e == nil {
		return err
	}
	return &Refused{Reason: fmt.Sprintf("%s is %s; only that driver acts on it", label, e)}
}

// observe reads one session in batch b, whose sessions are members. ref is
// a label in the batch or a block id.
func (d *Driver) observe(b *batch.Batch, members []*batch.Member, ref string) (*Observation, error) {
	label, block, err := d.target(members, ref)
	if err != nil {
		return nil, err
	}
	return d.observeBlock(b, members, label, block)
}

// observeBlock reads the session in a block already resolved, under label: a
// reader that holds Rex's block list asks it nothing again.
func (d *Driver) observeBlock(b *batch.Batch, members []*batch.Member, label, block string) (*Observation, error) {
	o := &Observation{in: b}
	o.Label, o.Member = label, batch.Find(members, label)
	known := ""
	if m := o.Member; m != nil && m.Block == block && !m.Closed {
		known = m.SID
	}
	s, err := session.Locate(d.Term, d.Host, block, known)
	var unknown *session.CodexUnknown
	switch {
	case errors.Is(err, rex.ErrNoServer):
		return nil, serverDown(d.again())
	case errors.As(err, &unknown):
		return nil, &Refused{Reason: fmt.Sprintf("%s (block %s) runs Codex, and %v", o.Label, rex.Short(block), err),
			Next: "look at its screen, which says what it works on: " + d.run("read", o.Label, "--screen") + "; if it is a session you should drive, ask the owner which it is", cause: err}
	case errors.Is(err, session.ErrNoSession):
		return nil, &Refused{Reason: fmt.Sprintf("%s (block %s) runs no %s session", o.Label, rex.Short(block), harness.Known),
			Next: "it may have exited; " + d.run("status") + " lists the sessions that are running", cause: err}
	case err != nil:
		return nil, &Refused{Reason: fmt.Sprintf("%s (block %s) cannot be read: %v", o.Label, rex.Short(block), err),
			Next: "the block may be gone; " + d.run("status") + " lists what is running", cause: err}
	}
	if m := o.Member; m != nil && !m.Starting && m.SID != "" && s.ID != "" && s.ID != m.SID {
		return nil, &Refused{Reason: fmt.Sprintf("%s's block %s runs another conversation (%s) than %s's own (%s)", o.Label, rex.Short(block), s.ID, o.Label, m.SID),
			Next: d.goneNext(b, m, nil, errOther), cause: errOther}
	}
	o.Session = s
	if o.Frontier, err = s.Frontier(); err != nil {
		return nil, fmt.Errorf("reading %s's transcript: %w", o.Label, err)
	}
	o.Frontier.Error = liveError(s, o.Frontier)
	o.View = turn.ViewOf(o.Label, s.ID, o.Frontier)
	if screen, err := s.InputScreen(d.Term); err == nil {
		o.Input, o.Typed = turn.InputBoxFor(screen, o.Session.Spec().PromptGlyph)
	} else {
		o.unread = err
	}
	// A prompt draws its options where the box was: behind a ❯ that reads as
	// typed text, or, as Claude Code's box is read by the rule above it, as
	// no box.
	claude := o.Session.HarnessName() == harness.Claude
	if o.State().onPrompt() && (o.Input == turn.InputTyped || claude && o.Input == turn.InputUnknown) {
		o.Input, o.Typed = turn.InputPrompt, ""
	}
	return o, nil
}

func (d *Driver) findBlock(ref string) (string, error) {
	blocks, err := d.Term.Blocks("")
	if errors.Is(err, rex.ErrNoServer) {
		return "", serverDown(d.again())
	}
	if err != nil {
		return "", err
	}
	var hits []string
	for _, b := range blocks {
		if b.ID == ref || (len(ref) >= 6 && strings.HasSuffix(b.ID, ref)) {
			hits = append(hits, b.ID)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return "", &Refused{Reason: fmt.Sprintf("no session or block named %q", ref),
			Next: d.run("status") + " lists the batch's sessions by label and the other coding-agent sessions by block"}
	default:
		return "", &Refused{Reason: fmt.Sprintf("%q names %d blocks", ref, len(hits)), Next: "give more of the block id"}
	}
}

// inBatch is the batch an action works in, nil when there is none: a
// session outside any batch is still read and answered.
func (d *Driver) inBatch() (*batch.Batch, error) {
	b, err := d.Batch()
	if errors.Is(err, batch.ErrNoBatch) && d.BatchName == "" && d.DriverName == "" {
		return nil, nil
	}
	return b, err
}

// readMembers is members for a read of ref. A read changes nothing, so a
// block is read outside any batch even where named drivers drive batches and
// the command named none, as a session that drives nothing reads the tabs
// beside it: the read says which batch, if any, drives it. A label still
// needs its batch named.
func (d *Driver) readMembers(ref string) (*batch.Batch, []*batch.Member, error) {
	b, _, members, err := d.members()
	if err == nil || !errors.Is(err, errUnnamed) || d.BatchName != "" || d.DriverName != "" {
		return b, members, err
	}
	if _, ferr := d.findBlock(ref); ferr != nil {
		return nil, nil, err
	}
	return nil, nil, nil
}

// members reads the batch's sessions; with no batch there are none.
func (d *Driver) members() (*batch.Batch, []batch.Event, []*batch.Member, error) {
	b, err := d.inBatch()
	if b == nil || err != nil {
		return nil, nil, nil, err
	}
	evs, err := b.Events()
	if err != nil {
		return nil, nil, nil, err
	}
	return b, evs, batch.Members(evs), nil
}

// checkView refuses an action decided on a view the session has moved past,
// naming the prompt it moved on and, from the batch's record evs, the step
// drive sent that the prompt is: several runs act on one batch, and a run
// refused over another's step should know the session did not move alone.
// Queued sends only need the session to have received nothing since.
func (d *Driver) checkView(o *Observation, v turn.View, promptOnly bool, evs []batch.Event) error {
	zone := o.zone()
	cur := o.View
	if v.Prompt == cur.Prompt && (promptOnly || v.Reply == cur.Reply) {
		return nil
	}
	what, on := "it has written more since", ", answering "
	if v.Prompt != cur.Prompt {
		what, on = "it has received another prompt since", ": "
	}
	if p := o.Frontier.Newest(); p != nil {
		step := sentStep(evs, o.Label, *p, zone)
		if step == "" {
			step = fmt.Sprintf("its newest prompt (%s: %s)", p.At.In(zone).Format("15:04"), clip(promptText(*p), 80))
		}
		what += on + step
	}
	return &Refused{Reason: fmt.Sprintf("%s has moved past view %s: %s", o.Label, v, what),
		Next: "read it again and decide on what it shows now: " + d.run("read", o.Label)}
}

// sentStep names the step drive sent to label that prompt p is, as the
// batch's record evs has it: "" for a prompt drive did not send.
func sentStep(evs []batch.Event, label string, p turn.Prompt, zone *time.Location) string {
	if !p.Known {
		return ""
	}
	for _, e := range slices.Backward(evs) {

		if e.Kind != batch.KindSend || e.Session != label || e.Text == "" || strings.TrimSpace(e.Text) != strings.TrimSpace(p.Text) {
			continue
		}
		what := fmt.Sprintf("the step %q", clip(stepOf(e), 60))
		switch {
		case e.Key != "":
			what = "the " + e.Key + " snippet"
		case e.Mode == "file":
			what = "the file step"
		}
		return what + " drive sent at " + e.At.In(zone).Format("15:04")
	}
	return ""
}

func promptText(p turn.Prompt) string {
	if !p.Known {
		return "(a slash command, queued)"
	}
	return p.Text
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func tail(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return "…" + string(r[len(r)-n:])
	}
	return s
}
