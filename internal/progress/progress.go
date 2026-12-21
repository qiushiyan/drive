// Package progress reads how far a session's work has come from the tools
// that already know: claude-steps for the stages it ran and the pull
// requests it opened, gh for a pull request's state and checks.
package progress

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qiushiyan/drive/internal/gitenv"
)

// Summary is a session's stages and pull requests as claude-steps summary
// reads them from its transcript, with its own word on what it may lack.
type Summary struct {
	Branch string
	Stages []Stage // every stage the configuration names, in its order
	PR     *PRRef  // the newest pull request the session opened or named
	PRs    []PRRef // every one it opened or named, each once, in the order first named
	// Commits is how many the reader saw the session make, the newest at
	// CommitAt. It misses a subagent's and a script's, so none seen is not
	// none made.
	Commits  int
	CommitAt time.Time
	// Lacks is what the reader says it may not have read, a phrase each: lines
	// of the transcript, facts a second count saw more of, reads of a
	// labelled skill's file that no step shows.
	Lacks []string
}

// Stage is one of a session's stages: whether it ran and what was asked
// since. Nothing in it says the stage is done, passed or owed.
type Stage struct {
	Name string
	// Step is its latest run, or with none its latest request; nil when the
	// session has neither.
	Step *Step
	// Commits is how many commits the reader saw since Step, 0 when it saw
	// none or the stage counts none: a count is at least, never exactly.
	Commits int
	// Asked are the requests made after Step, with no run under the stage
	// since. Work that loads no labelled skill leaves its request here too.
	Asked []Step
	// Failed are the attempts after Step that failed; with no Step, all.
	Failed []Step
}

// Step is one thing that happened under a stage, as claude-steps prints an
// event.
type Step struct {
	At            time.Time  `json:"at"`
	Kind          string     `json:"kind"` // skill, read, round: a run; snippet, mention: a request
	Name          string     `json:"name"` // the skill, the snippet's key, or the round
	Via           string     `json:"via"`  // a skill's: slash, typed, or tool, which the model loaded
	Failed        bool       `json:"failed"`
	CollectedAt   *time.Time `json:"collected_at"` // when a round's result came back
	CollectFailed bool       `json:"collect_failed"`
	Outcome       string     `json:"outcome"` // envoy's own word for a round
}

// Mention says a step is only a prompt that named a labelled skill: no run,
// and no request a paste made plain.
func (s Step) Mention() bool { return s.Kind == "mention" }

// SummaryRead is one session's summary, or why it could not be read.
type SummaryRead struct {
	Summary
	Err error
}

// Commit is a commit a session made, as its transcript shows it.
type Commit struct {
	At   time.Time
	Text string // its subject
	Dir  string
}

// PRRef names a pull request.
type PRRef struct {
	Repo   string
	Number int
	URL    string
	Opened bool // the session opened it, rather than only naming it
}

// PR is a pull request's state.
type PR struct {
	Number   int
	State    string // OPEN, MERGED, CLOSED
	Draft    bool
	Merge    string // GitHub's mergeStateStatus: CLEAN, DIRTY, BLOCKED, …
	Review   string // APPROVED, CHANGES_REQUESTED, …
	Passed   int
	Failed   int
	Pending  int
	MergedAt time.Time
}

// Landing is how a session's work stands against its repository's trunk,
// which is how a change merged without a pull request is known.
type Landing struct {
	Repo     string            // the repository's main checkout
	Trunk    string            // the trunk's local branch, such as main, which a session in the main checkout names
	Branches []string          // the branches judged, the newest worked on last
	Commit   string            // the id of the session's newest commit, when the repository has it
	Merged   map[string]bool   // each branch, and the commit, that could be judged: merged into the trunk or not
	Errors   map[string]string // why a branch that may exist could not be judged; one with neither has gone
}

// ErrNothingToJudge is a session that named no branch or commit.
var ErrNothingToJudge = errors.New("no branch or commit to judge")

// Source answers these questions; tests substitute their own.
type Source interface {
	// Summaries reads every session named at once, each answered by its id:
	// with a summary, or with why that one could not be read, which never
	// costs the others theirs.
	Summaries(sessionIDs []string) (map[string]SummaryRead, error)
	// Commits are the commits a session made, oldest first, each in the
	// checkout it was made in: its worktree, however it reached it. What a
	// landing is judged by, since a summary names only the newest.
	Commits(sessionID string) ([]Commit, error)
	PR(ref PRRef) (PR, error)
	// Landed judges a session's work in the repository dir is a checkout
	// of: its newest commit, and its branches, those it names then those
	// checked out where it committed and still are.
	Landed(dir string, branches []string, commits []Commit) (Landing, error)
	// Remove removes a merged branch and its worktree, from the repository
	// dir is a checkout of. gwt refuses an unmerged branch, a checkout with
	// uncommitted work, and the one a process stands in.
	Remove(dir, branch string) error
}

