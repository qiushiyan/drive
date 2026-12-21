// Package rex is drive's view of Rex, the terminal multiplexer the sessions
// run in: the status Claude Code publishes for each block, the screen, typing
// and keys, and opening and closing blocks. CLI is the implementation that
// runs the `rex` command; tests substitute their own Terminal.
package rex

import (
	"bufio"
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/qiushiyan/drive/internal/harness"
)

// ErrNoServer is a call that found no Rex server running. drive never
// starts one: a server takes the environment of the process that started
// it into every pane it opens, and one a watch's call started on 10-29 gave
// every pane a chat driver's NO_COLOR=1, FORCE_COLOR=0 and TERM=dumb.
var ErrNoServer = errors.New("Rex's server is not running")

// The exit statuses the rex CLI documents for a call that failed, which
// drive tells failures apart by: Rex words its messages for people and
// may reword them in any release. Each holds from preview.21 on.
const (
	exitTarget      = 3 // a target was not found, or more than one was
	exitUnreachable = 4 // the server could not be reached
)

// ErrNoSession is a Rex session, named by its label or id, that no longer
// runs, as after its server restarted.
var ErrNoSession = errors.New("no such Rex session")

// ErrNoBlock is a block that no longer runs: closed, or ended with its
// server.
var ErrNoBlock = errors.New("no such Rex block")

// IsSessionID says whether ref names a Rex session by its id, which ends with
// the session, rather than by its label, which a new session can take.
func IsSessionID(ref string) bool { return strings.HasPrefix(ref, "session:") }

// Status is what a coding agent last published for a block through Rex's
// program_status: idle, working, done, blocked (Kind permission, question or
// auth) or error.
type Status struct {
	App       string // "claude", "antigravity" or "codex"; empty treated as "claude"
	State     string
	Kind      string
	Msg       string
	UpdatedAt time.Time
	PID       int // the agent process
}

// Block is one terminal block.
type Block struct {
	ID      string // "block:<uuid>"
	Label   string
	Window  string // the window number the user counts tabs by; "-" when detached
	Tab     string // the tab's name, as the user reads it; "" when detached
	Session string // the Rex session's label
}

// Short is the six characters people and the bot call a block by.
func Short(id string) string {
	if len(id) >= 6 {
		return id[len(id)-6:]
	}
	return id
}

// Open says how to start a block.
type Open struct {
	Session string
	Dir     string
	Label   string
	Command []string
}

// Terminal is everything drive asks of Rex.
type Terminal interface {
	// Status is Claude Code's record for the block; nil when no Claude runs there.
	Status(block string) (*Status, error)
	// Blocks lists the blocks of a session, or of every session when it is "".
	Blocks(session string) ([]Block, error)
	// Foreground names the program in front in the block.
	Foreground(block string) (string, error)
	// Capture is the screen as text, or with its terminal sequences when vt.
	Capture(block string, vt bool) (string, error)
	// Type writes text into the block as if typed.
	Type(block, text string) error
	// Key presses keys, such as "enter", "escape", "ctrl+c".
	Key(block string, keys ...string) error
	// Run opens a block and returns its id; ErrNoSession when o's session
	// does not run.
	Run(o Open) (string, error)
	// New starts o's session, by its label, with the block as its first,
	// and returns the block's id. Rex gives two sessions one label, so a
	// caller that may race another runs New under a lock, after Run.
	New(o Open) (string, error)
	// Close closes a block.
	Close(block string) error
	// EnsureSession resolves ref, a Rex session's label or id, to its
	// label, starting a session under a label unless one runs, and says
	// whether it started it. An id names only a session that runs.
	EnsureSession(ref string) (label string, started bool, err error)
}

// lenient takes JSON as rex prints it.
var lenient = json.JoinOptions(jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true))

// CLI runs the rex command.
type CLI struct {
	Bin string // default "rex" from PATH
}

func (c CLI) bin() string {
	if c.Bin != "" {
		return c.Bin
	}
	if b := os.Getenv("DRIVE_REX"); b != "" {
		return b
	}
	return "rex"
}

// scoping are the variables a Rex pane sets for what runs in it, which
// scope the rex CLI's lookups to that pane's session, window, block and
// client (from preview.23, REX_BLOCK alone names its session): from a pane
// in another session, every block drive names reads as not found. drive
// names its sessions and blocks itself.
var scoping = []string{"REX_SESSION", "REX_WINDOW", "REX_BLOCK", "REX_CLIENT"}

// callError is a rex command that failed, as its stderr's first line says,
// its exit status, and the kind of failure it was, if drive tells it apart.
type callError struct {
	msg  string
	code int
	kind error
}

func (e *callError) Error() string { return e.msg }
func (e *callError) Unwrap() error { return e.kind }

