package drive

import (
	"testing"

	"github.com/qiushiyan/drive/internal/batch"
)

// A step is sent for its reply only once it is in the session as written, by
// its key or by the line a driver typed for it, however the harness spells it.
func TestASendIsForItsReplyOnlyOnceItArrived(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		e    *batch.Event
		want bool
	}{
		{"no send", nil, false},
		{"its key, arrived", &batch.Event{Key: "recap", Outcome: batch.SendArrived}, true},
		{"its key, queued behind the turn", &batch.Event{Key: "strategic-review-brief", Outcome: batch.SendQueued}, true},
		{"its key, retyped whole", &batch.Event{Key: "recap", Outcome: batch.SendRecovered}, true},
		{"its key, arrived without its start", &batch.Event{Key: "recap", Outcome: batch.SendGarbled}, false},
		{"its key, something else arrived", &batch.Event{Key: "recap", Outcome: batch.SendOther}, false},
		{"its key, nothing seen", &batch.Event{Key: "recap", Outcome: batch.SendUnknown}, false},
		{"typed bare", &batch.Event{Text: "recap", Outcome: batch.SendArrived}, true},
		{"typed as a slash command", &batch.Event{Text: " /Recap ", Outcome: batch.SendArrived}, true},
		{"typed as Codex's skill", &batch.Event{Text: "$recap", Outcome: batch.SendArrived}, true},
		{"a line that only starts with it", &batch.Event{Text: "recap the PR", Outcome: batch.SendArrived}, false},
		{"another step", &batch.Event{Key: "closeout", Outcome: batch.SendArrived}, false},
	} {
		if got := sentFor(tc.e); got != tc.want {
			t.Errorf("%s: sent for its reply = %v, want %v", tc.name, got, tc.want)
		}
	}
}
