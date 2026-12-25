package main

import (
	"encoding/json/v2"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/clikit"

	"github.com/qiushiyan/drive/internal/drive"
	"github.com/qiushiyan/drive/internal/testkit"
)

// contract is a fake world on a fixed clock, under a home of its own, that
// runs drive as a driver does and pins what each command printed.
type contract struct {
	t    *testing.T
	w    *testkit.World
	home string
	app  clikit.App
}

func newContract(t *testing.T) *contract {
	home := fixedHome(t)
	t.Setenv("HOME", home)
	t.Setenv("DRIVE_STATE_DIR", filepath.Join(home, "state"))
	t.Setenv("DRIVE_CONFIG_DIR", filepath.Join(home, "config"))
	w := testkit.New(t)
	w.Root = filepath.Join(home, "world")
	w.Clock = testkit.NewClockAt(time.Date(2026, 10, 23, 1, 0, 0, 0, time.UTC))
	write(t, filepath.Join(home, ".config/tabtype/config.toml"),
		"[[snippets]]\nkey = \"land-pr\"\nexpand = \"Open the PR and see it through code review.\"\n")
	return &contract{t: t, w: w, home: home, app: fake(w)}
}

// joins brings the session in a block into the batch under label, and is the
// view it then stands at; flags go ahead of each command, such as --driver.
func (c *contract) joins(cl *testkit.Claude, label string, flags ...string) string {
	c.t.Helper()
	run := func(args ...string) string {
		code, out, errs := cli(c.app, append(slices.Clone(flags), args...)...)
		if code != 0 {
			c.t.Fatalf("%v: %s", args, errs)
		}
		return out
	}
	run("adopt", cl.Block[len(cl.Block)-6:], "--as", label)
	return view(c.t, run("read", label))
}

// fixedHome is a home whose path is as long on every machine and every
// run: drive clips long lines, and a path of another length would move
// where the clip falls.
func fixedHome(t *testing.T) string {
	t.Helper()
	home := fmt.Sprintf("/tmp/drive-contract-%08x", rand.Uint32())
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	return home
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

var intentID = regexp.MustCompile(`("intent": ?)"([0-9a-f]{8})"`)

// run runs drive and pins its exit status, stdout and stderr as the file
// testdata/contract/NAME.txt, returning stdout. Paths under the temporary
// directories read $HOME and $ROOT, and each intent's random id reads as
// its order in the file, so records of one intent still share an id.
func (c *contract) run(name string, args ...string) string {
	c.t.Helper()
	code, out, errs := cli(c.app, args...)
	intents := map[string]string{}
	clean := func(s string) string {
		s = strings.ReplaceAll(strings.ReplaceAll(s, c.w.Root, "$ROOT"), c.home, "$HOME")
		return intentID.ReplaceAllStringFunc(s, func(m string) string {
			sub := intentID.FindStringSubmatch(m)
			if intents[sub[2]] == "" {
				intents[sub[2]] = fmt.Sprintf("intent-%d", len(intents)+1)
			}
			return sub[1] + `"` + intents[sub[2]] + `"`
		})
	}
	got := fmt.Sprintf("$ drive %s\nexit %d\n--- stdout\n%s--- stderr\n%s", clean(strings.Join(args, " ")), code, clean(out), clean(errs))
	pinContract(c.t, name, got)
	return out
}

// view is the view a read, wait or status output names.
func view(t *testing.T, out string) string {
	t.Helper()
	m := viewForm.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no view in %q", out)
	}
	return m[1]
}

func pinContract(t *testing.T, name, got string) {
	t.Helper()
	file := filepath.Join("testdata", "contract", name+".txt")
	if os.Getenv("DRIVE_CONTRACT_UPDATE") == "1" {
		write(t, file, got)
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Errorf("%s has no pinned output (DRIVE_CONTRACT_UPDATE=1 writes it):\n%s", name, got)
		return
	}
	if string(want) != got {
		t.Errorf("%s differs from %s; a driver reads this, so the drive-session skill changes in step (DRIVE_CONTRACT_UPDATE=1 rewrites it):\n--- want\n%s\n--- got\n%s", name, file, want, got)
	}
}

