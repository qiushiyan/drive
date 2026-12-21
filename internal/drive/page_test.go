package drive_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/config"
	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/progress"
	"github.com/qiushiyan/drive/internal/testkit"
)

// pageProgress is what claude-steps and gh answer for the page: each
// session's summary by its id, each pull request's state by its number.
// While hold is set, a read of summaries waits on it, as a lookup that hangs
// does, saying on waiting that it does.
type pageProgress struct {
	steps   map[string]progress.Summary
	prs     map[int]progress.PR
	prReads atomic.Int32
	reads   atomic.Int32 // calls for summaries
	named   [][]string   // the sessions each call named, open and closed

	mu      sync.Mutex
	hold    chan struct{}
	waiting chan struct{}
}

func (p *pageProgress) Summaries(ids []string) (map[string]progress.SummaryRead, error) {
	p.reads.Add(1)
	p.mu.Lock()
	p.named = append(p.named, ids)
	hold, waiting := p.hold, p.waiting
	p.mu.Unlock()
	if hold != nil {
		select {
		case waiting <- struct{}{}:
		default:
		}
		<-hold
	}
	return summariesOf(p.steps, ids), nil
}

func (p *pageProgress) Commits(string) ([]progress.Commit, error) { return nil, nil }

// summariesOf answers as claude-steps does: each session named that it
// knows, and why it cannot name the others.
func summariesOf(known map[string]progress.Summary, ids []string) map[string]progress.SummaryRead {
	read := map[string]progress.SummaryRead{}
	for _, id := range ids {
		if s, ok := known[id]; ok {
			read[id] = progress.SummaryRead{Summary: s}
		} else {
			read[id] = progress.SummaryRead{Err: errors.New("claude-steps: no such session")}
		}
	}
	return read
}

// ran is a stage whose skill ran at.
func ran(name string, at time.Time) progress.Stage {
	return progress.Stage{Name: name, Step: &progress.Step{Kind: "skill", Name: name, At: at}}
}

func stages(s ...progress.Stage) []progress.Stage { return s }

func (p *pageProgress) PR(ref progress.PRRef) (progress.PR, error) {
	p.prReads.Add(1)
	if pr, ok := p.prs[ref.Number]; ok {
		return pr, nil
	}
	return progress.PR{}, errors.New("gh: no such pull request")
}

func (p *pageProgress) Landed(string, []string, []progress.Commit) (progress.Landing, error) {
	return progress.Landing{}, errors.New("gwt: not here")
}

func (p *pageProgress) Remove(string, string) error { return errors.New("gwt: not here") }

// holdSteps makes reads of steps wait until the returned release.
func (p *pageProgress) holdSteps() (release func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hold, p.waiting = make(chan struct{}), make(chan struct{}, 1)
	hold := p.hold
	return func() {
		p.mu.Lock()
		p.hold = nil
		p.mu.Unlock()
		close(hold)
	}
}

// pageBatch is a batch with a session in each place one can stand: W
// working, E whose turn ended with a wake nobody acted on and whose steps
// cannot be read, L whose login was rejected, P parked, Q on a permission
// prompt, and C and then D closed. W and P, both open, and C name #1, which
// merged; C opened #2, whose checks fail. P has an ask, and the batch has
// one of its own.
func pageBatch(t *testing.T) (*rig, *pageProgress) {
	t.Helper()
	r := newRig(t, "none")
	prog := &pageProgress{steps: map[string]progress.Summary{}, prs: map[int]progress.PR{
		1: {Number: 1, State: "MERGED", MergedAt: r.w.Clock.Now().Add(time.Minute)},
		2: {Number: 2, State: "OPEN", Failed: 1, Passed: 3},
	}}
	r.d.Progress = prog
	join := func(label string) *testkit.Claude {
		c := r.w.Add(label)
		done(c, "x", "y")
		if _, err := r.d.Send(r.joins(c, label), drive.Step{Line: "onboard"}, drive.SendOptions{}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	w, p, q, c := join("W"), join("P"), join("Q"), join("C")
	join("E")
	l, dd := join("L"), join("D")
	ref := func(n int, opened bool) progress.PRRef {
		return progress.PRRef{Repo: "acme/app", Number: n, URL: fmt.Sprintf("https://github.com/acme/app/pull/%d", n), Opened: opened}
	}
	one, two := ref(1, true), ref(2, true)
	now := r.w.Clock.Now()
	prog.steps[w.SID] = progress.Summary{Stages: stages(ran("build", now)), Branch: "build/importer", PR: &one, PRs: []progress.PRRef{one}}
	prog.steps[p.SID] = progress.Summary{Stages: stages(ran("review", now)), PR: &one, PRs: []progress.PRRef{one}}
	prog.steps[q.SID] = progress.Summary{Stages: stages(ran("build", now))}
	prog.steps[l.SID] = progress.Summary{Stages: stages(ran("onboard", now))}
	prog.steps[c.SID] = progress.Summary{Stages: stages(ran("build", now), ran("docs", now)), Branch: "retire/fields", PR: &two, PRs: []progress.PRRef{ref(1, false), two}}
	prog.steps[dd.SID] = progress.Summary{Stages: stages(ran("docs", now))}

	w.Edit(func(c *testkit.Claude) { c.Reply = func(*testkit.Claude, string) {} }) // its build runs on
	if _, err := r.d.Send(r.view("W"), drive.Step{Line: "build it"}, drive.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	r.w.Clock.Sleep(time.Minute)
	_ = r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindWatch, Session: "E"})
	_ = r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindWake, Session: "E", HTTP: 200, View: r.view("E")})
	if err := r.d.Park(r.view("P"), "waits on the S3 baseline", r.later()); err != nil {
		t.Fatal(err)
	}
	q.Ask("pnpm install")
	l.Fail("authentication_failed", "Login expired · Please run /login")
	l.Set("blocked", "auth", "Login expired · Please run /login")
	if err := r.d.Close(r.view("C")); err != nil {
		t.Fatal(err)
	}
	r.w.Clock.Sleep(time.Minute)
	if err := r.d.Close(r.view("D")); err != nil {
		t.Fatal(err)
	}
	for label, goal := range map[string]string{"W": "Build the importer.", "P": "Keep instruction pages whole.", "C": "Retire the old run-plan fields."} {
		if err := r.d.Goal(label, goal); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.d.Ask("P", "Merge before the baseline?", "wait for it", "P stays parked", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Ask("", "Release tonight?", "", "nothing releases", ""); err != nil {
		t.Fatal(err)
	}
	return r, prog
}

func labels(ov *drive.Overview) map[string][]string {
	out := map[string][]string{}
	for _, g := range ov.Groups {
		for _, c := range g.Cards {
			out[g.Title] = append(out[g.Title], c.Member.Label)
		}
	}
	return out
}

func card(ov *drive.Overview, label string) *drive.Card {
	for _, g := range ov.Groups {
		for i := range g.Cards {
			if g.Cards[i].Member.Label == label {
				return &g.Cards[i]
			}
		}
	}
	return nil
}

// clockOf is when the batch recorded the newest event of kind for session,
// as the page prints a time from today.
func clockOf(t *testing.T, r *rig, kind, session string) string {
	t.Helper()
	at := time.Time{}
	for _, e := range r.events(kind) {
		if e.Session == session {
			at = e.At
		}
	}
	if at.IsZero() {
		t.Fatalf("no %s for %s", kind, session)
	}
	return "at " + at.In(r.b.Zone()).Format("15:04")
}

// The owner reads each session where it stands, by what was read rather
// than by any claim that its work is done: a closed session is closed, a
// park says when and why beside what has happened since, a question waiting
// on the owner says what it asks and what happens unanswered, and every
// pull request a session opened or named shows, each read once however
// many sessions, open or closed, name it.
func TestTheOverviewGroupsSessionsByWhereTheyStand(t *testing.T) {
	r, prog := pageBatch(t)
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	got := labels(ov)
	want := map[string][]string{drive.GroupWorking: {"W"}, drive.GroupNext: {"E", "L"}, drive.GroupParked: {"P"},
		drive.GroupPrompt: {"Q"}, drive.GroupClosed: {"D", "C"}}
	if len(got) != len(want) {
		t.Fatalf("groups: %v", got)
	}
	for title, ls := range want {
		if strings.Join(got[title], ",") != strings.Join(ls, ",") {
			t.Fatalf("%s holds %v in that order, got %v (all: %v)", title, ls, got[title], got)
		}
	}
	if len(ov.Asks) != 2 || card(ov, "P").Asks[0] != "A1" {
		t.Fatalf("both open asks show, and P's names it: %+v %+v", ov.Asks, card(ov, "P").Asks)
	}
	c := card(ov, "C")
	if len(c.PRs) != 2 || c.PRs[0].Opened || c.PRs[0].PR == nil || c.PRs[0].PR.State != "MERGED" || c.PRs[1].PR == nil || c.PRs[1].PR.Failed != 1 {
		t.Fatalf("a closed session's pull requests, the one it named and the one it opened, as read: %+v", c.PRs)
	}
	if n := prog.prReads.Load(); n != 2 {
		t.Fatalf("each pull request is read once, #1 though three sessions name it: %d reads", n)
	}

	page := string(ov.HTML(r.w.Clock.Now()))
	for _, want := range []string{
		"Build the importer.", "No goal recorded.",
		`<span class="why">waits on the S3 baseline</span>`, "Parked by the driver " + clockOf(t, r, batch.KindPark, "P") + ", to be looked at again ",
		`Closed</span><span class="for">` + clockOf(t, r, batch.KindClose, "C"), `Closed</span><span class="for">` + clockOf(t, r, batch.KindClose, "D"),
		// A question links to its session's card, and the card back to the question.
		`<article class="ask" id="b1/ask-A1" data-batch="b1" tabindex="-1">`, `<span class="ask-id">A1</span><a href="#b1/P">P</a>`, `<details class="strip st-park" id="b1/P">`,
		`<a class="chip owed" href="#b1/ask-A1">Waits on you: A1</a>`, `<span class="ask-id">A2</span><span>the whole batch</span>`,
		// A session's label is its link, to copy from the phone.
		`<summary><span class="sum"><span class="l1"><a class="name" href="#b1/W" title="Link to this session">W</a>`,
		// What keeps a session from being heard or read shows without opening it.
		`<span class="chip alert">woken ` + strings.TrimPrefix(clockOf(t, r, batch.KindWake, "E"), "at ") + `, nothing done since</span>`,
		`<span class="chip alert">stages and pull requests not read</span>`,
		// A link that names nothing live says so, once the script finds it does.
		`<p class="banner" data-missing hidden>The link you followed names nothing live`,
		"Merge before the baseline?", "<dt>Recommended</dt><dd>wait for it</dd>", "<dt>If nobody answers</dt><dd>P stays parked</dd>", "<dd>nothing releases</dd>",
		"Pull requests it opened:", "Pull requests it named:", "1 check failing",
		// A pull request names its repository, since a batch's sessions may work in several.
		`<a class="chip pr pr-failing" href="https://github.com/acme/app/pull/2">app#2 <span class="pr-st">open, 1 check failing</span></a>`,
		"The driver was woken at", "Waiting on a permission prompt", "Its login was rejected",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page says %q", want)
		}
	}
	if n := strings.Count(page, "Not read: its stages and pull requests"); n != 1 {
		t.Errorf("only E's steps could not be read, and the page says so once: %d", n)
	}
	if strings.Contains(page, "Done") {
		t.Error("the page claims no session's work is done")
	}
	for label, branch := range map[string]string{"W": "build/importer", "C": "retire/fields"} {
		strip := page[strings.Index(page, `id="b1/`+label+`"`):]
		if strip = strip[:strings.Index(strip, "</details>")]; !strings.Contains(strip, "<dt>Branch</dt><dd>"+branch+"</dd>") {
			t.Errorf("%s, open or closed, names its branch %s", label, branch)
		}
	}
	if strip := page[strings.Index(page, `id="b1/C"`):]; !strings.Contains(strip[:strings.Index(strip, "</details>")], `<li class="on newest"><b></b><span>docs</span>`) {
		t.Error("a closed session keeps its stages, read from its transcript")
	}
	if strings.Contains(page, "wake is armed") {
		t.Error("a batch whose driver waits itself has no wakes to speak of")
	}
}

