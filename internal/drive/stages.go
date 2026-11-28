package drive

import (
	"fmt"
	"strings"
	"time"

	"github.com/qiushiyan/drive/internal/progress"
)

// What a session's transcript shows of its stages, in the words every
// surface says them in: status, its JSON, the owner's page and a wake. Each
// is a dated fact from claude-steps, and none of these words says a stage is
// done, passed or owed.

// stageStep is a step a stage is dated by, and the commits counted since it.
type stageStep struct {
	Stage   string
	Step    progress.Step
	Commits int
}

// newestStep is the newest thing that happened under a stage: its run, or a
// request pasted for it, one made after the run included. A prompt that only
// names a skill is neither, so talk of a review never reads as one. The
// commits are counted from the run alone.
func newestStep(st progress.Stage) (stageStep, bool) {
	var now stageStep
	found := false
	if st.Step != nil && !st.Step.Mention() {
		now, found = stageStep{st.Name, *st.Step, st.Commits}, true
	}
	for _, a := range st.Asked {
		if !a.Mention() && (!found || !a.At.Before(now.Step.At)) {
			now, found = stageStep{Stage: st.Name, Step: a}, true
		}
	}
	return now, found
}

// stageNow is the stage a session is at: the one whose newest step is newest.
// Of two taken at once, as one paste asks for both, the later in the
// configuration's order.
func stageNow(s progress.Summary) (stageStep, bool) {
	var now stageStep
	found := false
	for _, st := range s.Stages {
		if n, ok := newestStep(st); ok && (!found || !n.Step.At.Before(now.Step.At)) {
			now, found = n, true
		}
	}
	return now, found
}

// cell is a step in one cell: "review: review-r3, 5 commits since".
func (s stageStep) cell() string {
	return joinWords(", ", s.Stage+": "+stepName(s.Step), commitsSince(s.Commits))
}

// commitsSince is how many commits were seen since a step, "" for none: the
// reader misses a subagent's and a script's, so a zero would read as code a
// review covers when it may not.
func commitsSince(n int) string {
	if n == 0 {
		return ""
	}
	return plural(n, "commit") + " since"
}

// stepName is a step in a word or two, and how it went where a tool said.
func stepName(s progress.Step) string {
	name := s.Name
	var went []string
	switch s.Kind {
	case "skill":
		if s.Via == "slash" {
			name = "/" + name
		}
		if s.Failed {
			went = append(went, "failed to load")
		}
	case "read":
		name = "read " + name
	case "snippet":
		name = "pasted " + name
	case "mention":
		return "only named in a prompt"
	case "round":
		// A round whose run failed can still come back, with envoy's word on it.
		if s.Failed {
			went = append(went, "its run returned an error")
		}
		if s.CollectFailed {
			went = append(went, "its collect returned an error")
		}
		if s.Outcome != "" && s.Outcome != "ok" {
			went = append(went, "envoy said "+s.Outcome)
		}
	default: // a kind a newer claude-steps has
		name = strings.TrimSpace(s.Kind + " " + name)
	}
	if len(went) > 0 {
		name += " (" + strings.Join(went, ", ") + ")"
	}
	return name
}

// agoAt is a time with its age, as every line about a step gives it.
func agoAt(t time.Time, zone *time.Location, now time.Time) string {
	return clock(t, zone, now) + " (" + ago(now.Sub(t)) + " ago)"
}

// stageLines is a line per stage anything happened under, and the stages
// nothing did.
func stageLines(s progress.Summary, zone *time.Location, now time.Time) (lines, none []string) {
	width := 0
	for _, st := range s.Stages {
		width = max(width, len(st.Name))
	}
	for _, st := range s.Stages {
		var words []string
		if step := st.Step; step != nil {
			name, back := stepName(*step), ""
			if step.Kind == "snippet" {
				// It was asked for, and no run is seen; a build only ever is.
				name = "requested: " + name
			}
			if step.CollectedAt != nil && !step.CollectFailed {
				back = "result back " + clock(*step.CollectedAt, zone, now)
			}
			// The commits stand by the step they are counted from, which for a
			// round is its dispatch: those before its result are not its reading.
			words = append(words, joinWords(", ", agoAt(step.At, zone, now)+"  "+name, commitsSince(st.Commits), back))
		}
		for _, a := range st.Asked {
			if a.Mention() {
				words = append(words, "named in a prompt after that, at "+clock(a.At, zone, now))
			} else {
				words = append(words, "asked after that: "+stepName(a)+" at "+clock(a.At, zone, now))
			}
		}
		for _, f := range st.Failed {
			words = append(words, "tried: "+stepName(f)+" at "+clock(f.At, zone, now))
		}
		if len(words) == 0 {
			none = append(none, st.Name)
			continue
		}
		lines = append(lines, fmt.Sprintf("%-*s  %s", width, st.Name, strings.Join(words, "; ")))
	}
	return lines, none
}

// commitsSeen is what a session committed in all, "" for none seen.
func commitsSeen(s progress.Summary, zone *time.Location, now time.Time) string {
	if s.Commits == 0 {
		return ""
	}
	return plural(s.Commits, "commit") + " seen, the newest " + agoAt(s.CommitAt, zone, now)
}

// transcriptLines is what a wake says of a session's transcript: its stages,
// its commits and pull requests, and what the reader may lack.
func transcriptLines(s progress.Summary, zone *time.Location, now time.Time) []string {
	lines, none := stageLines(s, zone, now)
	if len(none) > 0 {
		lines = append(lines, "no step under "+strings.Join(none, ", "))
	}
	if len(s.Stages) == 0 {
		lines = append(lines, "claude-steps has no stages configured")
	}
	if seen := commitsSeen(s, zone, now); seen != "" {
		lines = append(lines, seen)
	}
	for _, p := range s.PRs {
		how := "linked"
		if p.Opened {
			how = "opened"
		}
		lines = append(lines, how+" "+prName(p))
	}
	return append(lines, s.Lacks...)
}

// joinWords joins the words that say something.
func joinWords(sep string, words ...string) string {
	var out []string
	for _, w := range words {
		if w != "" {
			out = append(out, w)
		}
	}
	return strings.Join(out, sep)
}

// summaries reads what claude-steps shows of each session named, in one
// call; empty without a progress source or a session to name. Every reader
// of a stage or a pull request comes through here, so status, the page,
// metrics and a wake cannot read a session two ways.
func (d *Driver) summaries(sids []string) map[string]progress.SummaryRead {
	if d.Progress == nil {
		return nil
	}
	var ids []string
	seen := map[string]bool{"": true}
	for _, id := range sids {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	read, err := d.Progress.Summaries(ids)
	if err != nil {
		read = map[string]progress.SummaryRead{}
		for _, id := range ids {
			read[id] = progress.SummaryRead{Err: err}
		}
	}
	return read
}
