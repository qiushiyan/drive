package drive_test

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/testkit"
)

// The owner answers on the page, and the driver's listener prints the whole
// of what they submitted at once.

const owner = "owner@example.com"

// t1 is the session replyRig's newest batch adopted as T1.
var t1 *testkit.Claude

// replyRig is a session batch with two open asks: A1 about session T1, with
// a recommendation, and A2 about the whole batch, with none.
func replyRig(t *testing.T) *rig {
	t.Helper()
	r, _ := sessionRig(t)
	t1 = adopted(t, r, "T1")
	if _, err := r.d.Ask("T1", "Merge before the audit?", "wait for the audit", "T1 stays parked", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Ask("", "Run the nightly job tonight?", "", "it runs tomorrow", ""); err != nil {
		t.Fatal(err)
	}
	return r
}

// asked is the answer to an open ask as the page would submit it now.
func asked(t *testing.T, r *rig, id, words string, recommended bool) drive.PageAnswer {
	t.Helper()
	evs, _ := r.b.Events()
	_, asks, _ := batch.Records(evs)
	for _, a := range asks {
		if a.ID == id {
			in := drive.PageAnswer{Ask: id, Stood: a.Stood(), Words: words, Recommended: recommended}
			if a.Said != nil {
				in.Seen = a.Said.Reply
			}
			return in
		}
	}
	t.Fatalf("no ask %s", id)
	return drive.PageAnswer{}
}

func standing(t *testing.T, r *rig, id string) *batch.Ask {
	t.Helper()
	evs, _ := r.b.Events()
	_, asks, _ := batch.Records(evs)
	for _, a := range asks {
		if a.ID == id {
			return a
		}
	}
	t.Fatalf("no ask %s", id)
	return nil
}

func TestTheOwnersReplyReachesItsListenerWholeAndSettlesNoAsk(t *testing.T) {
	r := replyRig(t)
	id, err := r.d.Reply(owner, []drive.PageAnswer{asked(t, r, "A1", "", true), asked(t, r, "A2", "Yes, tonight.\nSkip the export.", false)})
	if err != nil || id != "R1" {
		t.Fatalf("the reply: %q %v", id, err)
	}
	if rows := r.events(batch.KindReply); len(rows) != 1 || len(rows[0].Answers) != 2 || rows[0].Source != owner {
		t.Fatalf("one submission is one row, whoever reads the log between two writes: %+v", rows)
	}
	if len(r.events(batch.KindAnswer)) != 0 || !standing(t, r, "A1").Said.Read.IsZero() {
		t.Fatal("a reply settles no ask and is unread until a listener takes it")
	}
	if row := r.events(batch.KindReply)[0]; batch.Heard(row) || batch.Acted(row) {
		t.Fatal("the owner's reply is no trace of a driver")
	}

	took, err := r.d.Listen()
	if err != nil {
		t.Fatal(err)
	}
	text := took.Text()
	for _, want := range []string{
		"- the owner replied on the page at ", "(R1, " + owner + "), 2 answers. Read every answer before acting on any:",
		"  A1 · T1 · Merge before the audit?\n    recommended: wait for the audit\n    the owner: took the recommendation\n",
		"  A2 · batch · Run the nightly job tonight?\n    the owner: Yes, tonight.\n      Skip the export.\n",
		"next for the reply: settle each ask it answers",
		"drive --batch b1 record answer A1 --source WORDS --took recommended '…' (--took amended",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	takes := r.events(batch.KindTaken)
	if len(takes) != 1 || takes[0].Ref != "R1" {
		t.Fatalf("the take names the reply it printed: %+v", takes)
	}
	if a := standing(t, r, "A1"); a.Answer != nil || a.Said == nil || a.Said.Read.IsZero() {
		t.Fatalf("A1 stays open, its reply read: %+v", a)
	}
	evs, _ := r.b.Events()
	if left := batch.Untaken(evs); len(left) != 0 {
		t.Fatalf("a reply is printed once: %+v", left)
	}
}

// Two submissions before the driver's turn arrive in one take, each as it
// was submitted, and the earlier answer says a later one replaced it.
func TestALaterReplyReplacesAnEarlierAnswerAndBothArriveTogether(t *testing.T) {
	r := replyRig(t)
	if _, err := r.d.Reply(owner, []drive.PageAnswer{asked(t, r, "A1", "", true), asked(t, r, "A2", "Yes.", false)}); err != nil {
		t.Fatal(err)
	}
	r.w.Clock.Sleep(time.Minute)
	if _, err := r.d.Reply(owner, []drive.PageAnswer{asked(t, r, "A1", "Merge now after all.", false)}); err != nil {
		t.Fatal(err)
	}
	took, err := r.d.Listen()
	if err != nil {
		t.Fatal(err)
	}
	text := took.Text()
	first, second, ok := strings.Cut(text, "(R2, ")
	if !ok || !strings.Contains(first, "the owner: took the recommendation\n    replaced by the owner's later reply R2, below\n") ||
		!strings.Contains(second, "the owner: Merge now after all.\n") || strings.Contains(second, "replaced by") {
		t.Fatalf("both replies, the earlier answer marked replaced:\n%s", text)
	}
	if !strings.Contains(second, "1 answer, changing their earlier reply to A1. Read every answer") ||
		!strings.Contains(second, "    this changes their reply of ") || !strings.Contains(second, "(R1), which said: took the recommendation\n") {
		t.Fatalf("a changed reply says which ask it changes and what stood before:\n%s", text)
	}
	if strings.Count(text, "next for the reply:") != 1 {
		t.Fatalf("one next for the whole of it:\n%s", text)
	}
	if got := standing(t, r, "A1").Said; got.Reply != "R2" || got.Words != "Merge now after all." || got.Recommended {
		t.Fatalf("the newest reply stands: %+v", got)
	}
	if takes := r.events(batch.KindTaken); len(takes) != 1 || takes[0].Ref != "R2" {
		t.Fatalf("one take, naming the newest reply: %+v", takes)
	}
	// A change to a reply the driver already read says so too.
	if _, err := r.d.Reply(owner, []drive.PageAnswer{asked(t, r, "A2", "No, tomorrow.", false)}); err != nil {
		t.Fatal(err)
	}
	took, err = r.d.Listen()
	if err != nil || !strings.Contains(took.Text(), "changing their earlier reply to A2") || !strings.Contains(took.Text(), "(R1), which said: Yes.\n") {
		t.Fatalf("a change to a reply already read: %v\n%s", err, took.Text())
	}
}

// A listener an older drive started reads no replies: it takes its wakes
// and names no reply, so the reply still waits for one that prints it.
func TestATakeThatNamesNoReplyLeavesItWaiting(t *testing.T) {
	r := replyRig(t)
	if _, err := r.d.Reply(owner, []drive.PageAnswer{asked(t, r, "A1", "", true), asked(t, r, "A2", "Yes.", false)}); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Append(batch.Event{At: r.w.Clock.Now(), Kind: batch.KindTaken}); err != nil {
		t.Fatal(err)
	}
	evs, _ := r.b.Events()
	if left := batch.Untaken(evs); len(left) != 1 || left[0].Kind != batch.KindReply {
		t.Fatalf("the reply still waits: %+v", left)
	}
	if !standing(t, r, "A2").Said.Read.IsZero() {
		t.Fatal("a take that named no reply read none")
	}
	took, err := r.d.Listen()
	if err != nil || !strings.Contains(took.Text(), "the owner: Yes.") {
		t.Fatalf("the next listener prints it: %v\n%s", err, took.Text())
	}
}

func TestAReplyToAQuestionThatChangedRecordsNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(r *rig)
		in     func(r *rig, t *testing.T) []drive.PageAnswer // read before the change
		want   string
	}{
		{"restated since", func(r *rig) {
			r.w.Clock.Sleep(time.Minute)
			if err := r.d.Restate("A1", "T1 is closed tomorrow", ""); err != nil {
				r.t.Fatal(err)
			}
		}, nil, "A1 was restated at "},
		{"settled since", func(r *rig) {
			if _, err := r.d.Answer("A1", "said in chat", "amended", false); err != nil {
				r.t.Fatal(err)
			}
		}, nil, "A1 was settled at "},
		{"replied to from another tab", func(r *rig) {
			if _, err := r.d.Reply(owner, []drive.PageAnswer{asked(r.t, r, "A1", "No.", false), asked(r.t, r, "A2", "No.", false)}); err != nil {
				r.t.Fatal(err)
			}
		}, nil, "A1 has a reply sent at "},
		{"a recommendation that is not there", func(*rig) {}, func(r *rig, t *testing.T) []drive.PageAnswer {
			return []drive.PageAnswer{asked(t, r, "A2", "", true)}
		}, "A2 has no recommendation to take"},
		{"an open question left blank", func(*rig) {}, func(r *rig, t *testing.T) []drive.PageAnswer {
			return []drive.PageAnswer{asked(t, r, "A2", "Yes.", false)}
		}, "A1 is left blank"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := replyRig(t)
			in := []drive.PageAnswer{asked(t, r, "A1", "Merge it.", false), asked(t, r, "A2", "Yes.", false)}
			if tc.in != nil {
				in = tc.in(r, t)
			}
			tc.change(r)
			before := len(r.events(batch.KindReply))
			_, err := r.d.Reply(owner, in)
			if !isRefused(err) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want a refusal saying %q, got %v", tc.want, err)
			}
			if len(r.events(batch.KindReply)) != before {
				t.Fatal("a refused submission records none of its answers, the fresh ones included")
			}
		})
	}
	t.Run("a batch no listener reads", func(t *testing.T) {
		r := newRig(t, "webhook")
		if _, err := r.d.Ask("", "Go?", "", "it waits", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := r.d.Reply(owner, []drive.PageAnswer{asked(t, r, "A1", "Go.", false)}); !isRefused(err) || len(r.events(batch.KindReply)) != 0 {
			t.Fatalf("a reply nothing would deliver is refused: %v", err)
		}
	})
}