// What a driver reads, byte for byte: every command the drive-session skill
// teaches, and each command's refusals and failures, against the fake world
// on a fixed clock. A file under testdata/contract that changes changes what
// a driver reads, so the skill changes in the same pass.
func TestContracts(t *testing.T) {
	c := newContract(t)
	work := filepath.Join(c.w.Root, "work")
	t1 := c.w.Add("T1")
	t1.Busy("onboard")
	t1.Done("analysis: the pool drains in two steps")
	t2 := c.w.Add("T2")
	t2.Busy("land it")
	t2.Ask("pnpm install")
	block := func(cl *testkit.Claude) string { return cl.Block[len(cl.Block)-6:] }

	c.run("batch-new", "batch", "new", "b1", "--tz", "Europe/London")
	c.run("batch", "batch")
	c.run("read-block-prompts", "read", block(t1), "--prompts", "10")
	v1 := view(t, c.run("read-block", "read", block(t1)))
	c.run("send-without-view", "send", block(t1), "go")
	c.run("send-two-steps", "send", v1, "go", "--file", filepath.Join(c.home, "nope.md"))
	c.run("send-outside", "send", v1, "--snippet", "land-pr", "D3 waits for me.")
	c.run("send-as", "send", v1, "--as", "T1", "--snippet", "land-pr", "D3 waits for me.")
	c.run("adopt-without-label", "adopt", block(t1))
	c.run("adopt", "adopt", block(t1), "--as", "T1", "--goal", "Make the pool drain in one step.")
	c.run("adopt-again", "adopt", "T1")
	v1 = view(t, c.run("read-adopted", "read", "T1"))
	c.run("send-first-snippet", "send", v1, "--snippet", "land-pr", "D3 waits for me.")
	c.run("wait", "wait", "T1")
	c.run("wait-json", "wait", "T1", "--json")
	c.run("read-label", "read", "T1")
	c.run("read-json", "read", "T1", "--json")
	c.run("read-user", "read", "T1", "--user")
	c.run("read-screen", "read", "T1", "--screen")
	c.run("send-stale-view", "send", "T1@00000000", "go")

	c.run("adopt-prompt", "adopt", block(t2), "--as", "T2")
	v2 := view(t, c.run("read-pending", "read", "T2", "--pending"))
	c.run("respond-unknown-action", "respond", v2, "yes")
	c.run("respond-approve", "respond", v2, "approve")
	c.run("status-no-goal", "status", "--quick")
	c.run("record-goal", "record", "goal", "T1", "Make the pool drain in one step, so a release never waits on it.")
	c.run("record-goal-unknown", "record", "goal", "T9", "Never in the batch.")
	c.run("status", "status", "--quick")
	c.run("status-json", "status", "--quick", "--json")

	c.run("record-grant", "record", "grant", "--source", `"you can merge on my behalf" (02:08)`, "--scope", "merge this batch's PRs")
	c.run("record-grant-without-scope", "record", "grant", "--source", "go ahead")
	c.run("record-ask", "record", "ask", "T1", "--question", "Take the lab host down?", "--recommendation", "yes, after the read", "--if-unanswered", "it keeps running")
	c.run("record-ask-batch", "record", "ask", "-", "--question", "Release tonight?", "--if-unanswered", "it waits")
	c.run("record-answer", "record", "answer", "A1", "--source", "yes", "--took", "amended", "--explained")
	c.run("record-answer-unknown-took", "record", "answer", "A2", "--source", "no", "--took", "maybe")
	c.run("record-answer-step-batch-ask", "record", "answer", "A2", "--source", "no", "--took", "recommended", "go on")
	c.run("record-answer-step-answered", "record", "answer", "A1", "--source", "yes", "--took", "amended", "go on")
	// The owner's words given as the answer's last words would be its step: refused before anything is sent.
	c.run("record-answer-without-source", "record", "answer", "A2", "--took", "recommended", "Qiushi 11:54 GMT: yes, go on")
	c.run("record-answer-blank-source", "record", "answer", "A2", "--source", "   ", "--took", "recommended", "go on")
	c.run("record-note", "record", "note", "plan: T1 land-pr; T2 approve and build")
	c.run("record-note-session", "record", "note", "--session", "T2", "told the user")

	v1 = view(t, c.run("read-label-again", "read", "T1"))
	c.run("park-unended", "park", v1, "design checkpoint")
	c.run("park-until-bad", "park", v1, "--until", "Friday", "design checkpoint")
	c.run("park", "park", v1, "--until", "2026-10-24 09:00", "design checkpoint")
	c.run("status-parked", "status", "--quick")
	c.run("watch-due", "watch", "--due")
	c.run("watch-session", "watch", "T1")
	c.run("watch-sleep", "watch", "--sleep", "300", "veto")
	c.run("timer", "timer", "300", "veto")
	c.run("snippet", "snippet", "land-pr", work, "D3", "waits")
	c.run("snippets", "snippets", work)
	c.run("snippet-unknown", "snippet", "nope", work)
	c.run("open-goal-empty", "open", "J1", "--dir", work, "--goal", " ", "Review the spec in docs/spec.md")
	c.run("open", "open", "J1", "--dir", work, "--goal", "Check docs/spec.md against the code it describes.", "Review the spec in docs/spec.md")
	c.run("open-label-taken", "open", "J1", "--dir", work, "again")
	t1.Write(map[string]any{"type": "attachment", "gitBranch": "pool-drain"}, map[string]any{"type": "attachment", "gitBranch": "pool-drain-spike"})
	v1 = view(t, c.run("read-label-parked", "read", "T1"))
	c.run("cleanup-open", "cleanup", "T1")
	c.run("close", "close", v1)
	c.run("read-closed", "read", "T1")
	c.run("cleanup-session", "cleanup", "T1")
	c.run("cleanup", "cleanup")

	c.run("log", "log")
	c.run("log-since", "log", "--since", "2026-10-23 09:02")
	c.run("log-json", "log", "--json")
	c.run("metrics", "metrics")
	c.run("metrics-json", "metrics", "--json")
	c.run("batch-new-second", "batch", "new", "b2")
	c.run("batch-list", "batch", "list")
	c.run("log-other-batch-after", "log", "--batch", "b1", "--since", "2026-10-23 09:03")
	c.run("log-other-batch-before", "--batch", "b1", "log", "--since", "2026-10-23 09:03")
	c.run("batch-use", "batch", "use", "b1")
	c.run("batch-use-unknown", "batch", "use", "nope")
	// A refusal changes nothing: a batch whose name is taken starts no Rex session.
	c.run("batch-new-taken-name", "batch", "new", "b2", "--rex-session", "fresh")
	c.run("send-dash-line", "send", "J1@00000000", "- a dash line")
	c.run("send-dash-line-after-dashes", "send", "J1@00000000", "--", "- a dash line")
	c.run("unknown-command", "frobnicate")
	c.run("bare")
}

