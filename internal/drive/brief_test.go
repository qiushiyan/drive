package drive_test

import (
	"strings"
	"testing"
	"time"

	"github.com/qiushiyan/drive/internal/drive"
)

// What waiting on a question costs is read from the record beside it: the
// driver's if-unanswered words date from the ask, and on 2026-12-19 a worker
// built on while its merge waited, which no brief line said.
func TestTheBriefSaysWhatEachSessionDoesWhileItsQuestionWaits(t *testing.T) {
	r := newRig(t, "none")
	ask := func(label, q string) string {
		id, err := r.d.Ask(label, q, "yes", "it waits", "")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	parked, working, yours, closed := adopted(t, r, "P"), adopted(t, r, "W"), adopted(t, r, "Y"), adopted(t, r, "C")
	for _, c := range []interface{ Done(string) }{parked, working, yours, closed} {
		c.Done("Which way?")
	}
	ask("P", "Park it?")
	ask("W", "Merge after the build?")
	ask("Y", "Yours to try?")
	ask("C", "Close it?")
	ask("", "Release today?")
	r.w.Clock.Sleep(10 * time.Minute)
	until := r.w.Clock.Now().Add(2 * time.Hour)
	if err := r.d.Park(r.view("P"), "waits on A1", until); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Send(r.view("W"), drive.Step{Line: "build the rest; the merge waits for me"}, drive.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Yield("Y", "trying it myself"); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Close(r.view("C")); err != nil {
		t.Fatal(err)
	}
	r.w.Clock.Sleep(5 * time.Minute)

	brief, err := r.d.Brief(nil)
	if err != nil {
		t.Fatal(err)
	}
	look := "15:04"
	if until.In(r.b.Zone()).Day() != r.w.Clock.Now().In(r.b.Zone()).Day() {
		look = "01-02 15:04" // a run late in the evening looks again tomorrow
	}
	for _, want := range []string{
		"A1 · P · 15m · parked for 5m, next look " + until.In(r.b.Zone()).Format(look),
		"A2 · W · 15m · step sent 5m ago",
		"A3 · Y · 15m · with you for 5m",
		"A4 · C · 15m · session closed since asked",
		"A5 · batch · 15m\n",
	} {
		if !strings.Contains(brief, want) {
			t.Errorf("the brief says %q:\n%s", want, brief)
		}
	}
}

// An answer leaves the owner what still waits, a line per ask, so a driver
// relays one line instead of printing the brief again after every answer.
func TestAnAnswerLeavesWhatStillWaits(t *testing.T) {
	r := newRig(t, "none")
	adopted(t, r, "S1")
	for _, q := range []string{"Merge now?", "Release today?"} {
		if _, err := r.d.Ask("S1", q, "yes", "the merge waits", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.d.Answer("A1", "yes", "recommended", false); err != nil {
		t.Fatal(err)
	}
	if got := r.d.Remaining(); !strings.HasPrefix(got, "Still open · what happens while you decide\nA2 · S1 · ") ||
		!strings.Contains(got, "Release today? · the merge waits") || strings.Contains(got, "Merge now?") || strings.Count(got, "\n") != 2 {
		t.Fatalf("what still waits, a line per ask:\n%s", got)
	}
	if _, err := r.d.Answer("A2", "no", "amended", false); err != nil {
		t.Fatal(err)
	}
	if got := r.d.Remaining(); got != "No open questions in batch b1.\n" {
		t.Fatalf("nothing waits: %q", got)
	}
}
