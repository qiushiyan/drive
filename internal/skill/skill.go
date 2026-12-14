// Package skill answers whether a slash command starts only when typed: a
// skill whose SKILL.md sets `disable-model-invocation: true` cannot be
// started by the model, so a file that tells the session to run it is
// refused inside the session, silently from the driver's side.
package skill

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/qiushiyan/drive/internal/gitenv"
)

var slash = regexp.MustCompile(`^\s*/([A-Za-z0-9][A-Za-z0-9_.:-]*)`)

// Command is the skill a line starts, such as "strategic-review" for
// "/strategic-review 9531"; "" when the line is not a slash command.
func Command(line string) string {
	if m := slash.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	return ""
}

var mention = regexp.MustCompile(`^\s*\$([A-Za-z][A-Za-z0-9_.:-]*)(?:\s|$)`)

// Dollar is the skill a line starts by Codex's $-mention, such as "rex" for
// "$rex what does send-key do?"; "" when it starts with none ("$5 a month").
func Dollar(line string) string {
	if m := mention.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	return ""
}

// Where is where a session looks for its skills: the directory it works in
// and its CLI's configuration directory. Codex looks under a repository's
// .agents/skills as well as Claude Code's .claude/skills.
type Where struct {
	Home, Config, Dir string
	Agents            bool
}

// TypedOnly says whether a session would find the skill name with model
// invocation turned off. A skill it cannot find is not typed-only: it may
// be a built-in command or a plugin's.
func (w Where) TypedOnly(name string) bool {
	name = strings.TrimPrefix(name[strings.LastIndex(name, ":")+1:], "/")
	for _, base := range w.searchPath() {
		if typedOnly(filepath.Join(base, name, "SKILL.md")) {
			return true
		}
	}
	return false
}

// Found says whether a session would find the skill name in a skill file of
// its own, rather than as a built-in command or a plugin's, which may read
// their arguments as they please.
func (w Where) Found(name string) bool {
	name = strings.TrimPrefix(name[strings.LastIndex(name, ":")+1:], "/")
	for _, base := range w.searchPath() {
		if _, err := os.Stat(filepath.Join(base, name, "SKILL.md")); err == nil {
			return true
		}
	}
	return false
}

func (w Where) searchPath() []string {
	var out []string
	if w.Dir != "" {
		out = append(out, filepath.Join(w.Dir, ".claude/skills"))
		if w.Agents {
			out = append(out, filepath.Join(w.Dir, ".agents/skills"))
		}
		git := exec.Command("git", "-C", w.Dir, "rev-parse", "--show-toplevel")
		git.Env = gitenv.Env()
		if top, err := git.Output(); err == nil {
			top := strings.TrimSpace(string(top))
			out = append(out, filepath.Join(top, ".claude/skills"))
			if w.Agents {
				out = append(out, filepath.Join(top, ".agents/skills"))
			}
		}
	}
	if w.Config != "" {
		out = append(out, filepath.Join(w.Config, "skills"))
	}
	return append(out, filepath.Join(w.Home, ".claude/skills"), filepath.Join(w.Home, ".agents/skills"))
}

func typedOnly(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if !sc.Scan() || strings.TrimSpace(sc.Text()) != "---" {
		return false
	}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "---" {
			return false
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "disable-model-invocation" {
			return strings.TrimSpace(v) == "true"
		}
	}
	return false
}