// Each --json page's JSON section names every key the command prints, so
// the page an agent parses it from cannot fall behind the shape.
func TestTheJSONIsDescribed(t *testing.T) {
	c := newContract(t)
	t1 := c.w.Add("T1")
	t1.Busy("onboard")
	t1.Done("analysis")
	cli(c.app, "batch", "new", "b1", "--tz", "Europe/London")
	cli(c.app, "send", c.joins(t1, "T1"), "go")
	cli(c.app, "record", "ask", "T1", "--question", "q", "--recommendation", "r", "--if-unanswered", "u")
	cli(c.app, "record", "grant", "--source", "s", "--scope", "x")
	// An open on a model and at an effort level of its own records both.
	if code, _, errs := cli(c.app, "open", "J1", "--dir", t1.Cwd, "--model", "fable", "--effort", "xhigh", "review it"); code != 0 {
		t.Fatalf("open: %s", errs)
	}
	for _, args := range [][]string{{"status", "--quick"}, {"read", "T1"}, {"wait", "T1"}, {"log"}, {"metrics"}} {
		_, out, errs := cli(c.app, append(args, "--json")...)
		var doc any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("%v --json: %v\n%s%s", args, err, out, errs)
		}
		_, page, _ := cli(c.app, args[0], "--help")
		_, section, ok := strings.Cut(page, "\nJSON:\n")
		section, _, _ = strings.Cut(section, "\n\n")
		if !ok {
			t.Fatalf("drive %s --help has no JSON section", args[0])
		}
		for _, key := range keys(doc) {
			if !regexp.MustCompile(`\b` + key + `\b`).MatchString(section) {
				t.Errorf("drive %s --help's JSON section does not name %q:\n%s", args[0], key, section)
			}
		}
	}
}

// keys are every key a JSON document holds, at any depth, but for the
// counts whose keys are data: took, by_key, refusals, wakes_by_why.
func keys(doc any) []string {
	var out []string
	switch d := doc.(type) {
	case map[string]any:
		for k, v := range d {
			out = append(out, k)
			if k != "took" && k != "by_key" && k != "refusals" && k != "wakes_by_why" {
				out = append(out, keys(v)...)
			}
		}
	case []any:
		for _, v := range d {
			out = append(out, keys(v)...)
		}
	}
	return out
}