// In a batch that wakes its driver, the page says whether the driver will
// hear of a session: a watch that ended leaves none armed, and one still
// running long after its turn ended is armed but stuck, not absent.
func TestTheWakeLineSaysWhatTheWakeIs(t *testing.T) {
	r := newRig(t, "webhook")
	r.d.Cfg.Webhook = config.Webhook{URL: "http://127.0.0.1:1/none"}
	for _, label := range []string{"K", "N"} {
		c := r.w.Add(label)
		done(c, "onboard", "analysis")
		if _, err := r.d.Send(r.joins(c, label), drive.Step{Line: "review"}, drive.SendOptions{}); err != nil {
			t.Fatal(err)
		}
		if label == "K" {
			c.Ask("pnpm install")
		}
	}
	_ = r.watches.Stop("drive-b1-" + keyOfBlock(r, "N")) // N's watch ended without a wake
	r.w.Clock.Sleep(time.Hour)                           // K's watch never posted
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	page := string(ov.HTML(r.w.Clock.Now()))
	if !strings.Contains(page, "Its wake is armed but has not come") || !strings.Contains(page, "No wake is armed for it") {
		t.Fatalf("K's stuck wake is armed, N has none:\n%s", page)
	}
	if strings.Count(page, "No wake is armed for it") != 1 {
		t.Fatal("only N has no wake armed")
	}
	for label, chip := range map[string]string{"K": "its wake has not come", "N": "no wake armed"} {
		summary := page[strings.Index(page, `<summary><span class="sum"><span class="l1"><a class="name" href="#b1/`+label+`"`):]
		if summary = summary[:strings.Index(summary, "</summary>")]; !strings.Contains(summary, `<span class="chip alert">`+chip+`</span>`) {
			t.Errorf("%s's summary says %q without opening it", label, chip)
		}
	}
}

// keyOfBlock is the part of a session's watch name its block gives.
func keyOfBlock(r *rig, label string) string {
	evs, _ := r.b.Events()
	m := batch.Find(batch.Members(evs), label)
	return m.Block[len(m.Block)-6:]
}

// With Rex down, the page still shows what the record holds: goals, asks,
// parks and the sessions closed, and says the sessions could not be read.
func TestTheOverviewKeepsTheRecordWhenRexIsDown(t *testing.T) {
	r, _ := pageBatch(t)
	r.w.BlocksFail = 1
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ov.Live, "could not be read") {
		t.Fatalf("the page says what could not be read: %q", ov.Live)
	}
	got := labels(ov)
	if strings.Join(got[drive.GroupUnread], ",") != "W,Q,E,L" || strings.Join(got[drive.GroupParked], ",") != "P" || strings.Join(got[drive.GroupClosed], ",") != "D,C" {
		t.Fatalf("the record's places stand without Rex: %v", got)
	}
	if card(ov, "W").Member.Goal != "Build the importer." || len(ov.Asks) != 2 || len(card(ov, "C").PRs) != 2 {
		t.Fatal("goals, asks and a closed session's pull requests still show")
	}
	if page := string(ov.HTML(r.w.Clock.Now())); !strings.Contains(page, "Not read live: the sessions could not be read") {
		t.Fatal("the page leads with what it could not read")
	}
}

func get(t *testing.T, url string) (int, http.Header, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Error(err)
		return 0, nil, ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(body)
}

// The page reads on request and reuses a read for its window rather than
// costing a lookup per session per reload. It only reads.
func TestThePageReadsOnRequest(t *testing.T) {
	r, prog := pageBatch(t)
	srv := httptest.NewServer(drive.NewPage(r.d))
	defer srv.Close()

	code, h, body := get(t, srv.URL+"/?live")
	if code != 200 || h.Get("Cache-Control") != "no-store" || !strings.Contains(body, "<h1>b1</h1>") || !strings.Contains(body, "Build the importer.") {
		t.Fatalf("the page: %d %v\n%s", code, h, body)
	}
	reads := prog.reads.Load()
	get(t, srv.URL+"/?live")
	if _, _, body := get(t, srv.URL); prog.reads.Load() != reads || strings.Contains(body, "<main data-reading>") {
		t.Fatal("a reload within the window reuses the read")
	}
	r.w.Clock.Sleep(11 * time.Second)
	get(t, srv.URL+"/?live")
	if prog.reads.Load() == reads {
		t.Fatal("a reload past the window reads again")
	}

	resp, err := http.Post(srv.URL, "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("the page changes nothing: %d", resp.StatusCode)
	}
	if code, _, _ := get(t, srv.URL+"/x"); code != http.StatusNotFound {
		t.Fatalf("the page is one page: %d", code)
	}
}

