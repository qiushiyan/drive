package drive

import (
	"fmt"
	"strings"

	"github.com/qiushiyan/drive/internal/harness"
	"github.com/qiushiyan/drive/internal/session"
	"github.com/qiushiyan/drive/internal/shell"
)

// text is free text in a command line, such as a step's line or a park's
// reason, which a driver's agent wrote and which may start with anything.
type text string

// run is a drive command line a message gives the driver to run as written.
// Each word is one shell word; the batch the action ran in is named, since
// the line may run after its driver has started another, or for a driver
// that must otherwise name itself; and free text goes after every flag,
// behind -- when it starts with a dash, which drive would read as a flag.
// words are strings (commands, flags and their values) and texts.
func (d *Driver) run(words ...any) string {
	if b, err := d.Batch(); err == nil {
		return d.runIn(b.Meta.Name, words...)
	}
	return "drive " + join(words...)
}

// again is this run's own command, as its driver ran it, in its batch: what
// to run once whatever stopped it has passed.
func (d *Driver) again() string { return d.run(lineWords(d.Line)...) }

// runIn is run for batch name, or for no batch when name is "".
func (d *Driver) runIn(name string, words ...any) string {
	if name == "" {
		return "drive " + join(words...)
	}
	return "drive " + join(append([]any{"--batch", name}, words...)...)
}

// join is the words of a command line, as run orders and quotes them.
func join(words ...any) string {
	var fixed, free []string
	dash := false
	for _, w := range words {
		switch w := w.(type) {
		case string:
			fixed = append(fixed, w)
		case text:
			if w != "" {
				free = append(free, string(w))
				dash = dash || strings.HasPrefix(string(w), "-")
			}
		default:
			panic(fmt.Sprintf("a command word is a string or a text, not %T", w))
		}
	}
	if dash {
		fixed = append(fixed, "--")
	}
	return shell.Join(append(fixed, free...)...)
}

// stepWords is a step as drive send and drive open take it.
func stepWords(s Step) []any {
	switch {
	case s.Key != "":
		return []any{"--snippet", s.Key, text(s.Text)}
	case s.File != "":
		return []any{"--file", s.File}
	}
	return []any{text(s.Line)}
}

// sendCommand is the drive send that delivers step on view with opt.
func (d *Driver) sendCommand(view string, step Step, opt SendOptions) string {
	words := append([]any{"send", view}, stepWords(step)...)
	if opt.Queue {
		words = append(words, "--queue")
	}
	if opt.Hold != "" {
		words = append(words, "--hold", opt.Hold)
	}
	return d.run(words...)
}

// openCommand is the drive open that opens label with opt and step.
func (d *Driver) openCommand(label string, opt OpenOptions, step Step) string {
	words := []any{"open", label}
	cli := ""
	if opt.CLI == harness.Agy {
		cli = "neon"
	} else if opt.CLI != "" && opt.CLI != harness.Claude {
		cli = opt.CLI
	}
	for _, f := range [][2]string{{"--cli", cli}, {"--dir", opt.Dir}, {"--resume", opt.Resume}, {"--account", opt.Account}, {"--model", opt.Model}, {"--effort", opt.Effort}, {"--hold", opt.Hold}} {
		if f[1] != "" {
			words = append(words, f[0], f[1])
		}
	}
	for _, f := range [][2]string{{"--from", opt.From}, {"--brief", opt.Brief}} {
		if f[1] != "" {
			words = append(words, f[0], f[1])
		}
	}
	if opt.Goal != nil {
		words = append(words, "--goal="+*opt.Goal) // one word, so a goal starting with a dash stays the flag's value
	}
	return d.run(append(words, stepWords(step)...)...)
}

// stopJob is the step that has a session stop a background job of its own:
// the session knows its jobs and can end them, where a driver's shell would
// be reaching into a session it only reads and sends to.
func (d *Driver) stopJob(view string, job session.Shell) string {
	if job.Command == codexJob {
		// Codex's /stop runs locally and leaves no prompt to confirm by.
		return d.run("send", view, text("Stop the background terminal you left running: it should have ended."))
	}
	return d.run("send", view, text(fmt.Sprintf("Stop your background job (%s): it should have ended.", clip(job.Command, 120))))
}