// Drivers that share a machine each drive a batch of their own: one's start
// touches no other's, a command that names no driver is refused with the
// command again for each, and a chat driver's batch starts before the owner
// has written its webhook.
func TestContractDrivers(t *testing.T) {
	c := newContract(t)
	write(t, filepath.Join(c.home, "config", "webhooks", "session-driver"), "URL=http://127.0.0.1:9/unused\nAUTH=Bearer x\n")
	on := c.w.Add("ON")
	on.Busy("onboard")
	on.Done("eight decisions for you")

	c.run("drivers-watch-due-all-none", "watch", "--due-all")
	c.run("drivers-batch-new", "batch", "new", "2026-10-27", "--webhook", "session-driver", "--tz", "Europe/London")
	c.run("drivers-read-block", "--driver", "session-driver", "read", on.Block[len(on.Block)-6:])
	c.run("drivers-send", "--driver", "session-driver", "send", c.joins(on, "ON", "--driver", "session-driver"), "go on")
	c.run("drivers-batch-new-webhook-pending", "batch", "new", "itell-2026-10-28", "--webhook", "itell", "--tz", "Europe/London")
	c.run("drivers-status-no-driver", "status", "--quick")
	c.run("drivers-status-itell", "--driver", "itell", "status", "--quick")
	v := view(t, c.run("drivers-read-other-drivers", "--driver", "itell", "read", on.Block[len(on.Block)-6:]))
	c.run("drivers-send-other-drivers", "--driver", "itell", "send", v, "go on")
	c.run("drivers-adopt-other-drivers", "--driver", "itell", "adopt", on.Block[len(on.Block)-6:], "--as", "I1")
	c.run("drivers-batch-other-driver", "--driver", "itell", "--batch", "2026-10-27", "log")
	c.run("drivers-batch-list", "batch", "list")
	c.run("drivers-batch-end", "batch", "end", "--driver", "itell")
	c.run("drivers-status-ended", "--driver", "itell", "status", "--quick")
	c.run("drivers-batch-session-driver", "--driver", "session-driver", "batch")
	c.run("drivers-batch-list-after-end", "batch", "list")
	c.run("drivers-watch-due-all", "watch", "--due-all")
	c.run("drivers-record-ask", "--driver", "session-driver", "record", "ask", "ON", "--question", "Go on?", "--recommendation", "yes", "--if-unanswered", "it waits")
	c.run("drivers-answer-with-step", "--driver", "session-driver", "record", "answer", "A1", "--source", "yes", "--took", "recommended", "--", "Go on, as you recommend.")
	c.run("drivers-record-ask-again", "--driver", "session-driver", "record", "ask", "ON", "--question", "Release tonight?", "--recommendation", "yes", "--if-unanswered", "it waits")
	on.Busy("the release notes")
	c.run("drivers-answer-with-step-working", "--driver", "session-driver", "record", "answer", "A2", "--source", "Qiushi in chat: yes, tonight", "--took", "recommended", "Release tonight.")
}

// A step a rejected login answers exits 4 and prints the relaunch.
func TestContractLoginRejected(t *testing.T) {
	c := newContract(t)
	write(t, filepath.Join(c.home, ".claude-accounts", "other@example.com", "sessions", ".keep"), "")
	t4 := c.w.Add("T4")
	t4.Busy("onboard")
	t4.Done("analysis")
	t4.Reply = func(cl *testkit.Claude, _ string) {
		cl.Fail("authentication_failed", "Login expired · Please run /login")
		cl.Set("blocked", "auth", "Login expired · Please run /login")
	}
	c.run("login-batch-new", "batch", "new", "b4")
	c.run("login-read", "read", t4.Block[len(t4.Block)-6:])
	c.run("login-send", "send", c.joins(t4, "T4"), "go")
	c.run("login-read-after", "read", "T4")
}

// A Rex restart, as on 10-29: the owner stops every wake first, the restart
// ends every block and the batch's Rex session, a command meets the server
// down, and each session is gone with the one open that brings it back
// under its label, a parked one parked still.
func TestContractRexRestart(t *testing.T) {
	c := newContract(t)
	write(t, filepath.Join(c.home, "config", "webhooks", "session-driver"), "URL=http://127.0.0.1:9/unused\nAUTH=Bearer x\n")
	work := filepath.Join(c.w.Root, "work")
	s1 := c.w.Add("S1")
	s1.Busy("onboard")
	s1.Done("analysis")
	s1.Reply = func(*testkit.Claude, string) {} // the step runs on
	s2 := c.w.Add("S2")
	s2.Busy("onboard")
	s2.Done("analysis")
	as := func(args ...string) []string { return append([]string{"--driver", "session-driver"}, args...) }

	c.run("restart-batch-new", "batch", "new", "2026-10-28", "--webhook", "session-driver", "--rex-session", "work", "--tz", "Europe/London")
	c.run("restart-read-s1", as("read", s1.Block[len(s1.Block)-6:])...)
	cli(c.app, as("send", c.joins(s1, "S1", "--driver", "session-driver"), "build it")...)
	cli(c.app, as("send", c.joins(s2, "S2", "--driver", "session-driver"), "write the design")...)
	_, out, _ := cli(c.app, as("read", "S2")...)
	cli(c.app, as("record", "ask", "S2", "--question", "Take D2 as the design recommends?", "--if-unanswered", "S2 stays parked")...)
	cli(c.app, as("park", view(t, out), "waits for the owner's call on D2")...)
	c.run("restart-stop-all", "watch", "--stop-all")

	c.w.Restart()
	c.w.Down = 1
	c.run("restart-status-server-down", as("status", "--quick")...)
	c.run("restart-wait-gone", as("wait", "S1")...)
	c.run("restart-status-gone", as("status", "--quick")...)
	c.run("restart-status-gone-json", as("status", "--quick", "--json")...)
	c.run("restart-read-gone", as("read", "S2")...)
	c.run("restart-watch-due-gone", as("watch", "--due")...)
	c.run("restart-open-parked", as("open", "S2", "--dir", work, "--resume", s2.SID, "--account", "acct@example.com")...)
	c.run("restart-open", as("open", "S1", "--dir", work, "--resume", s1.SID, "--account", "acct@example.com")...)
	c.run("restart-status-after", as("status", "--quick")...)
}

