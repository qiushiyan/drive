// Package harness names the coding-agent CLIs drive runs and controls
// (Claude Code, Antigravity CLI / Neon and Codex), keeping per-CLI identity,
// launch, screen-box and capability facts in one place.
package harness

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/qiushiyan/drive/internal/config"
	"github.com/qiushiyan/drive/internal/shell"
)

// Harness identifiers recorded in batch events and accepted on --cli.
const (
	Claude = "claude"
	Agy    = "agy"
	Codex  = "codex"
)

// Known names the CLIs drive reads, for a message about a block that runs
// none of them.
const Known = "Claude Code, Antigravity CLI or Codex"

// Spec describes one coding-agent CLI's runtime shape and capabilities.
type Spec struct {
	Name             string   // canonical name: "claude", "agy", "codex"
	Title            string   // what messages call it: "Claude Code", "Antigravity CLI (neon)", "Codex"
	RexApp           string   // Rex program_status app/id: "claude", "antigravity", "codex"
	PromptGlyph      string   // input box prompt glyph: "❯", ">" or "›"
	InterruptKeys    []string // keys that interrupt a working turn
	SupportsQueue    bool     // mid-turn queued sends are recorded in the transcript
	SupportsStages   bool     // claude-steps reads this harness's transcripts
	SupportsAccounts bool     // multi-account launcher/failover via headroom
	PadOnRetry       bool     // 8-space retry padding on dropped first characters
	PromptBeforeID   bool     // idle session has no conversation id until its first prompt
}

var specs = map[string]Spec{
	Claude: {
		Name:             Claude,
		Title:            "Claude Code",
		RexApp:           "claude",
		PromptGlyph:      "❯",
		InterruptKeys:    []string{"ctrl+c"},
		SupportsQueue:    true,
		SupportsStages:   true,
		SupportsAccounts: true,
		PadOnRetry:       true,
		PromptBeforeID:   false,
	},
	Agy: {
		Name:             Agy,
		Title:            "Antigravity CLI (neon)",
		RexApp:           "antigravity",
		PromptGlyph:      ">",
		InterruptKeys:    []string{"escape", "escape"},
		SupportsQueue:    false,
		SupportsStages:   false,
		SupportsAccounts: false,
		PadOnRetry:       false,
		PromptBeforeID:   true,
	},
	// Codex's TUI is a client of a shared app-server daemon, which runs the
	// thread and writes its rollout; Rex reports the TUI. The rollout exists
	// only once the first prompt lands, so the session's id is found then.
	// Its composer runs vim mode, where Esc leaves INSERT before a second
	// one interrupts (seen live, 0.177.4): the keys are chosen from the
	// footer, these being the INSERT mode's.
	Codex: {
		Name:             Codex,
		Title:            "Codex",
		RexApp:           "codex",
		PromptGlyph:      "›",
		InterruptKeys:    []string{"escape", "escape"},
		SupportsQueue:    false,
		SupportsStages:   false,
		SupportsAccounts: false,
		PadOnRetry:       false,
		PromptBeforeID:   true,
	},
}

// Normalize maps a CLI flag or alias (such as "", "x", "neon", "antigravity",
// "cx") to its canonical harness name.
func Normalize(name string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", Claude, "x":
		return Claude, nil
	case Agy, "neon", "antigravity":
		return Agy, nil
	case Codex, "cx":
		return Codex, nil
	default:
		return "", fmt.Errorf("unknown --cli %q (use claude, neon or codex)", name)
	}
}

// Lookup returns the spec for name, defaulting empty/unknown to Claude.
func Lookup(name string) Spec {
	if s, ok := specs[name]; ok {
		return s
	}
	return specs[Claude]
}

// CodexRead is the Codex version whose screens and rollouts drive's reading
// of Codex was built against.
const CodexRead = "0.179.0"

// codexCommands are Codex's own slash commands, as 0.177.4's / menu lists
// them, which a skill of the same name must not take over when a step is
// typed to Codex. A skill that shares
// a name with one is started by typing its $-mention.
var codexCommands = []string{
	"agents", "app", "approve", "archive", "btw", "cd", "clear", "compact", "config", "copy",
	"daemon", "daybreak", "delete", "diff", "exit", "experimental", "export", "fast", "feedback", "fork",
	"goal", "hooks", "ide", "import", "init", "keymap", "logout", "mcp", "memories", "mention",
	"model", "new", "permissions", "pets", "plan", "plugins", "presets", "ps", "pwd", "quit",
	"raw", "rc", "recap", "rename", "resume", "review", "side", "skills", "status", "statusline",
	"stop", "subagents", "theme", "title", "tui", "usage", "vim", "voice", "warnings", "worktree",
}