// onBlock runs a call that names a block by its id, which no other block
// shares, so a target Rex did not find is that block (ErrNoBlock).
func (c CLI) onBlock(args ...string) ([]byte, error) {
	out, err := c.run(args...)
	if e, ok := errors.AsType[*callError](err); ok && e.code == exitTarget {
		e.kind = ErrNoBlock
	}
	return out, err
}

// inSession runs a call that names a Rex session by ref, its label or id,
// or Rex's default session when ref is "". Two sessions can share a label,
// which Rex refuses with the status of one it did not find, and so is a
// default while more than one session runs, so the call failed for want of
// the session (ErrNoSession) only when no session answers to ref.
func (c CLI) inSession(ref string, args ...string) ([]byte, error) {
	out, err := c.run(args...)
	if e, ok := errors.AsType[*callError](err); ok && e.code == exitTarget && ref != "" {
		all, lerr := c.sessions()
		if lerr == nil && !slices.ContainsFunc(all, func(s sessionRow) bool { return s.ID == ref || s.Label == ref }) {
			e.kind = ErrNoSession
		}
	}
	return out, err
}

// sessionRow is a Rex session as `rex session ls --json` lists it.
type sessionRow struct {
	ID    string `json:"session_id"`
	Label string `json:"label"`
}

// sessions lists the Rex sessions that run. A label can hold spaces and
// two sessions can share one, so only the JSON tells them apart.
func (c CLI) sessions() ([]sessionRow, error) {
	out, err := c.run("session", "ls", "--json")
	if err != nil {
		return nil, err
	}
	var ls struct {
		Sessions []sessionRow `json:"sessions"`
	}
	if err := json.Unmarshal(out, &ls, lenient); err != nil {
		return nil, fmt.Errorf("rex session ls: %w", err)
	}
	return ls.Sessions, nil
}

// run runs rex, never starting a server that is not running (ErrNoServer),
// and outside any pane's scope.
func (c CLI) run(args ...string) ([]byte, error) {
	cmd := exec.Command(c.bin(), append([]string{"--autostart=false"}, args...)...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(scoping, k)
	})
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		e := &callError{msg: fmt.Sprintf("rex %s: %s", args[0], firstLine(msg))}
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			e.code = exit.ExitCode()
		}
		if e.code == exitUnreachable {
			e.kind = ErrNoServer
		}
		return out, e
	}
	return out, nil
}

func firstLine(s string) string {
	if before, _, ok := strings.Cut(s, "\n"); ok {
		return before
	}
	return s
}

// Status implements Terminal. A block that no longer exists reads as an error.
func (c CLI) Status(block string) (*Status, error) {
	out, err := c.onBlock("block", "call", "-b", block, "program_status")
	if err != nil {
		return nil, err
	}
	st, err := StatusOf(out)
	if err != nil {
		return nil, fmt.Errorf("rex program_status for %s: %w", block, err)
	}
	return st, nil
}

// StatusOf reads a block's program_status answer: the record of the CLI
// drive reads, as harness.Recognize knows them, nil when the block has none.
func StatusOf(out []byte) (*Status, error) {
	var st struct {
		Records []struct {
			ID           string `json:"id"`
			App          string `json:"app"`
			EffectiveApp string `json:"effective_app"`
			State        string `json:"state"`
			Kind         string `json:"kind"`
			Msg          string `json:"msg"`
			UpdatedAt    string `json:"updated_at"`
			Owner        struct {
				PID int `json:"pid"`
			} `json:"owner"`
		} `json:"records"`
	}
	if err := json.Unmarshal(out, &st, lenient); err != nil {
		return nil, err
	}
	for _, r := range st.Records {
		if app, ok := harness.Recognize(r.ID, r.App, r.EffectiveApp); ok {
			at, _ := time.Parse(time.RFC3339Nano, r.UpdatedAt)
			return &Status{App: app, State: r.State, Kind: r.Kind, Msg: r.Msg, UpdatedAt: at, PID: r.Owner.PID}, nil
		}
	}
	return nil, nil
}