// A session opened at an effort level of its own, as the owner now and then
// asks of a review: a level Claude Code does not take is a usage error that
// opens nothing, the session launches at the level given, and the open that
// brings it back once it is gone names the level again.
func TestContractOpenEffort(t *testing.T) {
	c := newContract(t)
	work := filepath.Join(c.w.Root, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	var opened []*testkit.Claude
	c.w.OnOpen = func(cl *testkit.Claude) { opened = append(opened, cl) }
	cli(c.app, "batch", "new", "b8", "--tz", "Europe/London")

	c.run("effort-open-unknown", "open", "sr-9531", "--dir", work, "--effort", "highest", "/strategic-review 9531")
	if len(opened) != 0 {
		t.Fatalf("a level claude --effort does not take opens nothing: %d opened", len(opened))
	}
	c.run("effort-open", "open", "sr-9531", "--dir", work, "--effort", "xhigh", "--goal", "Review pull request 9531 before it merges.", "/strategic-review 9531")
	if len(opened) != 1 || opened[0].Effort != "xhigh" {
		t.Fatalf("the session launches at xhigh: %+v", opened)
	}
	c.w.Restart()
	c.run("effort-read-gone", "read", "sr-9531")
}

// A close can take its cleanup along, in one command.
func TestContractCloseCleanup(t *testing.T) {
	c := newContract(t)
	s := c.w.Add("C1")
	s.Busy("land it")
	s.Done("Merged.")
	s.Write(map[string]any{"type": "attachment", "gitBranch": "pool-drain"})
	cli(c.app, "batch", "new", "b5")
	cli(c.app, "send", c.joins(s, "C1"), "recap")
	_, out, _ := cli(c.app, "read", "C1")
	c.run("close-cleanup", "close", view(t, out), "--cleanup")
}

// What the owner does by hand a close follows: a line left in an input box
// goes with the block, and a session whose tab the owner closed is put on
// record closed by its label, as it has no view.
func TestContractCloseAfterTheOwner(t *testing.T) {
	c := newContract(t)
	typed, closed := c.w.Add("C1"), c.w.Add("C2")
	for _, s := range []*testkit.Claude{typed, closed} {
		s.Busy("land it")
		s.Done("Merged.")
	}
	cli(c.app, "batch", "new", "b6")
	for _, s := range []*testkit.Claude{typed, closed} {
		cli(c.app, "send", c.joins(s, s.Label), "recap")
	}
	typed.Edit(func(c *testkit.Claude) { c.Input = "h" })
	_, out, _ := cli(c.app, "read", "C1")
	c.run("close-unsent-line", "close", view(t, out))

	if err := c.w.Close(closed.Block); err != nil { // the owner closes its tab
		t.Fatal(err)
	}
	c.run("close-read-gone", "read", "C2")
	c.run("close-gone", "close", "C2")
	c.run("close-gone-again", "close", "C2")
}

// An ask that replaces another records it moot in the same write, an ask
// whose session closed after it gets a "since" line with what to run, and
// a restatement stands it again from then.
func TestContractAsksOvertaken(t *testing.T) {
	c := newContract(t)
	s := c.w.Add("S1")
	s.Busy("land it")
	s.Done("Merged. The production repair waits for the owner.")
	cli(c.app, "batch", "new", "b8")
	cli(c.app, "send", c.joins(s, "S1"), "recap")
	cli(c.app, "record", "ask", "S1", "--question", "Finish the reply before web search?", "--recommendation", "yes", "--if-unanswered", "the merge waits")
	c.run("record-ask-replaces", "record", "ask", "S1", "--question", "Stop the reply at once for web search?", "--recommendation", "yes", "--if-unanswered", "the merge waits", "--replaces", "A1")
	c.run("record-ask-replaces-settled", "record", "ask", "S1", "--question", "Again?", "--if-unanswered", "it waits", "--replaces", "A1")
	c.run("record-ask-replaces-unknown", "record", "ask", "S1", "--question", "Again?", "--if-unanswered", "it waits", "--replaces", "A7")
	c.w.Clock.Sleep(time.Hour)
	_, out, _ := cli(c.app, "read", "S1")
	cli(c.app, "close", view(t, out))
	c.run("status-ask-overtaken", "status", "--quick")
	c.run("status-ask-overtaken-json", "status", "--quick", "--json")
	c.w.Clock.Sleep(time.Minute)
	c.run("record-restate", "record", "restate", "A2", "--if-unanswered", "The repair script is built; the production run waits for your word.")
	c.run("record-restate-settled", "record", "restate", "A1", "--if-unanswered", "it waits")
	c.run("status-ask-restated", "status", "--quick")
	c.run("log-asks", "log")
	cli(c.app, "record", "ask", "-", "--question", "Release today?", "--recommendation", "Wait for the checks.", "--if-unanswered", "Testing continues.")
	c.run("brief", "brief")
	c.run("brief-new", "brief", "A3")
	c.run("brief-replaced", "brief", "A1")
}

// A snippet whose one line starts a skill that runs only when typed, sent
// with words after it, as the skill's planlab page teaches the closeout: the
// line is typed and the words attached.
func TestContractSnippetOfATypedOnlyCommand(t *testing.T) {
	c := newContract(t)
	s := c.w.Add("S1")
	s.Busy("land it")
	s.Done("Merged and deployed.")
	s.Skill("pl-loopy-handoff-distill", true)
	write(t, filepath.Join(s.Cwd, ".tabtype.local.toml"), "[[snippets]]\nkey = \"closeout\"\nexpand = \"/pl-loopy-handoff-distill merged and deployed\"\n")
	cli(c.app, "batch", "new", "b7")
	cli(c.app, "send", c.joins(s, "S1"), "recap")
	_, out, _ := cli(c.app, "read", "S1")
	c.run("send-snippet-typed-only", "send", view(t, out), "--snippet", "closeout", "--hold", "planlab-main", "The merged record has no marker for its owed read: add one in a docs pull request.")
}

// A hold only a background job keeps, as on 2026-11-09, when a release step
// also started an eval: the send it refuses names the free, the free hands
// the hold back and prints the waiter's step, status reads it free, and a
// free of a hold nothing holds, or one its holder's turn needs, says so.
func TestContractFree(t *testing.T) {
	c := newContract(t)
	write(t, filepath.Join(c.home, "config", "webhooks", "session-driver"), "URL=http://127.0.0.1:9/unused\nAUTH=Bearer x\n")
	s2 := c.w.Add("S2")
	s2.Busy("onboard")
	s2.Done("analysis")
	s2.Reply = func(cl *testkit.Claude, _ string) {
		cl.Job("uv run eval --suite search")
		cl.Done("Released. The eval runs on in the background.")
	}
	s1 := c.w.Add("S1")
	s1.Busy("onboard")
	s1.Done("analysis")
	as := func(args ...string) []string { return append([]string{"--driver", "session-driver"}, args...) }
	read := func(ref string) string {
		t.Helper()
		_, out, _ := cli(c.app, as("read", ref)...)
		return view(t, out)
	}

	cli(c.app, "batch", "new", "2026-11-09", "--webhook", "session-driver", "--tz", "Europe/London")
	cli(c.app, as("send", c.joins(s2, "S2", "--driver", "session-driver"), "--hold", "release", "release, then start the eval")...)
	cli(c.app, as("send", c.joins(s1, "S1", "--driver", "session-driver"), "fold the review's findings")...)
	c.run("free-send-refused", as("send", read("S1"), "--hold", "release", "merge when ready")...)
	cli(c.app, as("park", read("S1"), "waits for release, held by S2")...)
	c.run("free", as("free", "release", "S2 released; the job it left is its eval, which releases nothing")...)
	c.run("free-status", as("status", "--quick")...)
	c.run("free-again", as("free", "release", "checking it is free")...)
	c.run("free-unnamed", as("free", "relase", "checking it is free")...)
	s1.Reply = func(*testkit.Claude, string) {} // the merge runs on
	cli(c.app, as("send", read("S1"), "--hold", "release", "merge when ready")...)
	c.run("free-refused", as("free", "release", "S1 should be done by now")...)
	c.run("free-log", as("log")...)
}

// A driver's reads tell drive its run heard the wake, since a run with nothing to
// do leaves no other trace, and the machine's watchdog is no driver's.
func TestAReadIsHeardAndTheWatchdogIsNot(t *testing.T) {
	for _, args := range [][]string{{"status", "--quick"}, {"read", "ON"}, {"log"}, {"metrics"}, {"batch"}, {"watch", "ON"}, {"watch", "--due"}, {"free", "release", "checking it is free"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			c := newContract(t)
			write(t, filepath.Join(c.home, "config", "webhooks", "session-driver"), "URL=http://127.0.0.1:9/unused\nAUTH=Bearer x\n")
			on := c.w.Add("ON")
			on.Busy("onboard")
			on.Done("analysis")
			cli(c.app, "batch", "new", "b6", "--webhook", "session-driver")
			cli(c.app, "--driver", "session-driver", "send", c.joins(on, "ON", "--driver", "session-driver"), "go")
			c.w.Clock.Sleep(2 * time.Minute)
			base := seenIn(t, c)
			if code, _, errs := cli(c.app, append([]string{"--driver", "session-driver"}, args...)...); code != 0 {
				t.Fatalf("%v: %s", args, errs)
			}
			if seenIn(t, c) != base+1 {
				t.Fatalf("%v left no trace", args)
			}
			c.w.Clock.Sleep(2 * time.Minute)
			base = seenIn(t, c)
			if code, _, errs := cli(c.app, "watch", "--due-all"); code != 0 {
				t.Fatal(errs)
			}
			if seenIn(t, c) != base {
				t.Fatal("the watchdog runs when no driver does, so it proves none is running")
			}
		})
	}
}