// A driver deciding from what the owner said earlier cannot settle the ask
// past a reply nobody printed: the refusal sends it to read the reply.
func TestAnAskIsNotSettledPastAnUnreadReply(t *testing.T) {
	r := replyRig(t)
	if _, err := r.d.Reply(owner, []drive.PageAnswer{asked(t, r, "A1", "Hold it.", false), asked(t, r, "A2", "Yes.", false)}); err != nil {
		t.Fatal(err)
	}
	_, err := r.d.Answer("A2", "said in chat", "amended", false)
	if !isRefused(err) || !strings.Contains(nextOf(err), "drive --batch b1 listen") {
		t.Fatalf("an answer past an unread reply: %v / %q", err, nextOf(err))
	}
	if _, _, err := r.d.AnswerAndSend("A1", "said in chat", "recommended", false, drive.Step{Line: "merge"}, drive.SendOptions{}); !isRefused(err) {
		t.Fatalf("a step past an unread reply: %v", err)
	}
	if len(r.events(batch.KindAnswer)) != 0 || len(r.events(batch.KindSendIntent)) != 1 {
		t.Fatalf("nothing was recorded or sent: %+v", r.events(batch.KindSendIntent))
	}
	if _, err := r.d.Listen(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Answer("A2", "page: Yes.", "amended", false); err != nil {
		t.Fatalf("once read, the driver settles it: %v", err)
	}
}

// Every surface that lists open asks tells one the owner replied to from
// one that still waits on them.
func TestAnOpenAskWithAReplyReadsAsTheDriversToSettle(t *testing.T) {
	r := replyRig(t)
	if _, err := r.d.Ask("", "Rotate the keys?", "", "they stay", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Reply(owner, []drive.PageAnswer{asked(t, r, "A1", "Merge it.", false), asked(t, r, "A2", "Yes.", false), asked(t, r, "A3", "Yes.", false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Ask("", "Still waiting on you?", "", "it waits", ""); err != nil {
		t.Fatal(err)
	}
	st, err := r.d.Status(false)
	if err != nil {
		t.Fatal(err)
	}
	if text := st.Text(r.w.Clock.Now()); !strings.Contains(text, "(R1), waiting for the driver's listener: Merge it.") {
		t.Fatalf("status shows the reply under its ask:\n%s", text)
	}
	if _, err := r.d.Listen(); err != nil {
		t.Fatal(err)
	}
	done(t1, "start", "Ready to merge.")
	if _, err := r.d.Notify(watchOf(t1), "T1", time.Second); err != nil {
		t.Fatal(err)
	}
	took, err := r.d.Listen()
	if err != nil || !strings.Contains(took.Text(), "open asks the owner replied to on the page, yours to settle: A1 (Merge before the audit?; the owner: Merge it.)") {
		t.Fatalf("its session's wake says whose the ask is now: %v\n%s", err, took.Text())
	}
	brief, err := r.d.Brief(nil)
	open, settles, ok := strings.Cut(brief, "You replied on the page · the driver settles these\n")
	if err != nil || !ok || !strings.Contains(settles, "A1 · T1 · ") || strings.Contains(open, "Merge before the audit?") || !strings.Contains(open, "Still waiting on you?") {
		t.Fatalf("the brief sets what the owner replied to apart from what waits on them: %v\n%s", err, brief)
	}
	left := r.d.Remaining()
	waits, settles, ok := strings.Cut(left, "You replied on the page · the driver settles these\n")
	if !ok || !strings.Contains(waits, "Still open · what happens while you decide\nA4 ") || strings.Contains(waits, "A1 ") || !strings.Contains(settles, "A1 ") {
		t.Fatalf("what an answer leaves says whose each open ask is:\n%s", left)
	}
	m, err := r.d.Metrics()
	if err != nil {
		t.Fatal(err)
	}
	r.w.Clock.Sleep(time.Hour)
	if _, err := r.d.Note("", "an hour on"); err != nil {
		t.Fatal(err)
	}
	later, err := r.d.Metrics()
	if err != nil {
		t.Fatal(err)
	}
	if later.OwnerWait-m.OwnerWait != time.Hour {
		t.Fatalf("only the ask with no reply still waits on the owner: %v then %v", m.OwnerWait, later.OwnerWait)
	}
}

// writable is the page as launchd runs it behind tailscale serve, with one
// owner configured.
func writable(r *rig) *drive.Page {
	p := drive.NewPage(r.d)
	p.Owners, p.Loopback = []string{owner}, true
	return p
}

// request sends one request as tailscale serve would pass it on for login.
func request(t *testing.T, method, url, login string, form url.Values, header map[string]string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if login != "" {
		req.Header.Set("Tailscale-User-Login", login)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

var versionField = regexp.MustCompile(`name="ver:([^"]+)" value="([^"]+)"`)

// formOf is the form as the page drew it for the owner, every ask blank.
func formOf(t *testing.T, page string) url.Values {
	t.Helper()
	form := url.Values{"scope": {""}}
	for _, m := range versionField.FindAllStringSubmatch(page, -1) {
		form.Set("ver:"+m[1], m[2])
	}
	if len(form) == 1 {
		t.Fatalf("the page drew no form:\n%s", page)
	}
	return form
}

// Every request that would change something passes one gate: whoever it is
// from, by whatever method and to whatever path, the log stands as it was
// unless it is the owner's own form.
func TestOnlyTheOwnersOwnFormWritesThroughThePage(t *testing.T) {
	r := replyRig(t)
	srv := httptest.NewServer(writable(r))
	defer srv.Close()
	_, page := request(t, "GET", srv.URL, owner, nil, nil)
	form := formOf(t, page)
	form.Set("words:b1/A2", "Yes.")
	blank := url.Values{}
	maps.Copy(blank, form)
	form.Set("rec:b1/A1", "on")

	if _, read := request(t, "GET", srv.URL, "", nil, nil); strings.Contains(read, "<form") || strings.Contains(read, "<textarea") {
		t.Fatal("a reader who is not the owner is shown no form")
	}
	open := drive.NewPage(r.d)
	open.Owners = []string{owner} // listening where anyone can send the header
	unowned := drive.NewPage(r.d)
	unowned.Loopback = true
	for _, tc := range []struct {
		name         string
		page         *drive.Page
		method, path string
		login        string
		header       map[string]string
		want         int
		wantForm     bool
	}{
		{"no owner configured", unowned, "POST", "/answers", owner, nil, 405, false},
		{"not behind the proxy", open, "POST", "/answers", owner, nil, 405, false},
		{"no login", nil, "POST", "/answers", "", nil, 403, false},
		{"another login", nil, "POST", "/answers", "peer@example.com", nil, 403, false},
		{"sent by another site", nil, "POST", "/answers", owner, map[string]string{"Sec-Fetch-Site": "cross-site"}, 403, false},
		{"another origin", nil, "POST", "/answers", owner, map[string]string{"Origin": "https://example.com"}, 403, false},
		{"another path", nil, "POST", "/", owner, nil, 404, false},
		{"another method", nil, "PUT", "/answers", owner, nil, 404, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := srv.URL
			if tc.page != nil {
				other := httptest.NewServer(tc.page)
				defer other.Close()
				url = other.URL
				if _, read := request(t, "GET", url, owner, nil, nil); strings.Contains(read, "<form") {
					t.Fatal("a page that takes no answers draws no form")
				}
			}
			code, body := request(t, tc.method, url+tc.path, tc.login, form, tc.header)
			if code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, code, body)
			}
			if n := len(r.events(batch.KindReply)); n != 0 {
				t.Fatalf("a refused request wrote %d replies", n)
			}
		})
	}

	if code, body := request(t, "POST", srv.URL+"/answers", owner, blank, nil); code != http.StatusConflict || !strings.Contains(body, "A1 is left blank") ||
		!strings.Contains(body, ">Yes.</textarea>") || len(r.events(batch.KindReply)) != 0 {
		t.Fatalf("a form with an open question left blank sends nothing and keeps what was written: %d", code)
	}
	code, _ := request(t, "POST", srv.URL+"/answers", owner, form, map[string]string{"Sec-Fetch-Site": "same-origin"})
	rows := r.events(batch.KindReply)
	if code != http.StatusSeeOther || len(rows) != 1 || rows[0].Source != owner || len(rows[0].Answers) != 2 || rows[0].Answers[0].Ask != "A1" {
		t.Fatalf("the owner's whole form is taken as one reply: %d %+v", code, rows)
	}
	_, page = request(t, "GET", srv.URL, owner, nil, nil)
	if !strings.Contains(page, "Nothing waits on you.</p>") || strings.Contains(page, `data-none hidden`) || !strings.Contains(page, `<details class="replied-asks" data-replied><summary>Replied, waiting on the driver <span class="n" data-replied-n>2</span>`) {
		t.Fatal("asks the owner replied to sit folded below, and nothing reads as waiting on them")
	}
	for _, want := range []string{"Replied ", "waiting for the driver&#39;s listener", `<p class="ask-said">Yes.</p>`, "Change your reply",
		`<a class="chip" href="#b1/ask-A1">You replied to A1</a>`, "2 replied, not settled yet"} {
		if !strings.Contains(page, want) {
			t.Fatalf("the page shows the reply and where it is, missing %q", want)
		}
	}
	if strings.Contains(page, "Waits on you: A1") {
		t.Fatal("an ask the owner replied to waits on its driver, on its session's strip too")
	}
	if _, read := request(t, "GET", srv.URL, "", nil, nil); strings.Contains(read, "Yes.") || !strings.Contains(read, "Replied ") {
		t.Fatal("another reader sees that the owner replied, and not their words")
	}
}

// A submission against a question that changed since the page was drawn is
// refused whole, with what was written kept in the page that comes back.
func TestAStaleFormComesBackWithItsWordsKept(t *testing.T) {
	r := replyRig(t)
	srv := httptest.NewServer(writable(r))
	defer srv.Close()
	_, page := request(t, "GET", srv.URL, owner, nil, nil)
	form := formOf(t, page)
	form.Set("rec:b1/A1", "on")
	form.Set("words:b1/A2", "Yes, tonight.")
	_, _, was := get(t, srv.URL+"/decisions")

	r.w.Clock.Sleep(time.Minute)
	if err := r.d.Restate("A2", "it runs next week", ""); err != nil {
		t.Fatal(err)
	}
	code, body := request(t, "POST", srv.URL+"/answers", owner, form, nil)
	if code != http.StatusConflict || len(r.events(batch.KindReply)) != 0 {
		t.Fatalf("a stale form: %d, %d replies", code, len(r.events(batch.KindReply)))
	}
	for _, want := range []string{"A2 was restated at ", "What you wrote is kept below.", ">Yes, tonight.</textarea>", `name="rec:b1/A1" checked`, "data-posted"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in the page that came back", want)
		}
	}

	// The page that came back carries the questions as they stand now.
	again := formOf(t, body)
	again.Set("rec:b1/A1", "on")
	again.Set("words:b1/A2", "Yes, tonight.")
	other := url.Values{}
	maps.Copy(other, again)
	other.Set("scope", "another-batch")
	if code, body := request(t, "POST", srv.URL+"/answers", owner, other, nil); code != http.StatusConflict || !strings.Contains(body, "no answer was written") {
		t.Fatalf("fields outside the tab submitted from are not sent: %d", code)
	}
	if code, _ := request(t, "POST", srv.URL+"/answers", owner, again, nil); code != http.StatusSeeOther {
		t.Fatalf("the fresh form is taken: %d", code)
	}
	_, _, sent := get(t, srv.URL+"/decisions")
	if _, err := r.d.Listen(); err != nil {
		t.Fatal(err)
	}
	_, _, read := get(t, srv.URL+"/decisions")
	if sent == was || read == sent {
		t.Fatal("another open page learns of a reply, and of its listener's take")
	}
}
