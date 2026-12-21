package turn

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"
	"testing"
)

func two(i int) string { return string([]byte{byte('0' + i/10%6), byte('0' + i%10)}) }

// readCodex reads rows written as a Codex rollout (0.177.4) writes them:
// each a timestamp, a type and its payload. A row given payload_type is an
// event_msg of that type; any other names its own row type.
func readCodex(t *testing.T, rows ...map[string]any) Frontier {
	t.Helper()
	var b strings.Builder
	for i, r := range rows {
		outer := "event_msg"
		payload := map[string]any{}
		maps.Copy(payload, r)
		if inner, ok := payload["payload_type"]; ok {
			payload["type"] = inner
			delete(payload, "payload_type")
		} else {
			outer = payload["type"].(string)
			delete(payload, "type")
		}
		line, _ := json.Marshal(map[string]any{"timestamp": "2026-12-14T14:00:" + two(i) + ".000Z", "type": outer, "payload": payload})
		b.Write(append(line, '\n'))
	}
	f, err := Read(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func userMessage(id, text string, extra ...map[string]any) map[string]any {
	content := []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}}
	content = append(content, extra...)
	return map[string]any{"payload_type": "item_completed", "turn_id": "t", "item": map[string]any{"type": "UserMessage", "id": id, "content": content}}
}

func agentMessage(id, text, phase string) map[string]any {
	return map[string]any{"payload_type": "item_completed", "turn_id": "t", "item": map[string]any{"type": "AgentMessage", "id": id,
		"content": []map[string]any{{"type": "Text", "text": text}}, "phase": phase}}
}

func taskStarted(turn string) map[string]any {
	return map[string]any{"payload_type": "task_started", "turn_id": turn, "turn_attribution": map[string]any{"turn_trigger": "user"}}
}

func taskComplete(turn, last string) map[string]any {
	return map[string]any{"payload_type": "task_complete", "turn_id": turn, "last_agent_message": last}
}

// The model's own copy of the turn, injected context among it, is not what
// was typed: only the UserMessage item is the prompt, and the final answer
// is the reply.
func TestCodexTurnReadsItsPromptAndAnswer(t *testing.T) {
	f := readCodex(t,
		map[string]any{"type": "session_meta", "id": "01a274e6-0000-7000-8000-000000000001", "cwd": "/work/app", "source": "vscode", "thread_source": "user", "git": map[string]any{"branch": "fix/clone"}},
		taskStarted("turn-1"),
		map[string]any{"type": "turn_context", "turn_id": "turn-1", "cwd": "/work/app/sub"},
		map[string]any{"type": "response_item", "role": "user", "content": []map[string]any{{"type": "input_text", "text": "# AGENTS.md instructions"}}},
		userMessage("u-1", "Review the clone path."),
		agentMessage("msg-1", "I'll read the copy paths first.", "commentary"),
		map[string]any{"payload_type": "item_completed", "turn_id": "turn-1", "item": map[string]any{"type": "CommandExecution", "id": "c-1"}},
		agentMessage("msg-2", "**Hold merge.** Two findings.", "final_answer"),
		taskComplete("turn-1", "**Hold merge.** Two findings."),
	)
	if len(f.Prompts) != 1 || f.Prompts[0].Text != "Review the clone path." || f.Prompts[0].ID != "u-1" || !f.Prompts[0].Known {
		t.Fatalf("prompts = %+v", f.Prompts)
	}
	if f.Reply == nil || f.Reply.ID != "msg-2" || f.Reply.Text != "**Hold merge.** Two findings." {
		t.Fatalf("reply = %+v", f.Reply)
	}
	if !f.Answered() || f.Interrupted || f.Error != nil {
		t.Fatalf("answered %v interrupted %v error %v", f.Answered(), f.Interrupted, f.Error)
	}
	if a, _ := f.TurnAnswer(); a == nil || a.ID != "msg-2" {
		t.Fatalf("turn answer = %+v", a)
	}
	if f.Dir != "/work/app/sub" || len(f.Branches) != 1 || f.Branches[0] != "fix/clone" {
		t.Fatalf("dir %q branches %v", f.Dir, f.Branches)
	}
}