// seenIn counts the batch's seen events straight from its log, since reading it
// through drive would add one.
func seenIn(t *testing.T, c *contract) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(c.home, "state", "batches", "b6", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), `"kind":"seen"`)
}

// What a Claude Code driver reads: a session driving nothing beside a chat
// driver is told to start its own batch, its batch new registers it, and its
// listener prints what a timer and a woken session left for it.
func TestContractSessionDriver(t *testing.T) {
	c := newContract(t)
	write(t, filepath.Join(c.home, "config", "webhooks", "session-driver"), "URL=http://127.0.0.1:9/unused\nAUTH=Bearer x\n")
	c.run("session-bot-batch-new", "batch", "new", "2026-10-27", "--webhook", "session-driver", "--tz", "Europe/London")
	drv := c.w.Add("driver")
	drv.Busy("drive windows 1 and 2")
	drv.Done("plan posted")
	t1 := c.w.Add("T1")
	t1.Busy("onboard")
	t1.Done("analysis: the pool drains in two steps")
	c.app = fakeAs(c.w, drive.Caller{SID: drv.SID, Block: drv.Block, Config: drv.Config})

	c.run("session-status-driving-nothing", "status", "--quick")
	c.run("session-batch-new", "batch", "new", "night", "--tz", "Europe/London")
	c.run("session-read-block", "read", t1.Block[len(t1.Block)-6:])
	c.run("session-adopt", "adopt", t1.Block[len(t1.Block)-6:], "--as", "T1", "--goal", "Drain the pool in one step.")
	v := view(t, c.run("session-read-adopted", "read", "T1"))
	c.run("session-send", "send", v, "go on")
	c.run("session-timer", "timer", "1", "veto")
	c.run("session-ring", "--batch", "night", "ring", "1", "--", "veto")
	c.run("session-notify", "--batch", "night", "notify", "T1")
	c.run("session-status-unheard", "status", "--quick")
	c.run("session-status-stage", "status")
	c.run("session-status-stage-json", "status", "--json")
	c.run("session-listen", "listen")
	c.run("session-yield", "yield", "T1", "asking it some questions before its consult")
	c.run("session-yield-again", "yield", "T1", "still")
	t1.Busy("why two steps and not one?")
	t1.Done("One would hold the lock through the drain.")
	c.run("session-read-yielded", "read", "T1")
	c.run("session-read-yielded-json", "read", "T1", "--json")
	c.run("session-send-yielded", "send", view(t, c.run("session-read-yielded-view", "read", "T1")), "consult-design")
	c.run("session-status-yielded", "status", "--quick")
	c.run("session-adopt-back", "adopt", "T1")
	t1.Busy("ok, two steps")
	t1.Done("Two it is.")
	c.run("session-log", "log")
}

