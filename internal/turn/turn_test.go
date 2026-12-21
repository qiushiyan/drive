package turn

import (
	"reflect"
	"strings"
	"testing"
)

func read(t *testing.T, rows ...string) Frontier {
	t.Helper()
	f, err := Read(strings.NewReader(strings.Join(rows, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

const (
	prompt  = `{"type":"user","uuid":"p1","timestamp":"2026-10-21T09:43:30Z","message":{"role":"user","content":"Read /x/T4-brief.md and do what it asks."}}`
	expired = `{"type":"assistant","uuid":"a1","timestamp":"2026-10-21T09:43:37Z","isApiErrorMessage":true,"error":"authentication_failed","message":{"role":"assistant","content":[{"type":"text","text":"Login expired · Please run /login"}]}}`
	reply   = `{"type":"assistant","uuid":"a2","timestamp":"2026-10-21T10:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"Design ready."}]}}`
)

// A tool's output can hold bytes that are not UTF-8, half a surrogate pair or
// a name given twice, and its row still reads.
func TestARowReadsWhateverAToolPrinted(t *testing.T) {
	f := read(t, prompt, `{"type":"assistant","uuid":"a2","timestamp":"2026-10-21T10:00:00Z","toolUseResult":{"out":"`+"\xff"+`","out":1},"message":{"role":"assistant","content":[{"type":"text","text":"Design ready \ud83d"}]}}`)
	if f.Reply == nil || f.Reply.Text != "Design ready \uFFFD" {
		t.Fatalf("%+v", f.Reply)
	}
}

// A block whose field has a type this reader does not know costs no other one.
func TestABlockOfAnotherShapeCostsNoOther(t *testing.T) {
	f := read(t, prompt, `{"type":"assistant","uuid":"a2","timestamp":"2026-10-21T10:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":{"parts":[]}},{"type":"text","text":"Design ready."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}`)
	if f.Reply == nil || f.Reply.Text != "Design ready." || f.Pending == nil || f.Pending.Input != "ls" {
		t.Fatalf("reply %+v, pending %+v", f.Reply, f.Pending)
	}
}

func TestLoginExpiredIsAnErrorAfterThePrompt(t *testing.T) {
	f := read(t, prompt, expired)
	if f.Error == nil || f.Error.Kind != "authentication_failed" || f.Error.Text != "Login expired · Please run /login" {
		t.Fatalf("error: %+v", f.Error)
	}
	if f.Reply != nil {
		t.Fatalf("an API error is not a reply: %+v", f.Reply)
	}
	// A later prompt clears it: a recovered session is not poisoned by its history.
	f = read(t, prompt, expired, `{"type":"user","uuid":"p2","timestamp":"2026-10-21T10:20:00Z","message":{"role":"user","content":"again"}}`)
	if f.Error != nil {
		t.Fatalf("an error before the newest prompt is history: %+v", f.Error)
	}
}

// An account's usage limit is a rate_limit error that names when it lifts,
// as Claude Code 2.1.316 writes it; a rate limit that names none is a
// moment's, and says nothing of the account.
func TestAUsageLimitSaysWhenItLifts(t *testing.T) {
	limit := `{"type":"assistant","uuid":"a1","timestamp":"2026-11-04T11:16:36.249Z","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"You've hit your weekly limit · resets Nov 5 at 5pm (Europe/London)"}]},"apiError":"usage_limit_reached","apiErrorParams":{"rate_limit_info":{"status":"rejected","resetsAt":1793898000,"rateLimitType":"seven_day"}},"error":"rate_limit","isApiErrorMessage":true,"apiErrorStatus":429}`
	f := read(t, prompt, limit)
	if f.Error == nil || f.Error.Kind != "rate_limit" || !f.Error.Limit || f.Error.Resets.Unix() != 1793898000 {
		t.Fatalf("the account's limit, until it resets: %+v", f.Error)
	}
	moment := `{"type":"assistant","uuid":"a1","timestamp":"2026-11-04T11:16:36Z","message":{"role":"assistant","content":[{"type":"text","text":"API Error: Request rejected (429)"}]},"error":"rate_limit","isApiErrorMessage":true}`
	if f := read(t, prompt, moment); f.Error == nil || f.Error.Limit || !f.Error.Resets.IsZero() {
		t.Fatalf("a moment's rate limit is no account's limit: %+v", f.Error)
	}
}

// A slash command typed while busy: enqueue with no content, dequeue, then
// the command markup (seen in a real transcript eight minutes apart).
func TestQueuedSlashCommandHasNoText(t *testing.T) {
	enqueue := `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-21T12:32:15Z"}`
	f := read(t, prompt, enqueue)
	if f.Queued == nil || f.Queued.Known || !f.Queued.Queued {
		t.Fatalf("queued without text: %+v", f.Queued)
	}
	if f.Newest() != f.Queued || f.Answered() {
		t.Fatal("the queued command is the newest prompt and is not answered")
	}
	taken := `{"type":"user","uuid":"p3","timestamp":"2026-10-21T12:40:30Z","message":{"role":"user","content":"<command-message>write-spec</command-message>\n<command-name>/write-spec</command-name>\n<command-args>Write the answers in.</command-args>"}}`
	f = read(t, prompt, enqueue, `{"type":"queue-operation","operation":"dequeue","timestamp":"2026-10-21T12:40:30Z"}`, taken)
	if f.Queued != nil || f.Newest().Text != "/write-spec Write the answers in." {
		t.Fatalf("taken as typed: %+v %+v", f.Queued, f.Newest())
	}
}

// The queue holds as many lines as were typed while the session worked, and
// each dequeue takes one: a probe session on 2.1.308 queued a line, then
// /compact, and ran them in that order, one turn each.
func TestTheQueueHoldsSeveralPrompts(t *testing.T) {
	rows := []string{
		`{"type":"user","message":{"role":"user","content":"Write about 500 words on the history of lighthouses, no tools."},"uuid":"q0","timestamp":"2026-10-22T15:52:28.503Z","origin":{"kind":"human"},"promptSource":"typed"}`,
		`{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-22T15:52:31.302Z","content":"Now reply with the word: queued-one"}`,
		`{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-22T15:52:33.006Z"}`,
		`{"type":"assistant","uuid":"q1","timestamp":"2026-10-22T15:52:41.097Z","message":{"role":"assistant","content":[{"type":"text","text":"Lighthouses are among the oldest deliberate navigation aids."}]}}`,
		`{"type":"queue-operation","operation":"dequeue","timestamp":"2026-10-22T15:52:41.191Z"}`,
		`{"type":"system","subtype":"stop_hook_summary","timestamp":"2026-10-22T15:52:41.163Z","uuid":"q2"}`,
		`{"type":"system","subtype":"turn_duration","durationMs":12666,"timestamp":"2026-10-22T15:52:41.164Z","uuid":"q3","isMeta":false}`,
		`{"type":"user","message":{"role":"user","content":"Now reply with the word: queued-one"},"uuid":"q4","timestamp":"2026-10-22T15:52:41.196Z","origin":{"kind":"human"},"promptSource":"queued"}`,
		`{"type":"assistant","uuid":"q5","timestamp":"2026-10-22T15:52:42.190Z","message":{"role":"assistant","content":[{"type":"text","text":"queued-one"}]}}`,
		`{"type":"queue-operation","operation":"dequeue","timestamp":"2026-10-22T15:52:42.261Z"}`,
		`{"type":"system","subtype":"stop_hook_summary","timestamp":"2026-10-22T15:52:42.256Z","uuid":"q6"}`,
		`{"type":"system","subtype":"turn_duration","durationMs":1065,"timestamp":"2026-10-22T15:52:42.256Z","uuid":"q7","isMeta":false}`,
		`{"type":"user","message":{"role":"user","content":"/compact"},"uuid":"q8","timestamp":"2026-10-22T15:52:42.265Z"}`,
	}
	f := read(t, rows[:3]...)
	if f.Queued == nil || f.Queued.Known || f.Newest() != f.Queued {
		t.Fatalf("the newest of two queued lines, /compact, is the newest prompt: %+v", f.Queued)
	}
	// The first dequeue takes the first line; /compact still waits behind it.
	for _, n := range []int{5, 8, 9} {
		if f = read(t, rows[:n]...); f.Queued == nil || f.Queued.Known || f.Answered() {
			t.Fatalf("after %d rows /compact still waits: queued %+v prompts %+v", n, f.Queued, f.Prompts)
		}
	}
	if f = read(t, rows[:10]...); f.Queued != nil || f.Newest().ID != "q4" || !f.Answered() {
		t.Fatalf("the second dequeue takes /compact: queued %+v newest %+v", f.Queued, f.Newest())
	}
	if f = read(t, rows...); f.Queued != nil || f.Newest().Text != "/compact" {
		t.Fatalf("/compact is taken: queued %+v newest %+v", f.Queued, f.Newest())
	}
}

// Escape while lines wait, or Up to edit them, pops every queued line back
// into the input box (popAll); a task notification waiting with them stays.
// Seen on 2.1.286 and 2.1.296 before a line was edited and queued again.
func TestPoppedLinesLeaveTheQueue(t *testing.T) {
	note := `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-21T14:38:58.000Z","content":"<task-notification>\n<task-id>b7</task-id>\n<status>completed</status>\n</task-notification>"}`
	enqueue := `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-21T14:38:59.502Z","content":"/review codex review"}`
	popAll := `{"type":"queue-operation","operation":"popAll","timestamp":"2026-10-21T14:39:18.699Z","content":"/review codex review"}`
	if f := read(t, prompt, note, enqueue, popAll); f.Queued != nil || f.Newest().ID != "p1" {
		t.Fatalf("a popped line no longer waits: %+v", f.Queued)
	}
	again := `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-21T14:39:20.000Z","content":"/review codex full review"}`
	if f := read(t, prompt, note, enqueue, popAll, again); f.Queued == nil || f.Queued.Text != "/review codex full review" {
		t.Fatalf("the edited line is queued again: %+v", f.Queued)
	}
	// A dequeue takes the waiting line before the notification queued ahead
	// of it, as a /loop wakeup was taken before a waiting Monitor event on
	// 2.1.296.
	dequeue := `{"type":"queue-operation","operation":"dequeue","timestamp":"2026-10-21T14:40:20.956Z"}`
	taken := `{"type":"user","message":{"role":"user","content":"/review codex full review"},"uuid":"p2","timestamp":"2026-10-21T14:40:21.000Z","origin":{"kind":"human"}}`
	if f := read(t, prompt, note, enqueue, popAll, again, dequeue, taken); f.Queued != nil || f.Newest().ID != "p2" {
		t.Fatalf("the line is taken, the notification still waits: %+v", f.Queued)
	}
}

// Claude Code keeps its queue in memory: a line still queued when it exits
// is gone, and a prompt the resumed session takes with nothing leaving the
// queue for it was typed while it was idle, so nothing waits.
func TestAPromptTypedWhileIdleEmptiesTheQueue(t *testing.T) {
	enqueue := `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-21T12:32:15Z"}`
	resumed := `{"type":"user","uuid":"p2","timestamp":"2026-10-21T13:00:00Z","origin":{"kind":"human"},"message":{"role":"user","content":"carry on"}}`
	if f := read(t, prompt, enqueue, resumed); f.Queued != nil || f.Newest().ID != "p2" {
		t.Fatalf("a lost queued line does not wait forever: %+v", f.Queued)
	}
}

// Another session's message held for approval, then released: 2.1.306
// enqueues it without its text, as it does a slash command, and the running
// turn absorbs it (remove with its text, then a queued_command attachment
// from a peer). 2.1.291 enqueued it with its text. Nobody typed it, so it is
// never a queued prompt.
func TestAReleasedPeerMessageLeavesNothingQueued(t *testing.T) {
	const nudge = "[Nudge — automated, not from your user] Updates are waiting for you (T-1): a comment from Harbor."
	rows := []string{
		`{"type":"user","uuid":"p1","timestamp":"2026-10-21T11:05:00.000Z","origin":{"kind":"human"},"message":{"role":"user","content":"Read /x/T3-4.md and do what it asks."}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-10-21T11:09:57.637Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"psql -c 'select 1'"}}]}}`,
		`{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-21T11:10:09.486Z"}`,
		`{"type":"system","subtype":"informational","content":"Released 1 held cross-session message to Claude's queue (you approved it).","isMeta":false,"timestamp":"2026-10-21T11:10:09.487Z","uuid":"i1","level":"warning"}`,
		`{"type":"user","uuid":"r1","timestamp":"2026-10-21T11:10:13.877Z","message":{"role":"user","content":[{"tool_use_id":"toolu_1","type":"tool_result","content":"ok","is_error":false}]}}`,
		`{"type":"queue-operation","operation":"remove","timestamp":"2026-10-21T11:10:13.912Z","content":"` + nudge + `","reason":"absorbed_mid_turn","commandUuid":"c1","deliveryId":"d1"}`,
		`{"attachment":{"type":"queued_command","prompt":"` + nudge + `","source_uuid":"c1","delivery_id":"d1","commandMode":"prompt","origin":{"kind":"peer","from":"unknown","verifiedPeerPid":15658},"isMeta":true},"type":"attachment","uuid":"c2","timestamp":"2026-10-21T11:10:09.486Z"}`,
		`{"type":"assistant","uuid":"a2","timestamp":"2026-10-21T11:10:17.107Z","message":{"role":"assistant","content":[{"type":"text","text":"Read the nudge; carrying on."}]}}`,
	}
	for _, n := range []int{4, 6, len(rows)} {
		if f := read(t, rows[:n]...); f.Queued != nil || f.Newest().ID != "p1" {
			t.Fatalf("after %d rows the released message is queued as a prompt: %+v", n, f.Queued)
		}
	}
	if !read(t, rows...).Answered() {
		t.Fatal("the turn answered; nothing waits")
	}
	// Without the release row, the remove still finds the message it absorbed.
	unannounced := append(append([]string{}, rows[:3]...), rows[4:]...)
	if f := read(t, unannounced...); f.Queued != nil {
		t.Fatalf("the absorbed message no longer waits: %+v", f.Queued)
	}
	// A slash command queued before it, or after it was released, still
	// waits for the turn to end.
	before := `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-21T11:10:01.000Z"}`
	after := `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-21T11:10:11.000Z"}`
	insert := func(rs []string, at int, row string) []string {
		return append(append(append([]string{}, rs[:at]...), row), rs[at:]...)
	}
	for _, c := range []struct {
		id   string
		rows []string
	}{
		{"queued:2026-10-21T11:10:01.000Z", insert(rows, 2, before)},
		{"queued:2026-10-21T11:10:01.000Z", insert(unannounced, 2, before)},
		{"queued:2026-10-21T11:10:11.000Z", insert(rows, 5, after)},
	} {
		if f := read(t, c.rows...); f.Queued == nil || f.Queued.ID != c.id {
			t.Fatalf("the slash command %s still waits: %+v", c.id, f.Queued)
		}
	}
	// 2.1.291: the same release, enqueued with the message's text.
	old := append([]string{}, rows...)
	old[2] = `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-21T11:10:09.486Z","content":"` + nudge + `"}`
	for _, n := range []int{4, len(rows)} {
		if f := read(t, old[:n]...); f.Queued != nil {
			t.Fatalf("after %d rows the released message is queued as a prompt: %+v", n, f.Queued)
		}
	}
}

func TestTaskNotificationsAreNotPrompts(t *testing.T) {
	note := `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-21T12:33:28Z","content":"<task-notification>\n<task-id>b7</task-id>"}`
	harness := `{"type":"user","uuid":"h","timestamp":"2026-10-21T12:34:00Z","origin":{"kind":"task-notification"},"message":{"role":"user","content":"done"}}`
	f := read(t, prompt, note, harness)
	if f.Queued != nil || len(f.Prompts) != 1 {
		t.Fatalf("only the typed prompt counts: %+v %+v", f.Queued, f.Prompts)
	}
}

func TestPendingToolCallAndAnswered(t *testing.T) {
	call := `{"type":"assistant","uuid":"a3","timestamp":"2026-10-21T10:01:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"rm -rf x"}}]}}`
	f := read(t, prompt, reply, call)
	if f.Pending == nil || f.Pending.Input != "rm -rf x" || !f.Answered() {
		t.Fatalf("pending: %+v", f.Pending)
	}
	result := `{"type":"user","uuid":"r1","timestamp":"2026-10-21T10:01:05Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`
	if f = read(t, prompt, reply, call, result); f.Pending != nil {
		t.Fatalf("answered call: %+v", f.Pending)
	}
}

func TestCompactIsOnePrompt(t *testing.T) {
	typed := `{"type":"user","uuid":"c1","timestamp":"2026-10-21T11:00:00Z","message":{"role":"user","content":"/compact"}}`
	marked := `{"type":"user","uuid":"c2","timestamp":"2026-10-21T11:05:00Z","message":{"role":"user","content":"<command-name>/compact</command-name>"}}`
	if f := read(t, prompt, typed, marked); len(f.Prompts) != 2 || f.Newest().ID != "c2" {
		t.Fatalf("prompts: %+v", f.Prompts)
	}
}

func TestViewMovesWithTheConversation(t *testing.T) {
	a := ViewOf("T1", "sid", read(t, prompt))
	b := ViewOf("T1", "sid", read(t, prompt, reply))
	if a.Prompt != b.Prompt || a.Reply == b.Reply {
		t.Fatalf("a reply moves only the reply half: %s %s", a, b)
	}
	if other := ViewOf("T1", "sid2", read(t, prompt)); other.Prompt == a.Prompt {
		t.Fatal("another session's view differs")
	}
	if _, err := ParseView("T1"); err == nil || !strings.Contains(err.Error(), "drive read T1") {
		t.Fatalf("a bare name says where a view comes from: %v", err)
	}
}

// Claude Code's box as drawn live: its ❯ row under a rule, rows cut from
// 2.1.347 and 2.1.348 screens (2026-12-15), the light theme's colours.
func TestInputBox(t *testing.T) {
	const rule = "\x1b[0m\x1b[38;2;169;169;160m────────────────────\x1b[0m\r"
	grey := func(s string) string { return "\x1b[0m\x1b[38;2;107;108;102m" + s + "\x1b[0m" }
	cases := []struct {
		name, row string
		want      InputKind
		text      string
	}{
		{"empty", "❯\u00a0\r", InputEmpty, ""},
		{"a new session's example, 2.1.348", "❯\u00a0" + grey(`Try "fix typecheck errors"`) + "\r", InputSuggestion, `Try "fix typecheck errors"`},
		{"a guess after a turn, 2.1.348", "❯\u00a0" + grey("no, skip the test") + "\r", InputSuggestion, "no, skip the test"},
		{"a guess after a turn, 2.1.347", "❯\u00a0\x1b[0m\x1b[2msent to window 11, going to bed now\x1b[0m\r", InputSuggestion, "sent to window 11, going to bed now"},
		{"typed", "❯\u00a0hello there typed text\r", InputTyped, "hello there typed text"},
		{"typed with a cursor move for a space", "❯\u00a0[Pasted text #1 +29\x1b[1Clines]\x1b[1Cthen\r", InputTyped, "[Pasted text #1 +29 lines] then"},
		{"a typed slash command", "❯\u00a0\x1b[0m\x1b[38;2;41;106;163m/compact\x1b[0m\r", InputTyped, "/compact"},
		{"a typed slash command and words", "❯\u00a0\x1b[0m\x1b[38;2;41;106;163m/compact\x1b[0m focus on\x1b[1Ctests\r", InputTyped, "/compact focus on tests"},
		{"typed ultrathink alone, a colour to a letter", "❯\u00a0\x1b[0m\x1b[38;2;224;25;25mu\x1b[0m\x1b[38;2;178;76;25ml\x1b[0m\x1b[38;2;127;76;0mt\x1b[0m\r", InputTyped, "ult"},
		{"a cursor move of several columns", "❯\u00a0two\x1b[3Cspaces\r", InputTyped, "two   spaces"},
		{"typed ultrathink", "❯\u00a0\x1b[0m\x1b[38;2;224;25;25mu\x1b[0m\x1b[38;2;178;76;25ml\x1b[0m\x1b[38;2;127;76;0mt\x1b[0m about it\r", InputTyped, "ult about it"},
	}
	for _, c := range cases {
		screen := "header\n" + rule + "\n" + c.row + "\n" + rule + "\nfooter"
		if got, text := InputBoxFor(screen, "❯"); got != c.want || text != c.text {
			t.Errorf("%s: got %s %q, want %s %q", c.name, got, text, c.want, c.text)
		}
	}
	// A draft's further lines stand on rows of their own two columns in, down
	// to the rule that closes the box, and its first row can be empty: a line
	// whose start typing lost comes back as a line break there.
	for name, c := range map[string]struct {
		rows string
		want InputKind
		text string
	}{
		"two lines":                    {"❯\u00a0line one\r\n\x1b[2Cline\x1b[1Ctwo\r", InputTyped, "line one\nline two"},
		"its first line empty":         {"❯\u00a0\r\n\x1b[2Cview the patch\r", InputTyped, "\nview the patch"},
		"a guess on two rows":          {"❯\u00a0" + grey("yes, and then") + "\r\n\x1b[2C" + grey("open the PR") + "\r", InputSuggestion, "yes, and then\nopen the PR"},
		"a faint row over a typed one": {"❯\u00a0" + grey("yes, and then") + "\r\n\x1b[2Copen the PR\r", InputTyped, "yes, and then\nopen the PR"},
		"a line of rules in a draft":   {"❯\u00a0secret\r\n\x1b[2C────\r\n\x1b[2Cmore\r", InputTyped, "secret\n────\nmore"},
	} {
		screen := "header\n" + rule + "\n" + c.rows + "\n" + rule + "\n  /work | main\n  -- INSERT --"
		if got, text := InputBoxFor(screen, "❯"); got != c.want || text != c.text {
			t.Errorf("%s: got %s %q, want %s %q", name, got, text, c.want, c.text)
		}
	}
	// A draft too long for the box scrolls in it: the ❯ row goes out of view,
	// and the top edge says how many lines are above (2.1.348, seen live).
	scrolledBox := "\x1b[0m\x1b[38;2;169;169;160m───\x1b[0m \x1b[0m\x1b[38;2;107;108;102m↑ 6 more\x1b[0m \x1b[0m\x1b[38;2;169;169;160m──────────\x1b[0m\r\n" +
		"  line 7 \r\n  ──── \r\n\x1b[2Cmore\x1b[1Cafter\r\n" + rule + "\n  -- INSERT --"
	if got, text := InputBoxFor("⏺ Done.\n\n"+scrolledBox, "❯"); got != InputTyped || text != "…\nline 7\n────\nmore after" {
		t.Errorf("a scrolled box: got %s %q", got, text)
	}
	if rows := BoxRows("⏺ Done.\n\n"+scrolledBox, "❯"); !strings.Contains(rows, "↑ 6 more") || !strings.Contains(rows, "more\x1b[1Cafter") {
		t.Errorf("a scrolled box's rows run from its edge: %q", rows)
	}
	// The box is the last ❯ under a rule: one in the scrollback drawn the same
	// way is not it.
	if got, text := InputBoxFor(rule+"\n❯\u00a0an old prompt\r\n"+rule+"\n⏺ Done.\n"+rule+"\n❯\u00a0\r\n"+rule, "❯"); got != InputEmpty || text != "" {
		t.Errorf("the last box is read: got %s %q", got, text)
	}
	// A ❯ with no rule above it is no box: a dialog's chosen option, a
	// prompt in the scrollback, a shell's prompt.
	for name, screen := range map[string]string{
		"a folder's trust": rule + "\n Accessing workspace:\n\n /tmp/x\n\n Files here can run code.\n\n \x1b[1C\x1b[0m\x1b[38;2;177;185;249m❯\x1b[1CNo,\x1b[1Cexit\x1b[0m\r\n   Yes, I trust this folder\n\n enter to confirm · esc to cancel",
		"a usage limit":    "▔▔▔▔\n  What do you want to do?\n\n  \x1b[0m\x1b[38;2;41;106;163m❯\x1b[0m \x1b[0m\x1b[38;2;107;108;102m1. \x1b[0m\x1b[38;2;41;106;163mStop and wait for limit to reset\x1b[0m\r\n    2. Wait here",
		"the scrollback":   "\x1b[0m\x1b[38;2;107;108;102m\x1b[48;2;231;229;219m❯ \x1b[0m\x1b[38;2;57;58;52m\x1b[48;2;231;229;219mWrite the spec.\x1b[0m\r\n\n⏺ Working on it",
		"a shell":          "\ue725 scaling/sharepoint\n\x1b[0m\x1b[38;2;30;117;79m❯\x1b[0m \r",
		"nothing":          "no prompt here",
	} {
		if got, _ := InputBoxFor(screen, "❯"); got != InputUnknown {
			t.Errorf("%s: got %s, want %s", name, got, InputUnknown)
		}
	}
}

func TestATurnEndsWithoutAnAssistantEntry(t *testing.T) {
	rows := []string{
		`{"type":"user","uuid":"p1","timestamp":"2026-10-21T17:20:14Z","message":{"role":"user","content":"<command-name>/compact</command-name>\n<command-args></command-args>"}}`,
		`{"type":"user","uuid":"o1","timestamp":"2026-10-21T17:22:01Z","message":{"role":"user","content":"<local-command-stdout>Compacted </local-command-stdout>"}}`,
	}
	f, _ := Read(strings.NewReader(strings.Join(rows, "\n")))
	if !f.Answered() || len(f.Prompts) != 1 {
		t.Fatalf("a local command's output answers it: %+v", f)
	}
	rows = []string{
		`{"type":"user","uuid":"p2","timestamp":"2026-10-21T19:50:00Z","message":{"role":"user","content":"go"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-10-21T19:57:10Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"rm -rf x"}}]}}`,
		`{"type":"user","uuid":"r1","timestamp":"2026-10-21T19:57:16.918Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"The user doesn't want to proceed with this tool use."}]}}`,
		`{"type":"user","uuid":"i1","timestamp":"2026-10-21T19:57:16.922Z","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user for tool use]"}]}}`,
	}
	f, _ = Read(strings.NewReader(strings.Join(rows, "\n")))
	if !f.Interrupted || f.Pending != nil || !f.Answered() {
		t.Fatalf("a denied call ends the turn: %+v", f)
	}
	rows = append(rows,
		`{"type":"user","uuid":"n1","timestamp":"2026-10-21T19:58:00Z","message":{"role":"user","content":"<task-notification>done</task-notification>"}}`,
		`{"type":"assistant","uuid":"a2","timestamp":"2026-10-21T19:58:05Z","message":{"role":"assistant","content":[{"type":"text","text":"the build finished"}]}}`)
	f, _ = Read(strings.NewReader(strings.Join(rows, "\n")))
	if f.Interrupted {
		t.Fatal("an answer after the interrupt means the session moved on")
	}
}

// A session resumed after its process ended mid-turn, as a Rex restart
// ends it, finds a synthetic "No response requested." where the turn's end
// would be: the turn was cut short, and that is no reply (rows cut from
// 2.1.312, 10-29, ids shortened).
func TestAResumedTurnCutShortReadsInterrupted(t *testing.T) {
	rows := []string{
		`{"type":"user","uuid":"p1","timestamp":"2026-10-29T10:35:32Z","message":{"role":"user","content":"Write the spec."}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-10-29T10:41:16Z","message":{"role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"Writing the spec now."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"cat run.ts"}}]}}`,
		`{"type":"user","uuid":"r1","timestamp":"2026-10-29T10:41:19Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"..."}]}}`,
		`{"type":"assistant","uuid":"s1","timestamp":"2026-10-29T10:44:35Z","message":{"role":"assistant","model":"<synthetic>","stop_reason":"stop_sequence","content":[{"type":"text","text":"No response requested."}]}}`,
	}
	f, _ := Read(strings.NewReader(strings.Join(rows, "\n")))
	if !f.Interrupted || !f.Answered() || f.Reply == nil || f.Reply.Text != "Writing the spec now." {
		t.Fatalf("the turn was cut short, its last words its own: %+v %+v", f, f.Reply)
	}
}

// Rows cut from Claude Code 2.1.308 transcripts on this machine (a probe
// session, and a /cd in a working one), ids shortened, paths invented.
const pong = `{"type":"user","uuid":"p0","timestamp":"2026-10-22T15:41:46.248Z","origin":{"kind":"human"},"promptSource":"typed","message":{"role":"user","content":"Reply with the single word: pong"}}
{"type":"assistant","uuid":"a0","timestamp":"2026-10-22T15:41:47.305Z","message":{"role":"assistant","content":[{"type":"text","text":"pong"}]}}
{"type":"system","subtype":"stop_hook_summary","uuid":"s0","timestamp":"2026-10-22T15:41:47.369Z"}
{"type":"system","subtype":"turn_duration","durationMs":1137,"messageCount":16,"uuid":"d0","timestamp":"2026-10-22T15:41:47.370Z","isMeta":false}`

// Some local commands answer with a system row, not a user row: a /compact
// with nothing to compact, /clear (the first rows of the new session's
// transcript), and /wt, which records the command itself as one too. So does
// a /cd that moves the session, which starts no turn: the worktree mod runs
// one as a turn ends (rows as 2.1.322 wrote them on 10 Nov, the mod's queue
// rows and origin included), and the turn's reply is still its answer.
func TestALocalCommandAnswersWithASystemRow(t *testing.T) {
	refused := read(t, pong,
		`{"type":"user","message":{"role":"user","content":"/compact"},"uuid":"c1","timestamp":"2026-10-22T15:43:14.824Z"}`,
		`{"type":"user","message":{"role":"user","content":"<local-command-caveat>The command below was run directly in Claude Code, not sent to you as a request, and its output goes straight to the user. It's recorded here as context for later messages.</local-command-caveat>"},"isMeta":true,"uuid":"c2","timestamp":"2026-10-22T15:43:14.867Z"}`,
		`{"type":"user","message":{"role":"user","content":"<command-name>/compact</command-name>\n            <command-message>compact</command-message>\n            <command-args></command-args>"},"uuid":"c3","timestamp":"2026-10-22T15:43:14.840Z"}`,
		`{"type":"system","subtype":"local_command","content":"<local-command-stdout>Not enough messages to compact.</local-command-stdout>","level":"info","timestamp":"2026-10-22T15:43:14.866Z","uuid":"c4","isMeta":false,"commandRun":{"command":"compact","args":""}}`)
	if p := refused.Newest(); p == nil || p.ID != "c3" || !refused.Answered() {
		t.Fatalf("the refused /compact is one prompt, answered: newest %+v last %+v", p, refused.Last)
	}
	cleared := read(t,
		`{"type":"mode","mode":"normal"}`,
		`{"type":"user","message":{"role":"user","content":"<local-command-caveat>The command below was run directly in Claude Code, not sent to you as a request, and its output goes straight to the user. It's recorded here as context for later messages.</local-command-caveat>"},"isMeta":true,"uuid":"k1","timestamp":"2026-10-22T15:45:12.114Z"}`,
		`{"type":"user","message":{"role":"user","content":"<command-name>/clear</command-name>\n            <command-message>clear</command-message>\n            <command-args></command-args>"},"uuid":"k2","timestamp":"2026-10-22T15:45:12.071Z"}`,
		`{"type":"system","subtype":"local_command","content":"<local-command-stdout></local-command-stdout>","level":"info","timestamp":"2026-10-22T15:45:12.113Z","uuid":"k3","isMeta":false,"commandRun":{"command":"clear","args":""}}`)
	if p := cleared.Newest(); len(cleared.Prompts) != 1 || p.Text != "/clear" || !cleared.Answered() {
		t.Fatalf("/clear is the new session's one prompt, answered: %+v last %+v", cleared.Prompts, cleared.Last)
	}
	moved := read(t, pong,
		`{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-22T15:46:02.560Z"}`,
		`{"type":"queue-operation","operation":"dequeue","timestamp":"2026-10-22T15:46:02.563Z"}`,
		`{"type":"relocated","relocatedCwd":"/x/drive"}`,
		`{"type":"system","subtype":"local_command","content":"<command-name>/cd</command-name>\n            <command-message>cd</command-message>\n            <command-args>/x/drive/</command-args>","level":"info","timestamp":"2026-10-22T15:46:02.822Z","uuid":"m1","isMeta":false}`,
		`{"type":"system","subtype":"local_command","content":"<local-command-stdout>Moved to \u001b[1m/x/drive\u001b[22m</local-command-stdout>","level":"info","timestamp":"2026-10-22T15:46:02.822Z","uuid":"m2","isMeta":false,"commandRun":{"command":"cd","args":"/x/drive/"}}`,
		`{"type":"user","message":{"role":"user","content":"<system-reminder>\nThe session's working directory has changed to /x/drive (via /cd)."},"isMeta":true,"origin":{"kind":"plugin","name":"worktree"},"uuid":"m3","timestamp":"2026-10-22T15:46:02.822Z"}`)
	if p := moved.Newest(); p == nil || p.ID != "p0" || !moved.Answered() || moved.Dir != "/x/drive" {
		t.Fatalf("a /cd that moved the session is no prompt: newest %+v, dir %q", p, moved.Dir)
	}
	if a, local := moved.Answer(); a == nil || local || a.Text != "pong" {
		t.Fatalf("the turn's reply is still its answer: %+v", a)
	}
	// What left the queue went to the /cd, so a line typed while idle after it
	// shows nothing waits, as when a line was lost with its process.
	moved = read(t, pong,
		`{"type":"queue-operation","operation":"enqueue","content":"lost","timestamp":"2026-10-22T15:45:00.000Z"}`,
		`{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-22T15:46:02.560Z"}`,
		`{"type":"queue-operation","operation":"dequeue","timestamp":"2026-10-22T15:46:02.563Z"}`,
		`{"type":"system","subtype":"local_command","content":"<command-name>/cd</command-name>\n            <command-message>cd</command-message>\n            <command-args>/x/drive/</command-args>","level":"info","timestamp":"2026-10-22T15:46:02.822Z","uuid":"m1","isMeta":false}`,
		`{"type":"user","uuid":"p1","timestamp":"2026-10-22T15:47:00.000Z","origin":{"kind":"human"},"message":{"role":"user","content":"next"}}`)
	if p := moved.Newest(); p == nil || p.ID != "p1" || moved.Queued != nil {
		t.Fatalf("a line typed while idle after the /cd leaves nothing waiting: newest %+v", p)
	}
}

// A session that built in a worktree and went back to the trunk to merge
// names its branch, then the trunk, each once.
func TestBranchesAreTheOnesWorkedOnNewestLast(t *testing.T) {
	f := read(t,
		`{"type":"user","gitBranch":"main","message":{"content":"start"}}`,
		`{"type":"assistant","gitBranch":"dogfood/shout","message":{"content":[{"type":"text","text":"built"}]}}`,
		`{"type":"attachment","gitBranch":"main"}`,
		`{"type":"system","gitBranch":"main"}`)
	if got := strings.Join(f.Branches, ","); got != "dogfood/shout,main" {
		t.Fatalf("branches: %s", got)
	}
}

// Dir is where the transcript last records the session: a /cd's relocation,
// then the cwd of each row after it, so a shell cd since is the answer.
func TestDirIsWhereTheTranscriptLastRecordsTheSession(t *testing.T) {
	f, err := Read(strings.NewReader(`{"type":"user","cwd":"/repo","message":{"role":"user","content":"go"}}
{"type":"relocated","relocatedCwd":"/w/repo/feat"}
{"type":"assistant","cwd":"/w/repo/feat/apps","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}
`))
	if err != nil || f.Dir != "/w/repo/feat/apps" {
		t.Fatalf("Dir is the newest recorded directory: %q, %v", f.Dir, err)
	}
	if f, _ := Read(strings.NewReader(`{"type":"relocated","relocatedCwd":"/w/repo/feat"}` + "\n")); f.Dir != "/w/repo/feat" {
		t.Fatalf("a relocation alone is the directory: %q", f.Dir)
	}
}

// A transcript's reading is kept while its file stands (session.Frontier),
// so what one reader changes must not reach the next.
func TestACloneSharesNothing(t *testing.T) {
	f := Frontier{
		Prompts: []Prompt{{ID: "p1", Text: "go"}}, Queued: &Prompt{ID: "q"}, Reply: &Entry{Text: "done"}, Last: &Entry{Text: "done"},
		Error: &APIError{Kind: "rate_limit"}, Pending: &ToolCall{Name: "Bash"}, Branches: []string{"feat/x", "main"}, Dir: "/work",
	}
	c := f.Clone()
	c.Prompts[0].Text, c.Queued.ID, c.Reply.Text, c.Last.Text = "changed", "changed", "changed", "changed"
	c.Error.Kind, c.Pending.Name, c.Branches[0] = "changed", "changed", "changed"
	if f.Prompts[0].Text != "go" || f.Queued.ID != "q" || f.Reply.Text != "done" || f.Last.Text != "done" ||
		f.Error.Kind != "rate_limit" || f.Pending.Name != "Bash" || f.Branches[0] != "feat/x" {
		t.Fatalf("a change to the clone reached what it was cloned from: %+v", f)
	}
	// A field added to Frontier that points at something joins this case and Clone.
	fv, cv := reflect.ValueOf(f), reflect.ValueOf(f.Clone())
	for i := range fv.NumField() {
		switch fv.Field(i).Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Map:
			if fv.Field(i).IsNil() || fv.Field(i).Pointer() == cv.Field(i).Pointer() {
				t.Fatalf("%s is unset in this case, or shared by the clone", fv.Type().Field(i).Name)
			}
		}
	}
	if e := (Frontier{}).Clone(); e.Queued != nil || e.Reply != nil || e.Prompts != nil {
		t.Fatalf("nothing clones to nothing: %+v", e)
	}
}

// A reply belongs to the turn that wrote it, by its place in the transcript,
// since a prompt can carry its reply's own time.
func TestAReplyBelongsToTheTurnThatWroteIt(t *testing.T) {
	user := func(text string) string {
		return `{"type":"user","uuid":"u-` + text[:3] + `","timestamp":"2026-11-28T10:00:00Z","origin":{"kind":"human"},"message":{"role":"user","content":"` + text + `"}}`
	}
	says := func(text string) string {
		return `{"type":"assistant","uuid":"a-` + text[:3] + `","timestamp":"2026-11-28T10:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"` + text + `"}]}}`
	}
	absorbed := `{"attachment":{"type":"queued_command","prompt":"and the docs","commandMode":"prompt","origin":{"kind":"human"}},"type":"attachment","uuid":"q1","timestamp":"2026-11-28T10:00:00Z"}`
	unsigned := `{"type":"user","uuid":"n2","timestamp":"2026-11-28T10:00:00Z","message":{"role":"user","content":"<task-notification>done</task-notification>"}}`
	fired := `{"type":"system","subtype":"scheduled_task_fire","uuid":"s1","timestamp":"2026-11-28T10:00:00Z","content":"Running scheduled task"}`
	peer := `{"type":"user","uuid":"m1","timestamp":"2026-11-28T10:00:00Z","isMeta":true,"origin":{"kind":"peer"},"message":{"role":"user","content":"Another Claude session sent a message: hello"}}`
	notified := `{"type":"user","uuid":"n1","timestamp":"2026-11-28T10:00:00Z","origin":{"kind":"task-notification"},"message":{"role":"user","content":"<task-notification>done</task-notification>"}}`
	compacted := `{"type":"user","uuid":"c1","timestamp":"2026-11-28T10:00:01Z","message":{"role":"user","content":"<local-command-stdout>Compacted </local-command-stdout>"}}`
	for name, tc := range map[string]struct {
		rows  []string
		want  string
		local bool
	}{
		"its own":                                          {[]string{user("build"), says("Built it.")}, "Built it.", false},
		"a prompt since":                                   {[]string{user("build"), says("Built it."), user("check")}, "", false},
		"its own after a prompt":                           {[]string{user("build"), says("Built it."), user("check"), says("Checking.")}, "Checking.", false},
		"a turn a notification started":                    {[]string{user("build"), says("Built it."), notified}, "", false},
		"words after that notification":                    {[]string{user("build"), says("Built it."), notified, says("The job ended.")}, "The job ended.", false},
		"a message the running turn absorbed":              {[]string{user("build"), says("Built it."), absorbed}, "Built it.", false},
		"a notification an older Claude Code did not sign": {[]string{user("build"), says("Built it."), unsigned}, "", false},
		"a turn a schedule started":                        {[]string{user("build"), says("Built it."), fired}, "", false},
		"a turn another session's message started":         {[]string{user("build"), says("Built it."), peer}, "", false},
		"a command's output":                               {[]string{user("build"), says("Built it."), user("/compact"), compacted}, "Compacted", true},
		"a prompt since the command's output":              {[]string{user("build"), says("Built it."), user("/compact"), compacted, user("check")}, "", false},
	} {
		f, err := Read(strings.NewReader(strings.Join(tc.rows, "\n")))
		if err != nil {
			t.Fatal(err)
		}
		got, local := f.TurnAnswer()
		if text := ""; got != nil && strings.TrimSpace(got.Text) != tc.want || got == nil && tc.want != text || local != tc.local {
			t.Errorf("%s: %+v local %v, want %q", name, got, local, tc.want)
		}
	}
}