// The page opens before its sessions are read, on what the record proves:
// the questions, the goals, a park and why. What waits on the read says so,
// never as unread, as none or as an earlier read left it, since the owner
// would act on where a session stood.
func TestThePageOpensBeforeItsSessionsAreRead(t *testing.T) {
	r, prog := pageBatch(t)
	srv := httptest.NewServer(drive.NewPage(r.d))
	defer srv.Close()
	live := []string{"Login expired", "Working", "acme/app", "of 4 armed"} // what only a read knows
	pending := func(when string) {
		t.Helper()
		release := prog.holdSteps()
		_, _, body := get(t, srv.URL)
		<-prog.waiting // the visit started the read it did not wait for
		for _, want := range []string{"<main data-reading>", "Merge before the baseline?", "Build the importer.", "waits on the S3 baseline", "Reading where each stands", "reading its pull requests…", "<dt>Pull requests</dt><dd>Reading…"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s, the page opens without %q", when, want)
			}
		}
		for _, no := range append([]string{"Not read", "not read live"}, live...) {
			if strings.Contains(body, no) {
				t.Errorf("%s, the page opens saying %q", when, no)
			}
		}
		release()
	}
	pending("before any read")
	_, _, body := get(t, srv.URL+"/?live")
	for _, want := range []string{"Working", "acme/app"} {
		if !strings.Contains(body, want) {
			t.Errorf("once read, the page lacks %q", want)
		}
	}
	if strings.Contains(body, "<main data-reading>") || strings.Contains(body, "eading…") || strings.Contains(body, "pull requests…") || strings.Contains(body, "Reading where") {
		t.Error("once read, the page still says it is reading")
	}
	r.w.Clock.Sleep(time.Minute)
	pending("with an old read at hand")
	get(t, srv.URL+"/?live") // the read it started ends with the test
}

// The script puts each part of the settled page where the part that waited
// stood, by its name, so the two pages name the same parts, each once.
func TestEveryPartThatWaitsHasOneToTakeItsPlace(t *testing.T) {
	r, prog := pageBatch(t)
	if _, _, err := r.d.Store.New(batch.Meta{Name: "b2", Started: r.w.Clock.Now(), Driver: "other"}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(drive.NewPage(r.d))
	defer srv.Close()
	parts := func(url string) []string {
		var out []string
		_, _, body := get(t, url)
		for _, m := range regexp.MustCompile(`data-live="([^"]*)"`).FindAllStringSubmatch(body, -1) {
			out = append(out, m[1])
		}
		return out
	}
	release := prog.holdSteps()
	opened := parts(srv.URL)
	release()
	drawn := parts(srv.URL + "/?live")
	want := []string{"read", "tab all", "tab b1", "tab b2", "all", "b1 head", "b1 now", "b1 record", "b2 head", "b2 now", "b2 record"}
	slices.Sort(want)
	for name, got := range map[string][]string{"opened": opened, "settled": drawn} {
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("the page as %s names %q, want %q", name, got, want)
		}
	}
}

// All says no session waits on a driver only once every batch was read.
func TestAllClaimsNoneWaitingOnlyOnceRead(t *testing.T) {
	at := time.Now()
	page := func(first drive.Overview) string {
		first.Batch, first.Zone, first.At = &batch.Meta{Name: "b1"}, time.UTC, at
		return string(drive.PageHTML([]*drive.Overview{&first, {Batch: &batch.Meta{Name: "b2"}, Zone: time.UTC, At: at}}, at))
	}
	const none = "No session waits on its driver."
	if !strings.Contains(page(drive.Overview{}), none) {
		t.Error("with both batches read, All says none waits")
	}
	if body := page(drive.Overview{Live: "Rex is down"}); strings.Contains(body, none) || !strings.Contains(body, "None found, with 1 batch not read live.") {
		t.Error("with a batch not read, All says none waits")
	}
	if body := page(drive.Overview{Live: "still being read", Reading: true}); strings.Contains(body, none) || !strings.Contains(body, "Reading where each session stands…") {
		t.Error("with a batch still being read, All says none waits")
	}
}

// A read slower than the window is still fresh when it ends: the window
// counts from when it ended, so the next visit shows it instead of reading
// again.
func TestASlowReadIsReusedOnceItEnds(t *testing.T) {
	r, prog := pageBatch(t)
	p := drive.NewPage(r.d)
	p.Deadline = 5 * time.Second
	srv := httptest.NewServer(p)
	defer srv.Close()
	release := prog.holdSteps()
	got := make(chan string)
	go func() {
		_, _, body := get(t, srv.URL+"/?live")
		got <- body
	}()
	<-prog.waiting
	r.w.Clock.Sleep(40 * time.Second) // the read outlasts the window
	release()
	if body := <-got; strings.Contains(body, "<main data-reading>") {
		t.Fatalf("the read that ended answers its request:\n%s", body)
	}
	reads := prog.reads.Load()
	if _, _, body := get(t, srv.URL); strings.Contains(body, "<main data-reading>") || prog.reads.Load() != reads {
		t.Fatalf("the next visit reuses it: %d reads, then %d", reads, prog.reads.Load())
	}
}

// A settled visit to a read that outlasts its deadline is answered from the
// record, still saying it is being read, with no second read started beside
// it; one that runs past the point of giving up on it is left to finish, and
// the next visit starts another.
func TestAnOverdueReadIsAnsweredFromTheRecord(t *testing.T) {
	r, prog := pageBatch(t)
	p := drive.NewPage(r.d)
	p.Deadline = 200 * time.Millisecond
	srv := httptest.NewServer(p)
	defer srv.Close()
	release := prog.holdSteps()
	defer release()

	_, _, body := get(t, srv.URL+"/?live")
	if !strings.Contains(body, "<main data-reading>") || !strings.Contains(body, "Build the importer.") || !strings.Contains(body, "waits on the S3 baseline") {
		t.Fatalf("a read past its deadline is answered from the record:\n%s", body)
	}
	reads := prog.reads.Load()
	if _, _, body = get(t, srv.URL+"/?live"); !strings.Contains(body, "<main data-reading>") || prog.reads.Load() != reads {
		t.Fatal("one read at a time: the second visit started none")
	}
	p.GiveUpAfter = 0
	get(t, srv.URL+"/?live")
	if prog.reads.Load() == reads {
		t.Fatal("a read held past the point of giving up on it is replaced by a new one")
	}
}

