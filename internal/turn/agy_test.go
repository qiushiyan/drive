package turn

import (
	"strings"
	"testing"
)

func TestAgySameSecondSequenceOrdering(t *testing.T) {
	// Agy timestamps have 1-second resolution: two turns and a tool step in the
	// same second must order by Seq, never clock time.
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-07T10:00:00Z","content":"<USER_REQUEST>\nfirst prompt\n</USER_REQUEST>\n<ADDITIONAL_METADATA>x</ADDITIONAL_METADATA>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-07T10:00:00Z","content":""}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-07T10:00:00Z","content":"first answer"}`,
		`{"step_index":3,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-07T10:00:00Z","content":"<USER_REQUEST>\nsecond prompt\n</USER_REQUEST>"}`,
	}, "\n") + "\n"

	f, err := Read(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Prompts) != 2 || f.Prompts[0].Text != "first prompt" || f.Prompts[1].Text != "second prompt" {
		t.Fatalf("prompts: %+v", f.Prompts)
	}
	if f.Answered() {
		t.Fatalf("second prompt at same timestamp has no reply yet, but Answered() is true: prompt=%+v last=%+v", f.Newest(), f.Last)
	}
	if ans, _ := f.TurnAnswer(); ans != nil {
		t.Fatalf("TurnAnswer should be nil before reply, got %+v", ans)
	}

	// Now append the final reply in the very same second.
	raw += `{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-07T10:00:00Z","content":"second answer"}` + "\n"
	f, err = Read(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !f.Answered() {
		t.Fatalf("expected Answered() true after reply: prompt=%+v last=%+v", f.Newest(), f.Last)
	}
	if ans, _ := f.Answer(); ans == nil || ans.Text != "second answer" {
		t.Fatalf("Answer = %+v, want second answer", ans)
	}
}

func TestAgyErrorAndInputBox(t *testing.T) {
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-07T10:00:00Z","content":"<USER_REQUEST>\ncheck it\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"ERROR_MESSAGE","status":"ERROR","created_at":"2026-12-07T10:00:01Z","content":"rate limit exceeded"}`,
	}, "\n") + "\n"
	f, err := Read(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if f.Error == nil || f.Error.Text != "rate limit exceeded" {
		t.Fatalf("expected error, got %+v", f.Error)
	}

	// Agy VT box uses ANSI color + cursor-right (\x1b[1C) after >.
	emptyVT := "───\r\n\x1b[0m\x1b[38;5;12m>\x1b[1C\x1b[0m\r\n───\r\n-- INSERT --\r\n"
	if kind, txt := InputBoxFor(emptyVT, ">"); kind != InputEmpty || txt != "" {
		t.Fatalf("empty agy box: kind=%q txt=%q", kind, txt)
	}
	typedVT := "───\r\n\x1b[0m\x1b[38;5;12m>\x1b[1C\x1b[0mhello world\r\n───\r\n-- INSERT --\r\n"
	if kind, txt := InputBoxFor(typedVT, ">"); kind != InputTyped || txt != "hello world" {
		t.Fatalf("typed agy box: kind=%q txt=%q", kind, txt)
	}
}