// Tools runs claude-steps and gh.
type Tools struct{}

// lookupLimit bounds one lookup. These only read, so one that hangs, such
// as gh on a network that went away, is killed rather than holding a status
// or a page that waits on every lookup.
var lookupLimit = 30 * time.Second

// summaryLimit bounds the read of a batch's transcripts, which are files on
// this machine: a driver's wake waits on it.
var summaryLimit = 10 * time.Second

// output runs a lookup and returns what it printed, kept when it exits
// non-zero: several say why one thing asked of them failed and answer the rest.
func output(limit time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 2 * time.Second // a child it left holding the output does not hold the read
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s: no answer within %s", name, limit)
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			return out, fmt.Errorf("%s: %s", name, strings.TrimSpace(strings.SplitN(string(ee.Stderr), "\n", 2)[0]))
		}
		return out, fmt.Errorf("%s: %w", name, err)
	}
	return out, nil
}

// lenient takes JSON as claude-steps, gh and gwt print it.
var lenient = json.JoinOptions(jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true))

// run is output for a lookup whose answer is whole or none.
func run(name string, args ...string) ([]byte, error) {
	out, err := output(lookupLimit, name, args...)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Landed implements Source through gwt, which owns every merged verdict, a
// squash or rebase merge included, and judges a commit by its full id as it
// does a branch. The commit outlives the branch, which a closeout often
// removes itself. gwt exits 1 when a target cannot be judged, such as a
// removed branch, and still judges the rest.
func (Tools) Landed(dir string, branches []string, commits []Commit) (Landing, error) {
	branches = append([]string{}, branches...)
	for _, c := range commits {
		git := exec.Command("git", "branch", "--show-current")
		git.Dir, git.Env = c.Dir, gitenv.Env()
		if out, err := git.Output(); err == nil {
			if b := strings.TrimSpace(string(out)); b != "" {
				branches = append(slices.DeleteFunc(branches, func(x string) bool { return x == b }), b)
			}
		}
	}
	targets := append([]string{}, branches...)
	commit := commitID(dir, commits)
	if commit != "" {
		targets = append(targets, commit)
	}
	if len(targets) == 0 {
		return Landing{}, ErrNothingToJudge
	}
	cmd := exec.Command("gwt", append(append([]string{"merged"}, targets...), "--json")...)
	cmd.Dir = dir
	out, runErr := cmd.Output()
	var v struct {
		Trunk struct {
			Name   string `json:"name"`   // origin/<branch> for a remote trunk, else a local branch
			Remote string `json:"remote"` // absent for a local trunk
		} `json:"trunk"`
		Branches []struct {
			Branch string `json:"branch"`
			Merged *bool  `json:"merged"`
			Error  string `json:"error"`
		} `json:"branches"`
	}
	if err := json.Unmarshal(out, &v, lenient); err != nil || v.Trunk.Name == "" {
		if runErr != nil {
			return Landing{}, fmt.Errorf("gwt merged: %w", runErr)
		}
		return Landing{}, fmt.Errorf("gwt merged --json: %v", err)
	}
	trunk := v.Trunk.Name
	if v.Trunk.Remote != "" {
		trunk = strings.TrimPrefix(trunk, v.Trunk.Remote+"/")
	}
	l := Landing{Trunk: trunk, Branches: branches, Commit: commit, Merged: map[string]bool{}, Errors: map[string]string{}}
	for _, b := range v.Branches {
		switch {
		case b.Merged != nil:
			l.Merged[b.Branch] = *b.Merged
		case b.Error != "" && !strings.HasPrefix(b.Error, "no local branch"):
			l.Errors[b.Branch] = b.Error
		}
	}
	git := exec.Command("git", "rev-parse", "--path-format=absolute", "--git-common-dir")
	git.Dir, git.Env = dir, gitenv.Env()
	if common, err := git.Output(); err == nil {
		l.Repo = strings.TrimSuffix(strings.TrimSpace(string(common)), "/.git")
	}
	return l, nil
}

// Remove implements Source through gwt, which owns when a checkout may go.
func (Tools) Remove(dir, branch string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*lookupLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gwt", "remove", branch)
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	if _, err := cmd.Output(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			msg := strings.TrimSpace(string(ee.Stderr))
			if i := strings.LastIndex(msg, "\n"); i >= 0 {
				msg = msg[i+1:]
			}
			return errors.New(strings.TrimPrefix(msg, "gwt: error: "))
		}
		return fmt.Errorf("gwt remove %s: %w", branch, err)
	}
	return nil
}