// A turn under way is unanswered, whatever it says on its way: Codex
// writes the turn's end, and only that answers it.
func TestCodexTurnUnderWayIsUnanswered(t *testing.T) {
	f := readCodex(t,
		taskStarted("turn-0"), userMessage("u-0", "Count."),
		agentMessage("msg-0", "one", "final_answer"),
		taskComplete("turn-0", "one"),
		taskStarted("turn-1"),
		userMessage("u-1", "Run the loop."),
		agentMessage("msg-1", "I'll run the loop and confirm when it finishes.", "commentary"),
	)
	if f.Answered() {
		t.Fatal("a turn that has only commented reads answered")
	}
	if a, _ := f.TurnAnswer(); a == nil || a.ID != "msg-1" {
		t.Fatalf("its reply so far = %+v, want the commentary", a)
	}
	f = readCodex(t,
		taskStarted("turn-0"), userMessage("u-0", "Count."),
		agentMessage("msg-0", "one", "final_answer"), taskComplete("turn-0", "one"),
		taskStarted("turn-1"), userMessage("u-1", "Commit it."),
		taskComplete("turn-1", ""),
	)
	if !f.Answered() {
		t.Fatal("a turn that completed silently after an earlier reply reads unanswered")
	}
	if a, _ := f.TurnAnswer(); a == nil || a.Text != "" {
		t.Fatalf("the silent turn's answer = %+v, want an empty one of its own, not the earlier reply", a)
	}
}

// An interrupt is recorded as the turn aborted (Esc twice, 0.177.4): the
// turn is over, and says how.
func TestCodexInterruptEndsTheTurn(t *testing.T) {
	f := readCodex(t,
		taskStarted("turn-1"),
		userMessage("u-1", "Run the loop."),
		agentMessage("msg-1", "I'll run the loop and confirm when it finishes.", "commentary"),
		map[string]any{"payload_type": "turn_aborted", "turn_id": "turn-1", "reason": "interrupted"},
	)
	if !f.Interrupted || !f.Answered() {
		t.Fatalf("interrupted %v answered %v", f.Interrupted, f.Answered())
	}
	// The next prompt starts a turn that is no interrupted one.
	f = readCodex(t,
		taskStarted("turn-1"), userMessage("u-1", "Run the loop."),
		map[string]any{"payload_type": "turn_aborted", "turn_id": "turn-1", "reason": "interrupted"},
		taskStarted("turn-2"), userMessage("u-2", "Go on."),
	)
	if f.Interrupted || f.Answered() {
		t.Fatalf("after a new prompt: interrupted %v answered %v", f.Interrupted, f.Answered())
	}
}

// A typed /compact is a turn no UserMessage opens; it reads as the line it
// was typed as, answered by the compaction as a local command's output, as
// Claude Code's is. A compaction inside a prompt's turn is that turn's.
func TestCodexCompactIsATurnOfItsOwn(t *testing.T) {
	f := readCodex(t,
		taskStarted("turn-1"), userMessage("u-1", "Build it."),
		map[string]any{"type": "compacted"},
		map[string]any{"payload_type": "item_completed", "turn_id": "turn-1", "item": map[string]any{"type": "ContextCompaction", "id": "cc-1"}},
		agentMessage("msg-1", "Built.", "final_answer"),
		taskComplete("turn-1", "Built."),
		map[string]any{"payload_type": "task_started", "turn_id": "turn-2"},
		map[string]any{"type": "compacted"},
		map[string]any{"payload_type": "item_completed", "turn_id": "turn-2", "item": map[string]any{"type": "ContextCompaction", "id": "cc-2"}},
		map[string]any{"payload_type": "task_complete", "turn_id": "turn-2", "last_agent_message": nil},
	)
	if len(f.Prompts) != 2 || f.Prompts[1].Text != "/compact" || f.Prompts[1].ID != "turn:turn-2" {
		t.Fatalf("prompts = %+v", f.Prompts)
	}
	a, local := f.Answer()
	if a == nil || !local || a.Text != "Context compacted" || !f.Answered() {
		t.Fatalf("answer %+v local %v answered %v", a, local, f.Answered())
	}
	if f.Reply == nil || f.Reply.Text != "Built." {
		t.Fatalf("the reply stays the last thing said: %+v", f.Reply)
	}
}

// What a prompt carries beside its text, such as the skill a $-mention
// resolved, is no part of it; a codex exec rollout writes the text as bare
// strings.
// A part whose field has a type this reader does not know costs no other one.
func TestACodexPartOfAnotherShapeCostsNoOther(t *testing.T) {
	raw := jsontext.Value(`[{"type":"mention","name":["odd"]},{"type":"text","text":"fix it"},{"type":"skill","name":"release"}]`)
	if text, skills := CodexText(raw), codexSkills(raw); text != "fix it" || !slices.Equal(skills, []string{"release"}) {
		t.Fatalf("%q %q", text, skills)
	}
}