// CodexCommand says whether /name is Codex's own command.
func CodexCommand(name string) bool { return slices.Contains(codexCommands, name) }

// Recognize names the CLI one of a block's Rex program_status records is
// from, by its id, app or effective app, as the CLI's RexApp: "" and false
// for a record of a program drive does not read, such as the "claude-code"
// one Rex keeps beside Claude Code's own hook record.
func Recognize(id, app, effective string) (string, bool) {
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		if a := specs[name].RexApp; id == a || app == a || effective == a {
			return a, true
		}
	}
	return "", false
}

// ByApp returns the harness spec matching a Rex program_status app/id.
func ByApp(app string) (Spec, bool) {
	if app == "" {
		return specs[Claude], true
	}
	for _, s := range specs {
		if s.RexApp == app {
			return s, true
		}
	}
	return Spec{}, false
}

// Caller reads the running driver's session identity from the environment.
// Claude Code sets $CLAUDE_CODE_SESSION_ID; Antigravity CLI sets
// $ANTIGRAVITY_CONVERSATION_ID.
func Caller(getenv func(string) string) (sid, block, cfgDir, kind string) {
	block = getenv("REX_BLOCK")
	if id := getenv("CLAUDE_CODE_SESSION_ID"); id != "" {
		return id, block, getenv("CLAUDE_CONFIG_DIR"), Claude
	}
	if id := getenv("ANTIGRAVITY_CONVERSATION_ID"); id != "" {
		return id, block, getenv("ANTIGRAVITY_APP_DATA_DIR"), Agy
	}
	return "", block, "", ""
}

// LaunchOptions are the per-open flags LaunchLine translates into a shell line.
type LaunchOptions struct {
	Harness string
	Account string
	Model   string
	Effort  string
	Resume  string
}

// LaunchLine builds the login-zsh command that launches a session through the
// owner's own launcher (x for Claude, neon for Agy, astra or cx for Codex), never
// bypassing shell wrappers such as agy()'s folder trust and Planlab --add-dir
// overlay, or cx's account placement through headroom.
func LaunchLine(cfg config.Config, opt LaunchOptions) string {
	var env []string
	for k, v := range cfg.LaunchEnv {
		env = append(env, k+"="+shell.Quote(v))
	}
	sort.Strings(env)

	kind := cmp.Or(opt.Harness, Claude)
	if kind == Codex {
		launcher := cfg.CodexLauncher
		if launcher == "" {
			// The long window is the owner's choice, not Codex's default.
			launcher = "astra --long"
			if opt.Model != "" {
				// Astra pins its own model. Pass an explicit selection only once.
				launcher = "cx"
			}
		}
		return codexLine(strings.TrimSpace(strings.Join(env, " ")+" "+launcher), opt)
	}
	var launcher string
	switch kind {
	case Agy:
		launcher = cmp.Or(cfg.AgyLauncher, "neon")
	default:
		launcher = cmp.Or(cfg.Launcher, "x")
		switch {
		case opt.Account == "primary":
			launcher += "-" + cfg.PrimaryName
		case opt.Account != "":
			launcher += "-" + opt.Account
		}
	}
	cmd := strings.TrimSpace(strings.Join(env, " ") + " " + launcher)
	if opt.Model != "" && !(kind == Agy && strings.EqualFold(opt.Model, "neon")) {
		cmd += " --model " + shell.Quote(opt.Model)
	}
	if opt.Effort != "" {
		cmd += " --effort " + shell.Quote(opt.Effort)
	}
	if opt.Resume != "" {
		cmd += " --resume " + shell.Quote(opt.Resume)
	}
	return cmd
}

// codexLine is Codex's launch: a resume is its subcommand, an effort is a
// config override, since codex takes no --effort.
func codexLine(launcher string, opt LaunchOptions) string {
	cmd := launcher
	if opt.Resume != "" {
		cmd += " resume " + shell.Quote(opt.Resume)
	}
	if opt.Model != "" {
		cmd += " --model " + shell.Quote(opt.Model)
	}
	if opt.Effort != "" {
		cmd += " -c " + shell.Quote("model_reasoning_effort="+opt.Effort)
	}
	return cmd
}
