package drive

import (
	"strings"
	"testing"
)

// A question's options stand on lines of their own only when its numbering
// lists them: a sentence that names (1) and (2), or cites one, stays prose.
func TestAQuestionIsLaidOutByItsNumbering(t *testing.T) {
	for _, tc := range []struct {
		name, q, lead, rest string
		options             []string
	}{
		{"numbered", "Whose accounts get the daily access check? (1) Everyone who has connected; (2) Only people who can read the folder.",
			"Whose accounts get the daily access check?", "", []string{"1:Everyone who has connected", "2:Only people who can read the folder."}},
		{"lettered, after more words", "How do the walk's people sign in on the stack? Support sessions refuse writes on purpose. (a) A simulated tenant, with real sign-in. (b) Invented people on a domain we control.",
			"How do the walk's people sign in on the stack?", "Support sessions refuse writes on purpose.", []string{"a:A simulated tenant, with real sign-in.", "b:Invented people on a domain we control."}},
		{"named in a sentence", "Take (1) or (2) from the brief tonight?", "Take (1) or (2) from the brief tonight?", "", nil},
		{"one mark", "This is your choice (a) from the morning, and it unblocks the walk.", "This is your choice (a) from the morning, and it unblocks the walk.", "", nil},
		{"out of order", "Keep the cap (2) as it stands now, or (3) raise the cap for everyone?", "Keep the cap (2) as it stands now, or (3) raise the cap for everyone?", "", nil},
		{"short", "Carry runs across bumps?", "Carry runs across bumps?", "", nil},
		{"an abbreviation ends no sentence", "Drop the slow providers, e.g. the two that time out every night, from the default list?", "Drop the slow providers, e.g. the two that time out every night, from the default list?", "", nil},
		{"two sentences", "The release stops at the migration gate in both regions. Approve the grouped set for each, or hold it until Monday?",
			"The release stops at the migration gate in both regions.", "Approve the grouped set for each, or hold it until Monday?", nil},
		{"a sentence too long to stand first", strings.Repeat("words and ", 40) + "end. Then this follows on from it all.", strings.Repeat("words and ", 40) + "end. Then this follows on from it all.", "", nil},
		{"nothing", "", "", "", nil},
	} {
		v := questionOf(tc.q)
		var got []string
		for _, o := range v.Options {
			got = append(got, o.Key+":"+o.Text)
		}
		if v.Lead != tc.lead || v.Rest != tc.rest || strings.Join(got, "|") != strings.Join(tc.options, "|") {
			t.Errorf("%s: lead %q, rest %q, options %q", tc.name, v.Lead, v.Rest, got)
		}
	}
}

// Laying a question out drops none of its words.
func TestALaidOutQuestionKeepsItsWords(t *testing.T) {
	q := "CRITICAL: which accounts get the check once a day? It costs a send each. (1) All of them, about 3,600 a day; (2) readers only, about 800; (3) nobody until March. You asked on A13."
	v := questionOf(q)
	said := strings.TrimSpace(v.Lead + " " + v.Rest)
	for _, o := range v.Options {
		said += " (" + o.Key + ") " + o.Text
	}
	if said != strings.ReplaceAll(q, ";", "") || len(v.Options) != 3 {
		t.Fatalf("%q", said)
	}
}