// Each batch has its own read: a batch started while the last one's read
// is still fresh shows at once, not the old batch's page.
func TestABatchStartedMeanwhileShowsAtOnce(t *testing.T) {
	r, _ := pageBatch(t)
	srv := httptest.NewServer(drive.NewPage(r.d))
	defer srv.Close()
	if _, _, body := get(t, srv.URL+"/?live"); !strings.Contains(body, "<h1>b1</h1>") {
		t.Fatalf("b1's page:\n%s", body)
	}
	if _, _, err := r.d.Store.New(batch.Meta{Name: "b2", Started: r.w.Clock.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, _, body := get(t, srv.URL); !strings.Contains(body, "<h1>b2</h1>") || !strings.Contains(body, "No session has joined the batch yet.") {
		t.Fatalf("b2's page at once, though b1's read is fresh:\n%s", body)
	}
	get(t, srv.URL+"/?live") // the read that visit started ends with the test
}

// drive status shows each open session's newest pull request as read, and
// drive metrics counts a session whose pull request could not be read as
// unread rather than unmerged: both now read through the page's one reader.
func TestStatusAndMetricsReadPullRequestsThroughOneReader(t *testing.T) {
	r, prog := pageBatch(t)
	st, err := r.d.Status(true)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range st.Rows {
		if row.Label == "W" && (row.PR == nil || row.PR.State != "MERGED") {
			t.Fatalf("W's newest pull request, #1, as read: %+v %q", row.PR, row.PRErr)
		}
	}
	if n := prog.prReads.Load(); n != 1 {
		t.Fatalf("#1, the newest of two open sessions, is read once: %d", n)
	}
	unreadable := progress.PRRef{Repo: "acme/app", Number: 3}
	d := prog.steps[sidOf(r, "D")]
	d.PRs = []progress.PRRef{unreadable}
	prog.steps[sidOf(r, "D")] = d
	m, err := r.d.Metrics()
	if err != nil {
		t.Fatal(err)
	}
	if m.Unread != 2 || len(m.Merged) != 1 || strings.Join(m.Merged[0].Sessions, ",") != "W,P,C" {
		t.Fatalf("E's steps and D's pull request could not be read; #1 merged, named by W, P and C: unread %d, %+v", m.Unread, m.Merged)
	}
}

func sidOf(r *rig, label string) string {
	evs, _ := r.b.Events()
	return batch.Find(batch.Members(evs), label).SID
}

// The owner reads every driver's batch on one page: each under its own
// heading, every batch's questions first, each anchored by its batch, since
// every batch numbers its asks from A1 and its labels are its own. A batch
// whose record cannot be read says so beside the others, and --driver
// shows one driver's alone.
func TestThePageShowsEveryDriversBatch(t *testing.T) {
	r, _ := pageBatch(t)
	it := newDriverBatch(t, r, "itell-2026-10-28", "itell")
	adopted(t, r, "P")
	if _, err := r.d.Ask("P", "Take the payment milestone first?", "yes", "it waits", ""); err != nil {
		t.Fatal(err)
	}
	r.d.DriverName = ""
	srv := httptest.NewServer(drive.NewPage(r.d))
	defer srv.Close()
	_, _, body := get(t, srv.URL+"/?live")
	for _, want := range []string{
		// Each batch is a tab under its own name, beside All.
		`<a class="tab" href="#all" data-tab="all" data-live="tab all">`, `<a class="tab" href="#b1" data-tab="b1" data-live="tab b1"><span class="tab-name">b1</span>`,
		`<a class="tab" href="#itell-2026-10-28" data-tab="itell-2026-10-28" data-live="tab itell-2026-10-28"><span class="tab-name">itell-2026-10-28</span>`,
		`<section class="batch" id="itell-2026-10-28" data-batch="itell-2026-10-28" data-view>`, "<h1>itell-2026-10-28</h1>", "Driven by itell, which waits itself", "<li>Your decisions: <b>0 answered</b>, 2 waiting on you</li>",
		`id="b1/ask-A1"`, `id="itell-2026-10-28/ask-A1"`,
		`<span class="ask-id">A1</span><span class="bt">itell-2026-10-28</span><a href="#itell-2026-10-28/P">P</a>`,
		`id="b1/P"`, `id="itell-2026-10-28/P"`, "Take the payment milestone first?", "Build the importer.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page says %q", want)
		}
	}
	if strings.Index(body, "Take the payment milestone first?") > strings.Index(body, `<section class="batch"`) {
		t.Error("every batch's questions come before any batch's sessions")
	}

	r.w.Clock.Sleep(31 * time.Second)
	log := filepath.Join(it.Dir, "events.jsonl")
	if err := os.Chmod(log, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(log, 0o644)
	code, _, body := get(t, srv.URL+"/?live")
	if code != 200 || !strings.Contains(body, "Not read live: its record could not be read") ||
		!strings.Contains(body, `<span class="tab-name">itell-2026-10-28</span><span class="count" title="questions waiting on you">1</span><span class="warn" title="not read live">!</span>`) ||
		!strings.Contains(body, "What follows is its last read, from ") ||
		!strings.Contains(body, "Build the importer.") {
		t.Fatalf("an unreadable batch keeps none of the others off the page: %d\n%s", code, body)
	}
	// Its questions stay as last read, since an empty list would say
	// nothing waits, and asking whether they changed fails for no batch.
	if !strings.Contains(body, "Take the payment milestone first?") || !strings.Contains(body, "Not read now") {
		t.Fatalf("the unreadable batch's questions as last read:\n%s", body)
	}
	if code, _, key := get(t, srv.URL+"/decisions"); code != 200 || key != keyOf(t, body) {
		t.Fatalf("one unreadable record keeps no page from checking: %d %q", code, key)
	}
	os.Chmod(log, 0o644)

	r.d.DriverName = "itell"
	one := httptest.NewServer(drive.NewPage(r.d))
	defer one.Close()
	if _, _, body := get(t, one.URL); !strings.Contains(body, "<h1>itell-2026-10-28</h1>") || strings.Contains(body, "Build the importer.") || strings.Contains(body, `data-tab=`) {
		t.Fatalf("--driver shows that driver's batch alone:\n%s", body)
	}
}

// Each batch is called by its own name, which its links and its driver's
// commands use, with who drives it and its Rex session beside it. A Rex
// session an older drive recorded by its id names nothing.
func TestEachBatchIsCalledByItsOwnName(t *testing.T) {
	now := time.Date(2026, 10, 29, 13, 17, 0, 0, time.UTC)
	ov := func(m batch.Meta) *drive.Overview {
		m.Started = now.Add(-time.Hour)
		return &drive.Overview{Batch: &m, Zone: time.UTC, At: now, Wakes: m.Wake == "webhook"}
	}
	page := string(drive.PageHTML([]*drive.Overview{
		ov(batch.Meta{Name: "2026-10-28", Driver: "session-driver", RexSession: "planlab", Wake: "webhook"}),
		ov(batch.Meta{Name: "spike-2", Driver: "spike", RexSession: "spike"}),
		ov(batch.Meta{Name: "verify", Driver: "attest", RexSession: "session:01a17cd1"}),
		ov(batch.Meta{Name: "dogfood-verify", RexSession: "session:01a17cd1"}),
	}, now))
	for _, want := range []string{
		`<span class="tab-name">2026-10-28</span><span class="tab-sub">session-driver · planlab</span>`,
		`<span class="tab-name">spike-2</span><span class="tab-sub">spike</span>`,
		`<span class="tab-name">verify</span><span class="tab-sub">attest</span>`,
		`<span class="tab-name">dogfood-verify</span><span class="tab-sub"></span>`,
		`<h3>2026-10-28</h3><p class="sub">session-driver · planlab · started 12:17</p>`, `<h3>dogfood-verify</h3><p class="sub">started 12:17</p>`,
		"Rex session <b>planlab</b>", "Driven by session-driver, woken by webhook",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page says %q", want)
		}
	}
	if strings.Contains(page, "session:01") {
		t.Error("a Rex session recorded by its id is never shown as a name")
	}
}