// commitID finds the id of the newest of commits in the repository dir is a
// checkout of: the commit with its subject made within minutes of when the
// transcript saw it, the nearest if several. "" when the repository has none.
func commitID(dir string, commits []Commit) string {
	if len(commits) == 0 {
		return ""
	}
	newest := commits[len(commits)-1]
	git := exec.Command("git", "log", "--all", "--format=%H%x1f%ct%x1f%s", fmt.Sprintf("--since=%d", newest.At.Add(-time.Hour).Unix()))
	git.Dir, git.Env = dir, gitenv.Env()
	out, err := git.Output()
	if err != nil {
		return ""
	}
	best, gap := "", 5*time.Minute
	for line := range strings.SplitSeq(string(out), "\n") {
		f := strings.SplitN(line, "\x1f", 3)
		if len(f) != 3 || f[2] != newest.Text {
			continue
		}
		ct, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			continue
		}
		if d := time.Unix(ct, 0).Sub(newest.At).Abs(); d <= gap {
			best, gap = f[0], d
		}
	}
	return best
}

// Summaries implements Source through one claude-steps summary, which exits 1
// when any session cannot be named and still answers the rest.
func (Tools) Summaries(ids []string) (map[string]SummaryRead, error) {
	if len(ids) == 0 {
		return nil, nil // named none, the command answers for the session it runs in
	}
	out, runErr := output(summaryLimit, "claude-steps", append([]string{"summary", "--json"}, ids...)...)
	var entries []summaryEntry
	if err := json.Unmarshal(out, &entries, lenient); err != nil {
		if runErr != nil {
			return nil, runErr
		}
		return nil, fmt.Errorf("claude-steps summary --json: %w", err)
	}
	read := map[string]SummaryRead{}
	for _, e := range entries {
		read[e.Ref] = e.read()
	}
	for _, id := range ids {
		if _, ok := read[id]; !ok {
			read[id] = SummaryRead{Err: errors.New("claude-steps summary --json has no entry for it")}
		}
	}
	return read, nil
}

// summaryEntry is one session of claude-steps summary --json.
type summaryEntry struct {
	Ref    string `json:"ref"`
	Error  string `json:"error"`
	Branch string `json:"branch"`
	Status string `json:"status"` // how much of the transcript was read: ok, partial, unreadable, missing
	Unread int    `json:"unread_lines"`
	Missed []struct {
		Fact  string `json:"fact"`
		Count int    `json:"count"`
	} `json:"missed"`
	ReadsLeftOut int `json:"reads_left_out"`
	Stages       []struct {
		Name         string `json:"name"`
		Step         *Step  `json:"step"`
		CommitsSince int    `json:"commits_since"`
		AskedAfter   []Step `json:"asked_after"`
		FailedAfter  []Step `json:"failed_after"`
	} `json:"stages"`
	PullRequests []struct {
		At         time.Time `json:"at"`
		Repo       string    `json:"repo"`
		Number     int       `json:"number"`
		URL        string    `json:"url"`
		OpenedHere bool      `json:"opened_here"`
	} `json:"pull_requests"`
	Commits *struct {
		Count  int `json:"count"`
		Latest struct {
			At time.Time `json:"at"`
		} `json:"latest"`
	} `json:"commits"`
}