// Blocks implements Terminal. Across sessions, each is listed by its id,
// since its label can hold spaces or be another session's too.
func (c CLI) Blocks(session string) ([]Block, error) {
	sessions := []sessionRow{{ID: session, Label: session}}
	if session == "" {
		listed, err := c.sessions()
		if err != nil {
			return nil, err
		}
		sessions = listed
	}
	var all []Block
	for _, s := range sessions {
		out, err := c.inSession(s.ID, "block", "ls", "-s", s.ID, "--json")
		if err != nil {
			return nil, err
		}
		var ls struct {
			Blocks []struct {
				ID    string `json:"block_id"`
				Label string `json:"label"`
			} `json:"blocks"`
		}
		if err := json.Unmarshal(out, &ls, lenient); err != nil {
			return nil, fmt.Errorf("rex block ls -s %s: %w", s.ID, err)
		}
		// The window number is only in the table form: WINDOW ID FLAVOR LABEL PLACEMENT.
		windows := map[string]string{}
		if table, err := c.run("block", "ls", "-s", s.ID); err == nil {
			sc := bufio.NewScanner(bytes.NewReader(table))
			for sc.Scan() {
				if f := strings.Fields(sc.Text()); len(f) >= 2 {
					windows[f[1]] = f[0]
				}
			}
		}
		// A block's label is what its program shows, which for Claude Code is
		// its status line; the name the user gave the tab is its window's.
		tabs := map[string]string{}
		if out, err := c.inSession(s.ID, "window", "ls", "-s", s.ID, "--json"); err == nil {
			var ws struct {
				Windows []struct {
					Label  string `json:"label"`
					Layers []struct {
						Blocks []struct {
							ID string `json:"block_id"`
						} `json:"blocks"`
					} `json:"layers"`
				} `json:"windows"`
			}
			if json.Unmarshal(out, &ws, lenient) == nil {
				for _, w := range ws.Windows {
					for _, l := range w.Layers {
						for _, b := range l.Blocks {
							tabs[b.ID] = w.Label
						}
					}
				}
			}
		}
		for _, b := range ls.Blocks {
			w := windows[Short(b.ID)]
			if w == "" {
				w = "-"
			}
			all = append(all, Block{ID: b.ID, Label: b.Label, Window: w, Tab: strings.TrimPrefix(tabs[b.ID], w+" "), Session: s.Label})
		}
	}
	return all, nil
}

// Capture implements Terminal.
func (c CLI) Capture(block string, vt bool) (string, error) {
	args := []string{"capture", "-b", block}
	if vt {
		args = append(args, "--format", "vt")
	} else {
		args = append(args, "--trim", "--unwrap")
	}
	out, err := c.onBlock(args...)
	return string(out), err
}

// Type implements Terminal.
func (c CLI) Type(block, text string) error {
	_, err := c.onBlock("send", "-b", block, text)
	return err
}

// Key implements Terminal.
func (c CLI) Key(block string, keys ...string) error {
	_, err := c.onBlock(append([]string{"send-key", "-b", block}, keys...)...)
	return err
}

// Run implements Terminal.
func (c CLI) Run(o Open) (string, error) {
	args := []string{"run", "--focus=false", "--shell", "none", "--json", "-c", o.Dir, "--label", o.Label}
	if o.Session != "" {
		args = append(args, "-s", o.Session)
	}
	out, err := c.inSession(o.Session, append(append(args, "--"), o.Command...)...)
	if err != nil {
		return "", err
	}
	var res struct {
		BlockIDs []string `json:"block_ids"`
	}
	if err := json.Unmarshal(out, &res, lenient); err != nil || len(res.BlockIDs) == 0 {
		return "", fmt.Errorf("rex run printed no block id: %s", firstLine(string(out)))
	}
	return res.BlockIDs[0], nil
}

// New implements Terminal.
func (c CLI) New(o Open) (string, error) {
	out, err := c.run(append([]string{"new", o.Session, "--json", "--shell", "none", "-c", o.Dir, "--"}, o.Command...)...)
	if err != nil {
		return "", err
	}
	var res struct {
		Windows []struct {
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := json.Unmarshal(out, &res, lenient); err != nil || len(res.Windows) == 0 || len(res.Windows[0].BlockIDs) == 0 {
		return "", fmt.Errorf("rex new printed no block id: %s", firstLine(string(out)))
	}
	block := res.Windows[0].BlockIDs[0]
	// rex new labels no block. drive knows the block by its id; the label
	// only finds a block whose open its driver never recorded.
	_, _ = c.run("block", "rename", "-s", o.Session, block, o.Label)
	return block, nil
}

// EnsureSession implements Terminal.
func (c CLI) EnsureSession(ref string) (string, bool, error) {
	all, err := c.sessions()
	if err != nil {
		return "", false, err
	}
	for _, s := range all {
		if s.ID == ref || s.Label == ref {
			return s.Label, false, nil
		}
	}
	if IsSessionID(ref) {
		return "", false, fmt.Errorf("no Rex session has id %s: %w", ref, ErrNoSession)
	}
	if _, err := c.run("session", "new", ref); err != nil {
		return "", false, err
	}
	return ref, true, nil
}

// Foreground implements Terminal.
func (c CLI) Foreground(block string) (string, error) {
	out, err := c.onBlock("block", "call", "-b", block, "process")
	if err != nil {
		return "", err
	}
	var p struct {
		Foreground struct {
			Name string `json:"name"`
		} `json:"foreground"`
	}
	if err := json.Unmarshal(out, &p, lenient); err != nil {
		return "", fmt.Errorf("rex block call process: %w", err)
	}
	return p.Foreground.Name, nil
}

// Close implements Terminal.
func (c CLI) Close(block string) error {
	_, err := c.onBlock("block", "close", block)
	return err
}