// What the record holds sits beside what was read: a park keeps the words
// it was written in, with what came after it; an answered question keeps
// its link, now on the decision, and says who settled it; a session's
// history holds its asks, their answers and the driver's notes verbatim,
// and each stage the configuration names shows when the session last
// stepped under it.
func TestTheRecordShowsWhatHappenedSinceThePark(t *testing.T) {
	r, prog := pageBatch(t)
	r.w.Clock.Sleep(time.Minute)
	if _, err := r.d.Answer("A1", "the baseline landed meanwhile", "moot", false); err != nil {
		t.Fatal(err)
	}
	answered := "at " + r.w.Clock.Now().In(r.b.Zone()).Format("15:04")
	r.w.Clock.Sleep(time.Minute)
	if _, err := r.d.Answer("A2", `"yes, tonight" (14:02)`, "recommended", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Note("P", "N1: baseline landed; P waits for its next step"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Note("", "plan: W builds, P reviews"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Grant(`"merge when green" (14:00)`, "merge app#2 once its checks pass"); err != nil {
		t.Fatal(err)
	}
	evs, _ := r.b.Events()
	w := batch.Find(batch.Members(evs), "W")
	now := r.w.Clock.Now()
	prog.steps[w.SID] = progress.Summary{Stages: stages(ran("onboard", now.Add(-time.Hour)), progress.Stage{Name: "spec"}, ran("build", now))}
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	page := string(ov.HTML(r.w.Clock.Now()))
	for _, want := range []string{
		`<span class="why">waits on the S3 baseline</span>`,
		`<span class="since">Since the park: A1 was recorded moot ` + answered + `.</span>`,
		`<details class="line st-done" id="b1/ask-A1">`, `<span class="took">Recorded moot</span>`, `<p class="said">the baseline landed meanwhile</p>`,
		`<details class="line st-work" id="b1/ask-A2">`, `<span class="took">As recommended</span>`, `<p class="said">&#34;yes, tonight&#34; (14:02)</p>`,
		`<span class="kind">A1 was recorded moot</span> the baseline landed meanwhile`,
		`<span class="kind">Note N1</span><span class="note">N1: baseline landed; P waits for its next step</span>`,
		"Notes for the whole batch", "plan: W builds, P reviews",
		`<p class="empty" data-none>Nothing waits on you.</p>`,
		`<li class="on"><b></b><span>onboard</span><em>1h00m</em></li>`, `<li class=""><b></b><span>spec</span><em>·</em></li>`,
		`<li class="on newest"><b></b><span>build</span>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page says %q", want)
		}
	}
	if !strings.Contains(page, "Authority you handed over") || !strings.Contains(page, `<p>merge app#2 once its checks pass</p><p class="said">&#34;merge when green&#34; (14:00)</p>`) {
		t.Error("the grant shows, in the owner's words")
	}
	if a2, a1 := strings.Index(page, `id="b1/ask-A2"`), strings.Index(page, `id="b1/ask-A1"`); a2 < 0 || a2 > a1 {
		t.Error("decisions come newest answered first: A2 was answered after A1")
	}
	if n := strings.Count(page, `id="b1/ask-A1"`); n != 1 {
		t.Errorf("an answered question is on the page once, under its own link: %d", n)
	}
	if strings.Contains(page, "you took the recommendation on A1") || strings.Contains(page, "you amended A1") {
		t.Error("a question that stopped mattering is no answer of the owner's")
	}
	if !strings.Contains(page[strings.Index(page, `id="b1/C"`):], "What the record holds") {
		t.Error("a closed session keeps its history")
	}
}

// A session's history shows its newest entries and folds the rest away,
// still on the page.
func TestASessionsHistoryFoldsPastTheNewest(t *testing.T) {
	r, _ := pageBatch(t)
	for i := 1; i <= 14; i++ {
		if _, err := r.d.Note("W", fmt.Sprintf("step %02d", i)); err != nil {
			t.Fatal(err)
		}
	}
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	page := string(ov.HTML(r.w.Clock.Now()))
	strip := page[strings.Index(page, `id="b1/W"`):]
	strip = strip[:strings.Index(strip, "</details>\n</div>")]
	fold := strings.Index(strip, `<details class="earlier"><summary>6 earlier</summary>`)
	if fold < 0 {
		t.Fatalf("W's 18 entries show 12 and fold 6:\n%s", strip)
	}
	if newest, oldest := strings.Index(strip, "step 14"), strings.Index(strip, "step 01"); newest < 0 || newest > fold || oldest < fold {
		t.Fatalf("the newest show and the oldest fold: %d %d %d", newest, fold, oldest)
	}
}

// What was not read says so rather than reading as none: a batch answered
// from its record alone has no count of wakes or pull requests to give.
func TestWhatWasNotReadIsNotNone(t *testing.T) {
	r := newRig(t, "webhook")
	r.d.Cfg.Webhook = config.Webhook{URL: "http://127.0.0.1:1/none"}
	c := r.w.Add("K")
	done(c, "onboard", "analysis")
	if _, err := r.d.Send(r.joins(c, "K"), drive.Step{Line: "review"}, drive.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	ov, err := r.d.Overview(false)
	if err != nil {
		t.Fatal(err)
	}
	page := string(ov.HTML(r.w.Clock.Now()))
	for _, want := range []string{"<dt>Wakes</dt><dd>Not read", "<dt>Pull requests</dt><dd>Not read", "Not read live: only the batch&#39;s record was read"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page says %q", want)
		}
	}
	if ov, err = r.d.Overview(true); err != nil {
		t.Fatal(err)
	}
	if page := string(ov.HTML(r.w.Clock.Now())); !strings.Contains(page, "<dt>Wakes</dt><dd>1 of 1 armed") || !strings.Contains(page, "<dt>Pull requests</dt><dd>None yet") {
		t.Errorf("read live, it counts them:\n%s", page)
	}
}

// The driver's last action is a step, an open, a park or a close; a watch's
// own events, such as one that ended without a wake, never count, so a
// driver that has gone reads as gone.
func TestTheLastDriverActionIsNeverAWatchs(t *testing.T) {
	r, _ := pageBatch(t)
	closed := clockOf(t, r, batch.KindClose, "D")
	r.w.Clock.Sleep(5 * time.Minute)
	r.d.WatchFailed("E", errors.New("no webhook configured"))
	now := r.w.Clock.Now()
	_ = r.b.Append(batch.Event{At: now, Kind: batch.KindPosting, Session: "E"})
	_ = r.b.Append(batch.Event{At: now, Kind: batch.KindWake, Session: "E", HTTP: 200, Outcome: "done"})
	_ = r.b.Append(batch.Event{At: now, Kind: batch.KindNote, Note: `after_wake "archive" failed: exit status 1`})
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	if e := ov.Acted; e == nil || e.Kind != batch.KindClose || e.Session != "D" {
		t.Fatalf("the newest thing a driver did is D's close: %+v", e)
	}
	if page := string(ov.HTML(r.w.Clock.Now())); !strings.Contains(page, "<dt>Driver acted</dt><dd>"+strings.TrimPrefix(closed, "at ")+", <small>5m ago, D closed</small>") {
		t.Errorf("the page says when and what:\n%s", page[strings.Index(page, `<dl class="vitals">`):][:300])
	}

	// A step the driver sent is its action, not the wake it armed, nor one
	// the scheduled watchdog arms later because no run acted, nor an open
	// that never started its session.
	_ = r.b.Append(batch.Event{At: now, Kind: batch.KindSend, Session: "E", Mode: "typed", Text: "go on", Outcome: "arrived"})
	_ = r.b.Append(batch.Event{At: now.Add(10 * time.Second), Kind: batch.KindWatch, Session: "E"})
	_ = r.b.Append(batch.Event{At: now.Add(2 * time.Minute), Kind: batch.KindWatch, Session: "E"})
	r.w.Clock.Sleep(3 * time.Minute)
	r.w.Down = 100
	if _, err := r.d.Open("O", drive.Step{}, drive.OpenOptions{Dir: filepath.Join(r.w.Root, "work")}); err == nil {
		t.Fatal("an open with Rex down opens nothing")
	}
	r.w.Down = 0
	if len(r.events(batch.KindOpenIntent)) == 0 {
		t.Fatal("the failed open recorded its intent first, as every open does")
	}
	if ov, err = r.d.Overview(true); err != nil || ov.Acted.Kind != batch.KindSend || ov.Acted.Session != "E" {
		t.Fatalf("the step to E is still the driver's last action: %+v %v", ov.Acted, err)
	}
	if page := string(ov.HTML(r.w.Clock.Now())); !strings.Contains(page, ", <small>3m ago, a step to E</small>") {
		t.Errorf("the page says the step:\n%s", page[strings.Index(page, `<dl class="vitals">`):][:300])
	}
}

// All lists every session waiting on its driver, from every batch: one on
// a prompt as well as one whose turn ended, each linking to its strip.
func TestAllListsEverySessionWaitingOnItsDriver(t *testing.T) {
	r, _ := pageBatch(t)
	newDriverBatch(t, r, "itell-2026-10-28", "itell")
	adopted(t, r, "P")
	r.d.DriverName = ""
	srv := httptest.NewServer(drive.NewPage(r.d))
	defer srv.Close()
	_, _, body := get(t, srv.URL+"/?live")
	all := body[strings.Index(body, `<section id="all" data-view data-live="all">`):strings.Index(body, `<section class="batch"`)]
	for _, want := range []string{`<a class="go st-next" href="#b1/Q">`, `<a class="go st-next" href="#b1/E">`, `<a class="go st-alert" href="#b1/L">`} {
		if !strings.Contains(all, want) {
			t.Errorf("All lists %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "#b1/W") || strings.Contains(all, " id=\"b1/") {
		t.Error("All lists only sessions waiting on a driver, and links to them rather than repeating them")
	}
}

// A wake count with every open session unread says it was not read, never
// that no wake was needed.
func TestAWakeCountWithEverySessionUnreadIsNotRead(t *testing.T) {
	r := newRig(t, "webhook")
	r.d.Cfg.Webhook = config.Webhook{URL: "http://127.0.0.1:1/none"}
	c := r.w.Add("K")
	done(c, "onboard", "analysis")
	if _, err := r.d.Send(r.joins(c, "K"), drive.Step{Line: "review"}, drive.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	r.w.StatusFails = 100
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	page := string(ov.HTML(r.w.Clock.Now()))
	if !strings.Contains(page, `<div class="alert"><dt>Wakes</dt><dd>Not read, <small>1 not read</small>`) || strings.Contains(page, "None needed") {
		t.Errorf("an unread session's wake is not read:\n%s", page[strings.Index(page, `<dl class="vitals">`):][:400])
	}
}

// What happened after a park is dated by when the session's state began,
// not by subtracting how long it has stood from when the batch's read
// began, which a slow read would put before the park.
func TestSinceTheParkDatesAStateByWhenItBegan(t *testing.T) {
	parked := time.Date(2026, 10, 29, 13, 0, 0, 0, time.UTC)
	began, read := parked.Add(time.Second), parked.Add(7*time.Second)
	m := &batch.Member{Label: "P1F", Stand: batch.Stand{Custody: batch.Parked, Why: "waits for you", At: parked}}
	ov := &drive.Overview{Batch: &batch.Meta{Name: "b"}, Zone: time.UTC, At: parked.Add(2 * time.Second), Groups: []drive.Group{{Title: drive.GroupParked,
		Cards: []drive.Card{{Member: m, Row: &drive.Row{Label: "P1F", State: "working", Since: began, For: read.Sub(began)}}}}}}
	page := string(drive.PageHTML([]*drive.Overview{ov}, read))
	if !strings.Contains(page, `<span class="since">Since the park: it has been working since 13:00.</span>`) {
		t.Errorf("the session began working after the park:\n%s", page[strings.Index(page, `id="b/P1F"`):][:600])
	}
}

// A parked session's turn that moves after the park says so beside the
// park's words; one that has not moved says nothing more.
func TestATurnThatMovesAfterTheParkShowsBesideIt(t *testing.T) {
	r, _ := pageBatch(t)
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	if page := string(ov.HTML(r.w.Clock.Now())); strings.Contains(page, "Since the park: its turn ended") {
		t.Fatal("P's turn ended before its park, so nothing came since")
	}
	r.w.Clock.Sleep(time.Minute)
	evs, _ := r.b.Events()
	p := batch.Find(batch.Members(evs), "P")
	r.w.Session(p.Block).Set("working", "", "")
	if ov, err = r.d.Overview(true); err != nil {
		t.Fatal(err)
	}
	page := string(ov.HTML(r.w.Clock.Now()))
	if want := "Since the park: it has been working since " + r.w.Clock.Now().In(r.b.Zone()).Format("15:04") + "."; !strings.Contains(page, want) {
		t.Errorf("the page says %q", want)
	}
}

// Pull requests count once each, by repository and number: #1 of two
// repositories is two, #1 named by three sessions is one.
func TestPullRequestsCountOncePerRepositoryAndNumber(t *testing.T) {
	r, prog := pageBatch(t)
	evs, _ := r.b.Events()
	q := batch.Find(batch.Members(evs), "Q")
	cms := progress.PRRef{Repo: "acme/cms", Number: 1, URL: "https://github.com/acme/cms/pull/1", Opened: true}
	prog.steps[q.SID] = progress.Summary{Stages: stages(ran("build", r.w.Clock.Now())), PR: &cms, PRs: []progress.PRRef{cms}}
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	page := string(ov.HTML(r.w.Clock.Now()))
	if want := `<dt>Pull requests</dt><dd>2 merged, 1 open, <small>1 open with failing checks, 1 session whose steps were not read</small>`; !strings.Contains(page, want) {
		t.Errorf("the page says %q:\n%s", want, page[strings.Index(page, `<dl class="vitals">`):][:500])
	}
	if !strings.Contains(page, `>cms#1 <span class="pr-st">merged</span></a>`) {
		t.Error("a pull request names its repository")
	}
}

// Each thing the record holds reads as what happened, and who did it: the
// driver's notes are its own words, drive's notes are drive's.
func TestEachKindOfRecordReadsAsWhatHappened(t *testing.T) {
	now := time.Date(2026, 10, 29, 13, 17, 0, 0, time.UTC)
	at := func(m int) time.Time { return now.Add(time.Duration(m-60) * time.Minute) }
	history := []batch.Event{
		{At: at(1), Kind: batch.KindOpen, Session: "S1", SID: "sid"},
		{At: at(2), Kind: batch.KindSend, Session: "S1", Key: "implement-spec", Mode: "file", Outcome: "arrived"},
		{At: at(3), Kind: batch.KindSend, Session: "S1", Mode: "file", Outcome: "queued"},
		{At: at(4), Kind: batch.KindSend, Session: "S1", Mode: "typed", Text: "/compact", Outcome: "unknown"},
		{At: at(5), Kind: batch.KindRespond, Session: "S1", Action: "approve"},
		{At: at(5), Kind: batch.KindRespond, Session: "S1", Action: "clear"}, // an older drive's
		{At: at(6), Kind: batch.KindWake, Session: "S1", HTTP: 200, Outcome: "done"},
		{At: at(7), Kind: batch.KindWake, Session: "S1", HTTP: 200, Outcome: "gone"},
		{At: at(8), Kind: batch.KindWake, Session: "S1", Reason: "webhook answered 502"},
		{At: at(9), Kind: batch.KindOpen, Session: "S1", SID: "sid", Ref: "sid"},
		{At: at(10), Kind: batch.KindAsk, Session: "S1", ID: "A1", Question: "Carry runs across bumps?"},
		{At: at(11), Kind: batch.KindAnswer, Session: "S1", Ref: "A1", Took: "amended", Source: "only compatible bumps"},
		{At: at(12), Kind: batch.KindFailure, Session: "S1", Reason: "watch ended without a wake: no webhook configured"},
		{At: at(13), Kind: batch.KindNote, Session: "S1", ID: "N4", Note: "N4: spec written"},
		{At: at(14), Kind: batch.KindPark, Session: "S1", Reason: "waits for your OK"},
		{At: at(15), Kind: batch.KindClose, Session: "S1"},
	}
	m := &batch.Member{Label: "S1", Closed: true, ClosedAt: at(15)}
	ov := &drive.Overview{Batch: &batch.Meta{Name: "b"}, Zone: time.UTC, At: now, Live: "only the batch's record was read",
		Groups: []drive.Group{{Title: drive.GroupClosed, Cards: []drive.Card{{Member: m, History: history}}}},
		Notes:  []batch.Event{{At: at(16), Kind: batch.KindNote, Note: `after_wake "archive" failed: exit status 1`}, {At: at(17), Kind: batch.KindNote, ID: "N5", Note: "plan: S1 then S2"}}}
	page := string(drive.PageHTML([]*drive.Overview{ov}, now))
	for _, want := range []string{
		`<span class="kind">Opened</span> in a new block of Rex.`,
		`<span class="kind">Sent</span> the snippet implement-spec</span>`,
		`<span class="kind">Sent</span> a file the driver wrote, queued behind its turn</span>`,
		`<li class="st-alert"><time>12:21</time><span class="pt"></span><span class="what"><span class="kind">Sent</span> “/compact”, which may not have arrived</span>`,
		`<span class="kind">Answered its prompt:</span> approved.`,
		`<span class="kind">Answered its prompt:</span> cleared its input box.`,
		`<span class="kind">Woke the driver:</span> turn ended.`,
		`<span class="kind">Woke the driver:</span> the session was gone.`,
		`<span class="kind">A wake failed:</span> webhook answered 502`,
		`<span class="kind">Reopened</span> in a new block, resuming its conversation.`,
		`<span class="kind">Asked A1:</span> Carry runs across bumps?`,
		`<span class="kind">You amended A1</span> only compatible bumps`,
		`<span class="kind">Failed:</span> watch ended without a wake: no webhook configured`,
		`<span class="kind">Note N4</span><span class="note">N4: spec written</span>`,
		`<span class="kind">Parked:</span> waits for your OK`,
		`<span class="kind">Closed</span></span>`,
		`<span class="kind">Note N5</span><span class="note">plan: S1 then S2</span>`,
		`<span class="kind">drive noted:</span> after_wake &#34;archive&#34; failed: exit status 1`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page says %q", want)
		}
	}
}

// An ask that moved with its change shows its question on the session it
// moved to, where the owner reads it: "A1 still waits, now with this
// session" named a question whose words were on a closed session's card.
func TestAMovedAskShowsItsQuestionWhereItNowWaits(t *testing.T) {
	now := time.Date(2026, 11, 16, 13, 17, 0, 0, time.UTC)
	at := func(m int) time.Time { return now.Add(time.Duration(m-60) * time.Minute) }
	builder := drive.Card{Member: &batch.Member{Label: "search", Closed: true, ClosedAt: at(3)}, History: []batch.Event{
		{At: at(1), Kind: batch.KindAsk, Session: "search", ID: "A1", Question: "Rank by recency or by score?"},
		{At: at(3), Kind: batch.KindClose, Session: "search"},
	}}
	review := drive.Card{Member: &batch.Member{Label: "sr-search", Closed: true, ClosedAt: at(9)}, History: []batch.Event{
		{At: at(2), Kind: batch.KindOpen, Session: "sr-search", SID: "sid"},
		{At: at(3), Kind: batch.KindRestate, Session: "sr-search", Ref: "A1"},
		{At: at(8), Kind: batch.KindAnswer, Session: "sr-search", Ref: "A1", Took: "recommended"},
		{At: at(9), Kind: batch.KindClose, Session: "sr-search"},
	}}
	ov := &drive.Overview{Batch: &batch.Meta{Name: "b"}, Zone: time.UTC, At: now, Live: "only the batch's record was read",
		Groups: []drive.Group{{Title: drive.GroupClosed, Cards: []drive.Card{builder, review}}}}
	page := string(drive.PageHTML([]*drive.Overview{ov}, now))
	for _, want := range []string{
		`<span class="kind">A1 still waits,</span> now with this session, which holds its change: Rank by recency or by score?`,
		`<span class="kind">You took the recommendation on A1</span> Rank by recency or by score?`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page says %q", want)
		}
	}
}

// Every link on a page of several batches lands on an element, and every
// session or question it names sits under the batch its anchor names: the
// script picks the tab by that, so a bot's link opens the right batch.
func TestEveryLinkOnThePageLandsInItsBatch(t *testing.T) {
	r, _ := pageBatch(t)
	newDriverBatch(t, r, "itell-2026-10-28", "itell")
	adopted(t, r, "P")
	if _, err := r.d.Ask("P", "Take the payment milestone first?", "yes", "it waits", ""); err != nil {
		t.Fatal(err)
	}
	r.d.DriverName = ""
	srv := httptest.NewServer(drive.NewPage(r.d))
	defer srv.Close()
	_, _, body := get(t, srv.URL+"/?live")
	ids := map[string]int{}
	for _, m := range regexp.MustCompile(` id="([^"]+)"`).FindAllStringSubmatchIndex(body, -1) {
		ids[body[m[2]:m[3]]] = m[0]
	}
	for _, m := range regexp.MustCompile(`href="#([^"]*)"`).FindAllStringSubmatch(body, -1) {
		if _, ok := ids[m[1]]; !ok {
			t.Errorf("#%s lands on nothing", m[1])
		}
	}
	sections := regexp.MustCompile(`<section class="batch" id="[^"]+" data-batch="([^"]+)"`).FindAllStringSubmatchIndex(body, -1)
	asks := regexp.MustCompile(`<article class="ask" id="([^"]+)" data-batch="([^"]+)"`).FindAllStringSubmatch(body, -1)
	for _, a := range asks {
		if !strings.HasPrefix(a[1], a[2]+"/") {
			t.Errorf("question %s is filed under batch %s", a[1], a[2])
		}
		delete(ids, a[1])
	}
	for id, at := range ids {
		batchName, _, ok := strings.Cut(id, "/")
		if !ok {
			continue
		}
		in := ""
		for _, s := range sections {
			if s[0] < at {
				in = body[s[2]:s[3]]
			}
		}
		if in != batchName {
			t.Errorf("%s sits under batch %q", id, in)
		}
	}
	if len(asks) != 3 {
		t.Fatalf("three open questions across the two batches: %d", len(asks))
	}
}

// A session's history is what its log holds for its owner, read through
// the overview: a reopen, a prompt answered, a wake posted, a watch that
// ended without one, and a close, beside the steps and joins.
func TestASessionsHistoryIsReadFromTheLog(t *testing.T) {
	r, _ := pageBatch(t)
	evs, _ := r.b.Events()
	w := batch.Find(batch.Members(evs), "W")
	now := r.w.Clock.Now()
	for _, e := range []batch.Event{
		{Kind: batch.KindOpen, Session: "W", Block: w.Block, SID: w.SID, Ref: w.SID},
		{Kind: batch.KindRespond, Session: "W", Action: "approve", Outcome: "working"},
		{Kind: batch.KindWake, Session: "W", HTTP: 200, Outcome: "done"},
		{Kind: batch.KindFailure, Session: "W", Reason: "watch ended without a wake: webhook answered 502"},
	} {
		e.At = now
		_ = r.b.Append(e)
	}
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	page := string(ov.HTML(r.w.Clock.Now()))
	strip := func(label string) string {
		s := page[strings.Index(page, `id="b1/`+label+`"`):]
		return s[:strings.Index(s, "</details>")]
	}
	for label, wants := range map[string][]string{
		"W": {`<span class="kind">Reopened</span>`, `<span class="kind">Answered its prompt:</span> approved.`, `<span class="kind">Woke the driver:</span> turn ended.`,
			`<span class="kind">Failed:</span> watch ended without a wake: webhook answered 502`, `<span class="kind">Sent</span> “build it”`, `<span class="kind">With its driver</span>`},
		"C": {`<span class="kind">Closed</span>`},
	} {
		for _, want := range wants {
			if !strings.Contains(strip(label), want) {
				t.Errorf("%s's history says %q", label, want)
			}
		}
	}
}

func TestPageExpiresOnlyAfterFiveDaysWithoutADriver(t *testing.T) {
	r, prog := pageBatch(t)
	srv := httptest.NewServer(drive.NewPage(r.d))
	defer srv.Close()
	check := func(url string, want bool) {
		t.Helper()
		code, _, body := get(t, url)
		if code != 200 || strings.Contains(body, `<section class="batch" id="b1"`) != want {
			t.Fatalf("page %s, want b1 visible %v, got HTTP %d, visible %v", url, want, code, strings.Contains(body, `<section class="batch" id="b1"`))
		}
	}
	r.w.Clock.Sleep(5*24*time.Hour - time.Second)
	check(srv.URL+"/?live", true)
	r.w.Clock.Sleep(time.Second)
	if err := r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindWatch, Session: "P"}); err != nil {
		t.Fatal(err)
	}
	check(srv.URL, false) // even a cached overview leaves at the cutoff
	if _, _, body := get(t, srv.URL); !strings.Contains(body, "1 live batch hidden after five quiet days.") {
		t.Fatal("the page should distinguish a hidden batch from an ended one")
	}
	reads := prog.reads.Load()
	r.w.Clock.Sleep(time.Minute)
	check(srv.URL, false)
	if prog.reads.Load() != reads {
		t.Fatal("a hidden batch still costs live session lookups")
	}
	check(srv.URL+"/?live&batch=b1", true)
	check(srv.URL, false)
	if _, err := r.d.Note("", "resume work"); err != nil {
		t.Fatal(err)
	}
	check(srv.URL+"/?live", true)
	r.w.Clock.Sleep(5 * 24 * time.Hour)
	check(srv.URL, false)
	// Arming a timer is a driver action even without another trace.
	if err := r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindWatch, Note: "check the build"}); err != nil {
		t.Fatal(err)
	}
	check(srv.URL+"/?live", true)
	r.w.Clock.Sleep(5 * 24 * time.Hour)
	check(srv.URL, false)
	if _, err := r.d.UseBatch("b1"); err != nil {
		t.Fatal(err)
	}
	check(srv.URL+"/?live", true)
	if _, err := r.d.EndBatch(); err != nil {
		t.Fatal(err)
	}
	check(srv.URL+"?batch=b1", false)
}