// A Codex session as a driver reads it: opened through astra, its read and
// status, as text and as JSON, naming codex; and an unknown CLI is an
// argument error that opens nothing (review r1, F20).
func TestContractCodex(t *testing.T) {
	c := newContract(t)
	work := filepath.Join(c.w.Root, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	var opened []*testkit.Claude
	c.w.OnOpen = func(cl *testkit.Claude) { opened = append(opened, cl) }
	cli(c.app, "batch", "new", "b9", "--tz", "Europe/London")

	c.run("codex-open-unknown-cli", "open", "review", "--cli", "codexx", "--dir", work, "Review it.")
	if len(opened) != 0 {
		t.Fatalf("an unknown CLI opens nothing: %d opened", len(opened))
	}
	c.run("codex-open", "open", "review", "--cli", "codex", "--dir", work, "--goal", "Review the clone path.", "Review the clone path.")
	c.run("codex-read", "read", "review")
	c.run("codex-read-json", "read", "review", "--json")
	c.run("codex-status", "status", "--quick")
	c.run("codex-status-json", "status", "--quick", "--json")
}

// The driver's compaction hook asks by conversation id: a helper started in
// the driver's pane carries its block, so only the id tells the two apart.
func TestBatchCurrentAnswersForTheDrivingConversationAlone(t *testing.T) {
	c := newContract(t)
	drv := c.w.Add("driver")
	c.app = fakeAs(c.w, drive.Caller{SID: drv.SID, Block: drv.Block, Config: drv.Config})
	if code, _, errs := cli(c.app, "batch", "new", "night"); code != 0 {
		t.Fatal(errs)
	}
	t1 := c.w.Add("T1")
	t1.Prompt("build it")
	t1.Done("built")
	if code, _, errs := cli(c.app, "adopt", t1.Block, "--as", "T1"); code != 0 {
		t.Fatal(errs)
	}
	c.app = fakeAs(c.w, drive.Caller{SID: "helper", Block: drv.Block, Config: drv.Config})
	check := func(sid, want string) {
		t.Helper()
		if code, out, errs := cli(c.app, "batch", "current", "--session", sid); code != 0 || out != want || errs != "" {
			t.Fatalf("lookup of %s wants %q, got exit %d, %q, %q", sid, want, code, out, errs)
		}
	}
	check(drv.SID, "night\n")
	check(t1.SID, "")   // driven, not driving
	check("helper", "") // in the driver's pane
	if code, _, _ := cli(c.app, "batch", "current", "--session", drv.SID, "--block", drv.Block); code != 2 {
		t.Fatalf("both ways to name the driver is a usage error, got exit %d", code)
	}

	// A record that cannot be read is no answer of "not a driver".
	log := filepath.Join(os.Getenv("DRIVE_STATE_DIR"), "batches", "night", "events.jsonl")
	if err := os.Rename(log, log+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(log, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := cli(c.app, "batch", "current", "--session", drv.SID); code == 0 || out != "" {
		t.Fatalf("an unreadable batch must not read as none, got exit %d, %q", code, out)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(log+".away", log); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := cli(c.app, "--batch", "night", "batch", "end"); code != 0 {
		t.Fatal(errs)
	}
	check(drv.SID, "") // its batch is over
}

func TestBatchCurrentFollowsTheDriverConversation(t *testing.T) {
	c := newContract(t)
	drv := c.w.Add("driver")
	c.app = fakeAs(c.w, drive.Caller{SID: drv.SID, Block: drv.Block, Config: drv.Config})
	if code, _, errs := cli(c.app, "batch", "new", "night"); code != 0 {
		t.Fatal(errs)
	}
	c.app = fake(c.w) // Rex runs the shortcut outside the driver.
	check := func(block, want string) {
		t.Helper()
		if code, out, errs := cli(c.app, "batch", "current", "--block", block); code != 0 || out != want || errs != "" {
			t.Fatalf("lookup of %s wants %q, got exit %d, %q, %q", block, want, code, out, errs)
		}
	}
	check(drv.Block, "night\n")
	check("block:00000000-0000-0000-0000-000000000000", "")
	cx := c.w.AddCodex("worker")
	cx.Busy("investigate")
	cx.Untellable = true
	check(cx.Block, "")
	c.w.Restore()
	check(drv.Block, "") // plain shell in the registered block
	c.w.BackInBlock(drv.Block)
	other := c.w.Add("reopened")
	drv.SID, other.SID = other.SID, drv.SID
	check(drv.Block, "") // reused by another conversation
	check(other.Block, "night\n")
	if code, _, errs := cli(c.app, "--batch", "night", "batch", "end"); code != 0 {
		t.Fatal(errs)
	}
	check(other.Block, "")
}
