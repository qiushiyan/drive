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

// stageNow is the stage a session is at: the one whose step is newest. A
// step is a run or a pasted request; a prompt that only names a skill is
// neither, so talk of a review never reads as one. Of two taken at once, as
// one paste asks for both, the later in the configuration's order.
func stageNow(s progress.Summary) (progress.Stage, bool) {
	var now progress.Stage
	found := false
	for _, st := range s.Stages {
		if st.Step == nil || st.Step.Mention() || found && st.Step.At.Before(now.Step.At) {
			continue
		}
		now, found = st, true
	}
	return now, found
}

// stageCell is a stage in one cell: "review: review-r3, 5 commits since".
func stageCell(st progress.Stage) string {
	return joinWords(", ", st.Name+": "+stepName(*st.Step), commitsSince(st))
}

// commitsSince is how many commits were seen since a stage's step, "" for
// none: the reader misses a subagent's and a script's, so a zero would read
// as code a review covers when it may not.
func commitsSince(st progress.Stage) string {
	if st.Commits == 0 {
		return ""
	}
	return plural(st.Commits, "commit") + " since"
}

// stepName is a step in a word or two, and how it went where a tool said.
func stepName(s progress.Step) string {
	name := s.Name
	switch s.Kind {
	case "skill":
		if s.Via == "slash" {
			name = "/" + name
		}
		if s.Failed {
			name += " (failed to load)"
		}
	case "read":
		name = "read " + name
	case "snippet":
		name = "pasted " + name
	case "mention":
		return "only named in a prompt"
	case "round":
		switch {
		case s.Failed:
			name += " (its run returned an error)"
		case s.CollectFailed:
			name += " (its collect returned an error)"
		case s.Outcome != "" && s.Outcome != "ok":
			name += " (envoy said " + s.Outcome + ")"
		}
	default: // a kind a newer claude-steps has
		name = strings.TrimSpace(s.Kind + " " + name)
	}
	return name
}

// transcriptLines is what a wake says of a session's transcript: a line per
// stage with a step, the stages with none, and what the reader may lack.
func transcriptLines(s progress.Summary, zone *time.Location, now time.Time) []string {
	at := func(t time.Time) string { return clock(t, zone, now) + " (" + ago(now.Sub(t)) + " ago)" }
	width := 0
	for _, st := range s.Stages {
		width = max(width, len(st.Name))
	}
	var lines, none []string
	for _, st := range s.Stages {
		var words []string
		if step := st.Step; step != nil {
			name, asked, back := stepName(*step), "", ""
			if step.Kind == "snippet" {
				// It was asked for, and no run is seen; a build only ever is.
				name = "requested: " + name
			}
			if step.Asked != nil {
				asked = "asked for by " + stepName(*step.Asked)
			}
			if step.CollectedAt != nil && !step.CollectFailed {
				back = "result back " + clock(*step.CollectedAt, zone, now)
			}
			// The commits stand by the step they are counted from, which for a
			// round is its dispatch: those before its result are not its reading.
			words = append(words, joinWords(", ", at(step.At)+"  "+name, commitsSince(st), asked, back))
		}
		for _, a := range st.Asked {
			words = append(words, "asked after that: "+stepName(a)+" at "+clock(a.At, zone, now))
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
	if len(none) > 0 {
		lines = append(lines, "no step under "+strings.Join(none, ", "))
	}
	if len(s.Stages) == 0 {
		lines = append(lines, "claude-steps has no stages configured")
	}
	if s.Commits > 0 {
		lines = append(lines, plural(s.Commits, "commit")+" seen, the newest "+at(s.CommitAt))
	}
	for _, p := range s.PRs {
		how := "linked"
		if p.Opened {
			how = "opened"
		}
		lines = append(lines, how+" "+prName(p))
	}
	if len(s.Lacks) > 0 {
		lines = append(lines, strings.Join(s.Lacks, "; "))
	}
	return lines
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