// keyOf is the decision key a page was drawn with.
func keyOf(t *testing.T, page string) string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `id="needs-you" data-key="`)
	key, _, _ := strings.Cut(rest, `"`)
	if !ok || key == "" {
		t.Fatalf("the page carries no decision key:\n%s", page)
	}
	return key
}

// A visible page asks whether the open questions changed, and says so
// rather than drawing itself again: the answer reads only the record, so
// it costs no session or pull request lookup, and minutes passing change
// nothing in it, as "asked 3m ago" would.
func TestAVisiblePageLearnsTheQuestionsChangedFromTheRecordAlone(t *testing.T) {
	r, prog := pageBatch(t)
	srv := httptest.NewServer(drive.NewPage(r.d))
	defer srv.Close()
	key := func() string {
		t.Helper()
		code, h, body := get(t, srv.URL+"/decisions")
		if code != 200 || h.Get("Cache-Control") != "no-store" || strings.Contains(body, "<") {
			t.Fatalf("the key alone: %d %v %q", code, h, body)
		}
		return body
	}
	reads, prs := prog.reads.Load(), prog.prReads.Load()
	cold := key()
	if prog.reads.Load() != reads || prog.prReads.Load() != prs {
		t.Fatal("a key read before any page cost a live lookup")
	}
	_, _, page := get(t, srv.URL+"/?live")
	if keyOf(t, page) != cold || key() != cold {
		t.Fatal("a page is drawn with the key the record gives")
	}
	reads, prs = prog.reads.Load(), prog.prReads.Load()
	r.w.Clock.Sleep(5 * time.Minute)
	if key() != cold {
		t.Fatal("minutes passing changed the key")
	}

	if _, err := r.d.Ask("W", "Import <March>?", "Yes", "Tests continue", "A1"); err != nil {
		t.Fatal(err)
	}
	asked := key()
	if asked == cold {
		t.Fatal("a new question and its replacement left the key as it was")
	}
	if err := r.d.Restate("A2", "The rollout waits.", ""); err != nil {
		t.Fatal(err)
	}
	restated := key()
	if restated == asked {
		t.Fatal("a restated question left the key as it was")
	}
	if _, err := r.d.Answer("A3", "yes", "recommended", false); err != nil {
		t.Fatal(err)
	}
	if key() == restated {
		t.Fatal("an answer left the key as it was")
	}
	if prog.reads.Load() != reads || prog.prReads.Load() != prs {
		t.Fatal("asking for the key did a live read")
	}

	// A reload within the session read's window still shows the record's
	// questions, and is drawn with the key it shows them at.
	_, _, page = get(t, srv.URL+"/?live")
	if !strings.Contains(page, `<article class="ask" id="b1/ask-A2"`) || strings.Contains(page, `<article class="ask" id="b1/ask-A3"`) ||
		strings.Contains(page, "Waits on you: A3") || keyOf(t, page) != key() || !strings.Contains(page, `<details class="line st-work" id="b1/ask-A3">`) {
		t.Fatalf("a reload shows the questions the key names:\n%s", page)
	}
}

