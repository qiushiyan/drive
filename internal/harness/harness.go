// Package harness names the coding-agent CLIs drive runs and controls
// (Claude Code and Antigravity CLI / Neon), keeping per-CLI identity, launch,
// screen-box and capability facts in one place.
package harness

import (
	"cmp"
	"fmt"
	"sort"
	"strings"

	"github.com/qiushiyan/drive/internal/config"
	"github.com/qiushiyan/drive/internal/shell"
)

// Harness identifiers recorded in batch events and accepted on --cli.
const (
	Claude = "claude"
	Agy    = "agy"
)

// Spec describes one coding-agent CLI's runtime shape and capabilities.
type Spec struct {
	Name             string   // canonical name: "claude", "agy"
	RexApp           string   // Rex program_status app/id: "claude", "antigravity"
	PromptGlyph      string   // input box prompt glyph: "❯" or ">"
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
		RexApp:           "antigravity",
		PromptGlyph:      ">",
		InterruptKeys:    []string{"escape", "escape"},
		SupportsQueue:    false,
		SupportsStages:   false,
		SupportsAccounts: false,
		PadOnRetry:       false,
		PromptBeforeID:   true,
	},
}

// Normalize maps a CLI flag or alias (such as "", "x", "neon", "antigravity")
// to its canonical harness name.
func Normalize(name string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", Claude, "x":
		return Claude, nil
	case Agy, "neon", "antigravity":
		return Agy, nil
	default:
		return "", fmt.Errorf("unknown harness %q (use claude or neon)", name)
	}
}

// Lookup returns the spec for name, defaulting empty/unknown to Claude.
func Lookup(name string) Spec {
	if s, ok := specs[name]; ok {
		return s
	}
	return specs[Claude]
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
// owner's own launcher (x for Claude, neon for Agy), never bypassing shell
// wrappers such as agy()'s folder trust and Planlab --add-dir overlay.
func LaunchLine(cfg config.Config, opt LaunchOptions) string {
	var env []string
	for k, v := range cfg.LaunchEnv {
		env = append(env, k+"="+shell.Quote(v))
	}
	sort.Strings(env)

	kind := cmp.Or(opt.Harness, Claude)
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