func (e summaryEntry) read() SummaryRead {
	switch {
	case e.Error != "":
		return SummaryRead{Err: errors.New("claude-steps: " + e.Error)}
	case e.Status == "missing":
		return SummaryRead{Err: errors.New("claude-steps finds no transcript of it")}
	case e.Status == "unreadable":
		// Its empty stages would read as a session in which nothing ran.
		return SummaryRead{Err: errors.New("claude-steps could not read its transcript")}
	}
	s := Summary{Branch: e.Branch}
	switch e.Status {
	case "ok":
	case "partial":
		s.Lacks = append(s.Lacks, fmt.Sprintf("lines of its transcript that could not be read: %d", e.Unread))
	default: // a status a newer claude-steps has
		s.Lacks = append(s.Lacks, fmt.Sprintf("claude-steps read its transcript as %q", e.Status))
	}
	for _, m := range e.Missed {
		s.Lacks = append(s.Lacks, fmt.Sprintf("claude-steps may have missed %d × %s", m.Count, m.Fact))
	}
	if e.ReadsLeftOut > 0 {
		s.Lacks = append(s.Lacks, fmt.Sprintf("reads of a stage's skill file that no step shows: %d", e.ReadsLeftOut))
	}
	for _, st := range e.Stages {
		s.Stages = append(s.Stages, Stage{Name: st.Name, Step: st.Step, Commits: st.CommitsSince, Asked: st.AskedAfter, Failed: st.FailedAfter})
	}
	if e.Commits != nil {
		s.Commits, s.CommitAt = e.Commits.Count, e.Commits.Latest.At
	}
	var newest time.Time
	seen := map[PRRef]int{} // to its place in PRs
	for _, p := range e.PullRequests {
		if p.Number <= 0 {
			continue
		}
		ref := PRRef{Repo: p.Repo, Number: p.Number, URL: p.URL, Opened: p.OpenedHere}
		if !p.At.Before(newest) {
			newest, s.PR = p.At, &ref
		}
		key := PRRef{Repo: p.Repo, Number: p.Number}
		if i, ok := seen[key]; ok {
			s.PRs[i].Opened = s.PRs[i].Opened || p.OpenedHere
			continue
		}
		seen[key] = len(s.PRs)
		s.PRs = append(s.PRs, ref)
	}
	return SummaryRead{Summary: s}
}

// Commits implements Source through claude-steps show, which lists them all.
func (Tools) Commits(id string) ([]Commit, error) {
	out, err := run("claude-steps", "show", id, "--json")
	if err != nil {
		return nil, err
	}
	var v struct {
		Events []struct {
			At   time.Time `json:"at"`
			Kind string    `json:"kind"`
			Text string    `json:"text"`
			Dir  string    `json:"dir"`
		} `json:"events"`
	}
	if err := json.Unmarshal(out, &v, lenient); err != nil {
		return nil, fmt.Errorf("claude-steps show --json: %w", err)
	}
	var commits []Commit
	for _, e := range v.Events {
		if e.Kind == "commit" && e.Text != "" {
			commits = append(commits, Commit{At: e.At, Text: e.Text, Dir: e.Dir})
		}
	}
	sort.SliceStable(commits, func(i, j int) bool { return commits[i].At.Before(commits[j].At) })
	return commits, nil
}

// PR implements Source.
func (Tools) PR(ref PRRef) (PR, error) {
	args := []string{"pr", "view", fmt.Sprint(ref.Number), "--json",
		"number,state,isDraft,mergeStateStatus,reviewDecision,statusCheckRollup,mergedAt"}
	if ref.Repo != "" {
		args = append(args, "-R", ref.Repo)
	}
	out, err := run("gh", args...)
	if err != nil {
		return PR{}, err
	}
	var v struct {
		Number           int       `json:"number"`
		State            string    `json:"state"`
		IsDraft          bool      `json:"isDraft"`
		MergeStateStatus string    `json:"mergeStateStatus"`
		ReviewDecision   string    `json:"reviewDecision"`
		MergedAt         time.Time `json:"mergedAt"`
		Checks           []struct {
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			State      string `json:"state"`
		} `json:"statusCheckRollup"`
	}
	if err := json.Unmarshal(out, &v, lenient); err != nil {
		return PR{}, fmt.Errorf("gh pr view %d: %w", ref.Number, err)
	}
	pr := PR{Number: v.Number, State: v.State, Draft: v.IsDraft, Merge: v.MergeStateStatus, Review: v.ReviewDecision, MergedAt: v.MergedAt}
	for _, c := range v.Checks {
		verdict := strings.ToUpper(c.Conclusion)
		if verdict == "" {
			verdict = strings.ToUpper(c.State) // status contexts carry a state, not a conclusion
		}
		switch {
		case c.Status != "" && c.Status != "COMPLETED", verdict == "PENDING", verdict == "EXPECTED":
			pr.Pending++
		case verdict == "SUCCESS", verdict == "NEUTRAL", verdict == "SKIPPED":
			pr.Passed++
		default:
			pr.Failed++
		}
	}
	return pr, nil
}