func TestBriefGroupsCurrentDecisionsAndKeepsEarlierAsks(t *testing.T) {
	r, prog := pageBatch(t)
	reads, prs := prog.reads.Load(), prog.prReads.Load()
	if _, err := r.d.Ask("W", "Add March?", "Yes", "Tests continue", "A1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Ask("W", "Include April?", "No", "The release waits", ""); err != nil {
		t.Fatal(err)
	}
	brief, err := r.d.Brief([]string{"A4", "A3"})
	if err != nil || strings.Index(brief, "A3 · W") > strings.Index(brief, "A4 · W") || strings.Index(brief, "A4 · W") > strings.Index(brief, "A2 · batch") || strings.Contains(brief, "Merge before the baseline?") || !strings.Contains(brief, "replaces A1") || !strings.Contains(brief, "nothing releases") || strings.Count(brief, "Recommended") != 2 {
		t.Fatalf("one brief in record order, older ask last: %s %v", brief, err)
	}
	if prog.reads.Load() != reads || prog.prReads.Load() != prs {
		t.Fatal("a brief needs only the record")
	}
}

func TestDecisionForANewMemberHasNoLinkToAMissingCard(t *testing.T) {
	r, _ := pageBatch(t)
	srv := httptest.NewServer(drive.NewPage(r.d))
	defer srv.Close()
	get(t, srv.URL+"/?live")
	adopted(t, r, "U")
	if _, err := r.d.Ask("U", "Add April?", "Yes", "March continues", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, html := get(t, srv.URL+"/?live"); !strings.Contains(html, "Add April?") || strings.Contains(html, `href="#b1/U"`) {
		t.Fatal("missing question or dead link")
	}
	r.w.Clock.Sleep(time.Minute)
	if _, _, html := get(t, srv.URL+"/?live"); !strings.Contains(html, `href="#b1/U"`) || !strings.Contains(html, `id="b1/U"`) {
		t.Fatal("the new card should be linked after a full read")
	}
}

// A question often sends its owner to a page, so an address in it is a link,
// without the sentence's own punctuation, and nothing else in it is markup.
func TestAnAddressInAQuestionIsALink(t *testing.T) {
	r, _ := pageBatch(t)
	if _, err := r.d.Ask("W", `Approve <b>both</b> sets (https://example.com/approve?set=1&all=(2)), then https://example.com/done.`, "Yes", "Nothing is approved", ""); err != nil {
		t.Fatal(err)
	}
	ov, err := r.d.Overview(false)
	if err != nil {
		t.Fatal(err)
	}
	want := `Approve &lt;b&gt;both&lt;/b&gt; sets (<a class="addr" href="https://example.com/approve?set=1&amp;all=(2)">https://example.com/approve?set=1&amp;all=(2)</a>), then <a class="addr" href="https://example.com/done">https://example.com/done</a>.</p>`
	if page := string(ov.HTML(r.w.Clock.Now())); !strings.Contains(page, want) {
		t.Fatalf("the page links the addresses:\n%s", page[strings.Index(page, "Approve &lt;"):][:400])
	}
}

// What closed sessions left asks nothing of the owner, so it folds away at
// the end of its batch instead of standing over the sessions.
func TestWhatClosedSessionsLeftFoldsAway(t *testing.T) {
	r, _ := pageBatch(t)
	ov, err := r.d.Overview(false)
	if err != nil {
		t.Fatal(err)
	}
	page := string(ov.HTML(r.w.Clock.Now()))
	fold := strings.Index(page, `<summary class="sec-h">Left by closed sessions <span class="n">1</span>`)
	line := strings.Index(page, "2 closed sessions not yet checked")
	if fold < 0 || line < fold || fold < strings.Index(page, `<div class="record" id="b1/@record">`) || strings.Count(page, "not yet checked") != 1 {
		t.Fatalf("one fold after the sessions holds what they left: fold %d, line %d", fold, line)
	}
}

// Now holds what is open and the record the rest, each under a link of its
// own that no session's label can take, since a label holds no @.
func TestABatchIsReadAsNowAndItsRecord(t *testing.T) {
	r, _ := pageBatch(t)
	ov, err := r.d.Overview(true)
	if err != nil {
		t.Fatal(err)
	}
	page := string(ov.HTML(r.w.Clock.Now()))
	now, record := strings.Index(page, `<div class="now" data-live="b1 now">`), strings.Index(page, `<div class="record" id="b1/@record" data-live="b1 record">`)
	if now < 0 || record < now || !strings.Contains(page, `<a href="#b1">Now<span class="count" title="questions waiting on you">2</span></a><a href="#b1/@record">Record</a>`) {
		t.Fatalf("both parts, and a link to each: %d %d", now, record)
	}
	for label, past := range map[string]bool{"W": false, "E": false, "P": false, "Q": false, "C": true, "D": true} {
		if at := strings.Index(page, `id="b1/`+label+`"`); at < now || past != (at > record) {
			t.Errorf("%s, closed %v, sits at %d", label, past, at)
		}
	}
	if _, err := r.d.Open("@record", drive.Step{}, drive.OpenOptions{Dir: filepath.Join(r.w.Root, "work")}); err == nil {
		t.Error("a label takes the record's link")
	}

	bare := string(drive.PageHTML([]*drive.Overview{{Batch: &batch.Meta{Name: "b2"}, Zone: time.UTC,
		Groups: []drive.Group{{Title: drive.GroupClosed, Cards: ov.Groups[len(ov.Groups)-1].Cards}}}}, r.w.Clock.Now()))
	if !strings.Contains(bare, "No session is open. Its record holds 2 closed sessions.") {
		t.Error("a batch with nothing open says where its sessions are")
	}
}

// A closed session's line has room for one badge, which counts the
// questions about it that still wait on the owner.
func TestAClosedSessionsLineCountsItsQuestions(t *testing.T) {
	r, _ := pageBatch(t)
	badge := func() string {
		t.Helper()
		ov, err := r.d.Overview(false)
		if err != nil {
			t.Fatal(err)
		}
		page := string(ov.HTML(r.w.Clock.Now()))
		strip := page[strings.Index(page, `id="b1/C"`):]
		strip = strip[:strings.Index(strip, "</summary>")]
		_, after, ok := strings.Cut(strip, `<a class="chip owed owes" href="#b1/ask-A3" title="Waits on you">`)
		if !ok {
			return ""
		}
		return after[:strings.Index(after, "<")]
	}
	if got := badge(); got != "" {
		t.Fatalf("no question names C: %q", got)
	}
	for _, want := range []string{"A3", "2 questions", "3 questions"} {
		if _, err := r.d.Ask("C", "Keep the field?", "Yes", "it stays", ""); err != nil {
			t.Fatal(err)
		}
		if got := badge(); got != want {
			t.Fatalf("want %q, got %q", want, got)
		}
	}
}

// Every open question is listed above them all once there are two, so the
// owner sees how many wait before reading the first.
func TestOpenQuestionsAreListedOnceThereAreTwo(t *testing.T) {
	r, _ := pageBatch(t)
	page := func() string {
		ov, err := r.d.Overview(false)
		if err != nil {
			t.Fatal(err)
		}
		return string(ov.HTML(r.w.Clock.Now()))
	}
	if got := page(); strings.Count(got, "data-ask=") != 2 || !strings.Contains(got, `<a href="#b1/ask-A2" data-ask="b1/ask-A2"><span class="id">A2</span><span class="who">the whole batch</span>`) ||
		!strings.Contains(got, "<span data-tally>2 questions</span>") || strings.Contains(got, `class="index-send"`) {
		t.Fatal("two open questions are listed, with nothing to send for a reader who may not answer")
	}
	if _, err := r.d.Answer("A1", "moot now", "moot", false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page(), "<nav class=\"index\"") {
		t.Fatal("one question needs no list")
	}
}