func TestCodexPromptTextIsWhatWasTyped(t *testing.T) {
	f := readCodex(t,
		taskStarted("turn-1"),
		userMessage("u-1", "$recap What is next?", map[string]any{"type": "skill", "name": "recap", "path": "/home/example/.agents/skills/recap/SKILL.md"}),
	)
	if got := f.Prompts[0].Text; got != "$recap What is next?" {
		t.Fatalf("prompt = %q", got)
	}
	f = readCodex(t,
		taskStarted("turn-1"),
		map[string]any{"payload_type": "item_completed", "turn_id": "turn-1", "item": map[string]any{"type": "UserMessage", "id": "u-1", "content": []string{"# Round 2"}}},
	)
	if got := f.Prompts[0].Text; got != "# Round 2" {
		t.Fatalf("exec prompt = %q", got)
	}
}

// A turn that wrote no message still ended once its task completed, and
// says its last message when the event names one.
func TestCodexTaskCompleteEndsASilentTurn(t *testing.T) {
	f := readCodex(t,
		taskStarted("turn-1"), userMessage("u-1", "Do it."),
		taskComplete("turn-1", ""),
	)
	if !f.Answered() {
		t.Fatal("a completed turn reads unanswered")
	}
	f = readCodex(t,
		taskStarted("turn-1"), userMessage("u-1", "Do it."),
		taskComplete("turn-1", "Done it."),
	)
	if f.Reply == nil || f.Reply.Text != "Done it." {
		t.Fatalf("reply = %+v", f.Reply)
	}
}

func TestCodexErrorEndsTheTurn(t *testing.T) {
	f := readCodex(t,
		taskStarted("turn-1"), userMessage("u-1", "Do it."),
		map[string]any{"payload_type": "error", "message": "You've hit your usage limit."},
	)
	if f.Error == nil || f.Error.Text != "You've hit your usage limit." {
		t.Fatalf("error = %+v", f.Error)
	}
}

// Codex draws its composer (0.177.4) one of two ways: rows in a colour of
// its own, or plain rows between two rules when the terminal tells it no
// colours (drive's launches, live). Either way the › is bold on the first
// line, the placeholder dim, a draft's further lines below; a prompt in the
// scrollback has a › drawn dim, and a dialog marks its option with a › in
// no box at all.
func TestCodexInputBox(t *testing.T) {
	tint := "\x1b[48;2;231;230;223m"
	ruled := "\x1b[0m\x1b[38;2;128;128;128m────────────────\x1b[0m\r\n"
	footer := "\x1b[2C\x1b[0m\x1b[38;2;83;119;59mmain\x1b[0m · Context 1% used\r\n" +
		"\x1b[2C\x1b[0m\x1b[1m←\x1b[0m for agents · ? for shortcuts\x1b[121C\x1b[0m\x1b[38;5;2mINSERT\x1b[0m · f2 to view"
	boxIn := func(bg string) func(first string, below ...string) string {
		frame := ruled
		history := "\x1b[0m\x1b[1m\x1b[2m› \x1b[0mRun the loop.\x1b[0m\r\n"
		if bg != "" {
			frame = "\x1b[0m" + bg + "        \x1b[0m\r\n"
			history = "\x1b[0m\x1b[1m\x1b[2m\x1b[48;2;236;235;228m› \x1b[0m\x1b[48;2;236;235;228mRun the loop.\x1b[0m\r\n"
		}
		return func(first string, below ...string) string {
			out := history + "• Working (6s • esc to interrupt)\r\n" + frame + "\x1b[0m\x1b[1m" + bg + "›\x1b[0m" + bg + " \x1b[0m" + first + "\x1b[0m\r\n"
			for _, l := range below {
				out += "\x1b[0m" + bg + l + "\x1b[0m\r\n"
			}
			return out + frame + footer
		}
	}
	for _, bg := range []string{tint, ""} {
		box := boxIn(bg)
		cases := []struct {
			name, vt string
			kind     InputKind
			text     string
		}{
			{"placeholder", box("\x1b[2m" + bg + "Ask Codex to do anything"), InputSuggestion, "Ask Codex to do anything"},
			{"typed", box(bg + "/strategic-review 9531"), InputTyped, "/strategic-review 9531"},
			{"empty", box(bg + "      "), InputEmpty, ""},
			// probe 03-typed: a draft whose first line is empty (review r1, F4).
			{"a draft below an empty first line", box(bg+"      ", "   world      "), InputTyped, "world"},
			{"a draft of two lines", box(bg+"first", "   second"), InputTyped, "first\nsecond"},
		}
		for _, c := range cases {
			if kind, text := InputBoxFor(c.vt, "›"); kind != c.kind || text != c.text {
				t.Errorf("%s (tinted %v): %s %q, want %s %q", c.name, bg != "", kind, text, c.kind, c.text)
			}
		}
	}
	if kind, _ := InputBoxFor("Do you trust the files in this folder?\r\n› 1. Yes, continue\r\n  2. No, quit\r\n", "›"); kind != InputUnknown {
		t.Errorf("a dialog reads as %s", kind)
	}
	box := boxIn(tint)
	if got := CodexMode(box("")); got != "INSERT" {
		t.Errorf("mode = %q, want INSERT", got)
	}
	if got := CodexMode(strings.Replace(box(""), "INSERT", "NORMAL", 1)); got != "NORMAL" {
		t.Errorf("mode = %q, want NORMAL", got)
	}
	if got := CodexMode("› hello\r\n  ← for agents · ? for shortcuts\r\n"); got != "" {
		t.Errorf("mode with vim off = %q", got)
	}
	// A prompt in the scrollback that says NORMAL is no footer.
	if got := CodexMode("› Keep the NORMAL mode\r\n› \r\n  main · Context 1% used\r\n  ← for agents\r\n\r\n"); got != "" {
		t.Errorf("mode from the scrollback = %q", got)
	}
}

// Claude Code's dim suggestion still reads as one, and plain text after a
// reset as typed.
func TestDimmedIsTheGraphicsLeftSet(t *testing.T) {
	for run, want := range map[string]bool{
		"\x1b[0m\x1b[2m":                  true,
		"\x1b[2m\x1b[0m":                  false,
		"\x1b[48;2;231;230;223m":          false,
		"\x1b[2;38;5;2m":                  true,
		"\x1b[38;5;2m\x1b[2m\x1b[22m":     false,
		" \x1b[0m\x1b[2m\x1b[48;2;1;2;3m": true,
	} {
		if got := dimmed(run); got != want {
			t.Errorf("dimmed(%q) = %v, want %v", run, got, want)
		}
	}
}

// A view moves with whatever a Codex session says or does after it was
// read: commentary mid-turn, and an interrupt that writes no answer, so a
// decision made on the earlier read is refused (review r2, R10).
func TestACodexViewMovesWithCommentaryAndAnInterrupt(t *testing.T) {
	rows := []map[string]any{
		taskStarted("turn-0"), userMessage("u-0", "Count."),
		agentMessage("msg-0", "one", "final_answer"), taskComplete("turn-0", "one"),
		taskStarted("turn-1"), userMessage("u-1", "Release it."),
	}
	working := ViewOf("c1", "sid", readCodex(t, rows...))
	rows = append(rows, agentMessage("msg-1", "The migration failed; I will stop.", "commentary"))
	commented := ViewOf("c1", "sid", readCodex(t, rows...))
	if commented == working {
		t.Fatal("commentary left the view as it was")
	}
	rows = append(rows, map[string]any{"payload_type": "turn_aborted", "turn_id": "turn-1", "reason": "interrupted"})
	if ViewOf("c1", "sid", readCodex(t, rows...)) == commented {
		t.Fatal("an interrupt left the view as it was")
	}
}

// Codex counts the commands it runs on in its status line, just above its
// box, in either drawing; the same words in a reply are no count, and a
// screen with no box says nothing of the count (review r2, R3).
func TestCodexBackgroundIsReadFromItsStatusLine(t *testing.T) {
	ruled := "\x1b[0m\x1b[38;2;128;128;128m────────────────\x1b[0m\r\n"
	box := ruled + "\x1b[0m\x1b[1m›\x1b[0m \x1b[0m\x1b[2mAsk Codex to do anything\x1b[0m\r\n" + ruled +
		"  main · Context 1% used\r\n  ← for agents · ? for shortcuts\x1b[121CINSERT"
	cases := []struct {
		name, screen string
		n            int
		ok           bool
	}{
		{"idle with one", "• Done.\r\n\r\n  1 background terminal running · /ps to view · /stop to close\r\n\r\n" + box, 1, true},
		{"working with two", "• Working (6s • esc to interrupt) · 2 background terminals running · /ps to view · /stop to close\r\n\r\n" + box, 2, true},
		{"a reply quoting the line", "• The footer said: 1 background terminal running · /ps to view · /stop to close\r\n  and then it ended.\r\n  Nothing runs now.\r\n  All done.\r\n\r\n" + box, 0, true},
		{"none", "• Done.\r\n\r\n" + box, 0, true},
		{"no box", "Select a model\r\n› 1. gpt-6.3-astra\r\n  2. gpt-6.2-sol\r\n  1 background terminal running · /ps to view · /stop to close\r\n", 0, false},
	}
	for _, c := range cases {
		if n, ok := CodexBackground(c.screen); n != c.n || ok != c.ok {
			t.Errorf("%s: %d %v, want %d %v", c.name, n, ok, c.n, c.ok)
		}
	}
}
